package workerhost

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type sentRecord struct {
	host, hostID string
	body         []byte
}

// recordingInput starts a worker that records where its request goes before
// it is sent, as a queued start does.
func recordingInput(in SpawnInput, sent *[]sentRecord, unsent *[]string) SpawnInput {
	in.Sending = func(host domain.WorkerHost, body []byte) error {
		*sent = append(*sent, sentRecord{host.Name, host.HostID, append([]byte(nil), body...)})
		return nil
	}
	in.Unsent = func(host string) error {
		*unsent = append(*unsent, host)
		return nil
	}
	return in
}

// The exact body is recorded before it is sent, and a lost reply is an
// unknown outcome that stays on its server: a pool does not try the next one.
func TestALostReplyIsAnUnknownOutcomeOnItsServer(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for _, host := range hosts {
		host.fake.set(func(h *fakeHost) { h.dedupe, h.dropReplies = true, 1 })
	}
	var sent []sentRecord
	var unsent []string
	_, err := svc.SpawnRemoteSession(context.Background(), recordingInput(SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", ClientRequestID: "q-1"}, &sent, &unsent))
	var unknown *SpawnUnknownError
	if !errors.As(err, &unknown) || unknown.Uncertain {
		t.Fatalf("a lost reply = %v, want an unknown outcome", err)
	}
	if len(sent) != 1 || len(unsent) != 0 || unknown.Host != sent[0].host {
		t.Fatalf("sent %+v, unsent %v, error on %q", sent, unsent, unknown.Host)
	}
	if total := hosts["a"].live() + hosts["b"].live(); total != 1 {
		t.Fatalf("%d workers for one request", total)
	}
	var body map[string]any
	if err := json.Unmarshal(sent[0].body, &body); err != nil || body["clientRequestId"] != "q-1" {
		t.Fatalf("recorded body = %s", sent[0].body)
	}
	host := hosts[sent[0].host].fake
	host.mu.Lock()
	got, _ := json.Marshal(host.spawned[0])
	host.mu.Unlock()
	var recorded, received map[string]any
	_ = json.Unmarshal(sent[0].body, &recorded)
	_ = json.Unmarshal(got, &received)
	if recorded["prompt"] != received["prompt"] || recorded["projectId"] != received["projectId"] || len(recorded) != len(received) {
		t.Fatalf("the server got %s, the record says %s", got, sent[0].body)
	}

	// Sent again exactly, the server answers with the worker it made.
	target := SentTarget{Host: sent[0].host, HostID: sent[0].hostID, LocalProjectID: "app"}
	rs, err := svc.ResendRemoteSession(context.Background(), target, sent[0].body)
	if err != nil || rs.ID == "" {
		t.Fatalf("re-send = %+v, %v", rs, err)
	}
	if total := hosts["a"].live() + hosts["b"].live(); total != 1 {
		t.Fatalf("%d workers after the re-send", total)
	}
	again, err := svc.ResendRemoteSession(context.Background(), target, sent[0].body)
	if err != nil || again.ID != rs.ID {
		t.Fatalf("a second re-send = %+v, %v; want %s", again, err, rs.ID)
	}
}

// A refusal that proves nothing started tells the start so; one that says
// the id holds another or an unfinished start is held as uncertain.
func TestServerAnswersAreReadForWhatTheyProve(t *testing.T) {
	for _, tc := range []struct {
		refusal   *RemoteError
		unknown   bool
		uncertain bool
	}{
		{refusal: &RemoteError{Status: 400, Code: "UNKNOWN_HARNESS", Message: "no"}},
		{refusal: &RemoteError{Status: 409, Code: "CLIENT_REQUEST_CONFLICT", Message: "another request"}, unknown: true, uncertain: true},
		{refusal: &RemoteError{Status: 409, Code: "CLIENT_REQUEST_INCOMPLETE", Message: "still starting"}, unknown: true, uncertain: true},
		{refusal: &RemoteError{Status: 500, Code: "SPAWN_COMMIT_FAILED", Message: "x"}, unknown: true},
		{refusal: &RemoteError{Status: 503, Message: "busy"}, unknown: true},
		{refusal: &RemoteError{Status: 408, Message: "request timeout"}, unknown: true},
	} {
		svc, hosts := newPool(t, map[string]int{"a": 3})
		hosts["a"].fake.set(func(h *fakeHost) { h.spawnRefusal = tc.refusal })
		_, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Host: "a", LocalProjectID: "app", ClientRequestID: "q-1"})
		var unknown *SpawnUnknownError
		if got := errors.As(err, &unknown); got != tc.unknown || (got && unknown.Uncertain != tc.uncertain) {
			t.Errorf("%s %d: %v, want unknown %v uncertain %v", tc.refusal.Code, tc.refusal.Status, err, tc.unknown, tc.uncertain)
		}
	}
}

// A server that can be asked says whether the request made a worker without
// making one; an older one is not asked; a server paired again is not the one
// the start was sent to.
func TestARequestIsLookedUpOnTheServerItWasSentTo(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3})
	fake := hosts["a"].fake
	fake.set(func(h *fakeHost) { h.dedupe, h.dropReplies, h.retentionDays = true, 1, 3 })
	var sent []sentRecord
	var unsent []string
	_, _ = svc.SpawnRemoteSession(context.Background(), recordingInput(SpawnInput{Host: "a", LocalProjectID: "app", ClientRequestID: "q-1"}, &sent, &unsent))
	if len(sent) != 1 {
		t.Fatalf("sent %+v", sent)
	}
	target := SentTarget{Host: "a", HostID: sent[0].hostID, LocalProjectID: "app"}

	old, err := svc.LookupRemoteRequest(context.Background(), target, "q-1")
	if err != nil || old.Supported || fake.lookups != 0 {
		t.Fatalf("an older server = %+v, %v, asked %d", old, err, fake.lookups)
	}

	fake.set(func(h *fakeHost) { h.requestLookup = true })
	found, err := svc.LookupRemoteRequest(context.Background(), target, "q-1")
	if err != nil || !found.Supported || !found.Exists || !found.Committed || found.Session == nil || found.RetentionDays != 3 {
		t.Fatalf("lookup = %+v, %v", found, err)
	}
	if live := hosts["a"].live(); live != 1 {
		t.Fatalf("%d workers after the lookup", live)
	}
	none, err := svc.LookupRemoteRequest(context.Background(), target, "q-2")
	if err != nil || !none.Supported || none.Exists || none.Session != nil || none.InProgress {
		t.Fatalf("an id it never saw = %+v, %v", none, err)
	}
	fake.set(func(h *fakeHost) { h.handling = map[string]bool{"q-2": true} })
	if handled, err := svc.LookupRemoteRequest(context.Background(), target, "q-2"); err != nil || !handled.InProgress || handled.Exists {
		t.Fatalf("an id it still handles = %+v, %v", handled, err)
	}
	fake.set(func(h *fakeHost) { h.byRequest["q-1"]["isTerminated"] = true })
	if ended, err := svc.LookupRemoteRequest(context.Background(), target, "q-1"); err != nil || !ended.Ended {
		t.Fatalf("an id whose session ended = %+v, %v", ended, err)
	}

	moved := target
	moved.HostID = "h_other"
	if _, err := svc.LookupRemoteRequest(context.Background(), moved, "q-1"); !errors.Is(err, ErrSentHostChanged) {
		t.Fatalf("another machine under the name = %v", err)
	}
	if _, err := svc.ResendRemoteSession(context.Background(), moved, sent[0].body); !errors.Is(err, ErrSentHostChanged) {
		t.Fatalf("re-send to another machine = %v", err)
	}
	gone := target
	gone.Host = "z"
	if _, err := svc.LookupRemoteRequest(context.Background(), gone, "q-1"); !errors.Is(err, ErrSentHostChanged) {
		t.Fatalf("a removed server = %v", err)
	}
}

// A refusal on one pool server that proves nothing started there tells the
// start it is no longer sent there.
func TestAPoolRefusalTellsTheStartItWasNotSent(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "WORKSPACE_CREATE_FAILED", Message: "no"}
	})
	hosts["b"].addWorkers(2)
	var sent []sentRecord
	var unsent []string
	rs, err := svc.SpawnRemoteSession(context.Background(), recordingInput(SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", ClientRequestID: "q-1"}, &sent, &unsent))
	if err != nil || rs.Host != "b" {
		t.Fatalf("spawn = %+v, %v", rs, err)
	}
	if len(sent) != 2 || sent[0].host != "a" || sent[1].host != "b" || len(unsent) != 1 || unsent[0] != "a" {
		t.Fatalf("sent %+v, unsent %v", sent, unsent)
	}
}

// Pairing a server again and removing it tell the starts that wait for it.
func TestPairingAgainAndRemovingAServerAreTold(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3})
	type reset struct {
		host    string
		removed bool
	}
	var told []reset
	svc.SetHostResetHook(func(_ context.Context, host string, removed bool) { told = append(told, reset{host, removed}) })
	if _, err := svc.Pair(context.Background(), PairInput{Name: "a", URL: hosts["a"].server.URL, Password: testPassword, WorkerLimit: intPtr(3)}); err != nil {
		t.Fatalf("pair again: %v", err)
	}
	if err := svc.Remove(context.Background(), "a", false); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(told) != 2 || told[0] != (reset{"a", false}) || told[1] != (reset{"a", true}) {
		t.Fatalf("told %+v", told)
	}
}

// K2: a refusal that proves no worker forgets the send on a named server
// too; one sent again that is refused so says it holds no worker.
func TestAProvenRefusalIsToldOnANamedServerAndOnAResend(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3})
	fake := hosts["a"].fake
	fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "WORKSPACE_CREATE_FAILED", Message: "no room"}
	})
	var sent []sentRecord
	var unsent []string
	_, err := svc.SpawnRemoteSession(context.Background(), recordingInput(SpawnInput{Host: "a", LocalProjectID: "app", ClientRequestID: "q-1"}, &sent, &unsent))
	if err == nil || len(sent) != 1 || len(unsent) != 1 || unsent[0] != "a" {
		t.Fatalf("named refusal: %v, sent %d, unsent %v", err, len(sent), unsent)
	}
	target := SentTarget{Host: "a", HostID: sent[0].hostID, LocalProjectID: "app"}
	var none *NoWorkerError
	if _, err := svc.ResendRemoteSession(context.Background(), target, sent[0].body); !errors.As(err, &none) {
		t.Fatalf("a refused re-send = %v, want a NoWorkerError", err)
	}
	fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: 409, Code: "CLIENT_REQUEST_INCOMPLETE", Message: "still starting"}
	})
	if _, err := svc.ResendRemoteSession(context.Background(), target, sent[0].body); errors.As(err, &none) {
		t.Fatalf("an incomplete answer proves no worker: %v", err)
	}
}

// A2: the lookup's window is the shorter of the server's retention and this
// computer's for that server, which deletes the sessions it placed sooner;
// it also passes on what the server still handles and what ended there.
func TestALookupUsesTheShorterRetention(t *testing.T) {
	for _, tc := range []struct {
		server, here int
		want         int
	}{
		{server: 0, here: 3, want: 3},
		{server: 30, here: 3, want: 3},
		{server: 2, here: 3, want: 2},
	} {
		svc, hosts := newPool(t, map[string]int{"a": 3})
		fake := hosts["a"].fake
		fake.set(func(h *fakeHost) { h.requestLookup, h.retentionDays = true, tc.server })
		if _, err := svc.UpdateSettings(context.Background(), "a", SettingsChange{RetentionDays: intPtr(tc.here)}); err != nil {
			t.Fatal(err)
		}
		host, ok, err := svc.registry.GetWorkerHost(context.Background(), "a")
		if err != nil || !ok {
			t.Fatal(err)
		}
		found, err := svc.LookupRemoteRequest(context.Background(), SentTarget{Host: "a", HostID: host.HostID, LocalProjectID: "app"}, "q-1")
		if err != nil || found.RetentionDays != tc.want {
			t.Errorf("server %d, here %d: %+v, %v; want %d days", tc.server, tc.here, found, err, tc.want)
		}
	}
}

// K4: a session id another server already uses is not taken for this one's.
func TestAnAdoptedSessionIsTheOneOnItsOwnServer(t *testing.T) {
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	first, err := svc.SpawnRemoteSession(context.Background(), SpawnInput{Host: "a", LocalProjectID: "app", ClientRequestID: "a-1"})
	if err != nil {
		t.Fatal(err)
	}
	hosts["b"].fake.set(func(h *fakeHost) { h.dedupe, h.dropReplies = true, 1 })
	var sent []sentRecord
	var unsent []string
	_, _ = svc.SpawnRemoteSession(context.Background(), recordingInput(SpawnInput{Host: "b", LocalProjectID: "app", ClientRequestID: "q-1"}, &sent, &unsent))
	if len(sent) != 1 {
		t.Fatalf("sent %+v", sent)
	}
	// Server b answers with the id server a already uses.
	hosts["b"].fake.set(func(h *fakeHost) { h.byRequest["q-1"]["id"] = first.ID })
	rs, err := svc.ResendRemoteSession(context.Background(), SentTarget{Host: "b", HostID: sent[0].hostID, LocalProjectID: "app"}, sent[0].body)
	if err != nil || rs.Host != "b" || rs.ID != first.ID {
		t.Fatalf("adopted %+v, %v; first on a was %s", rs, err, first.ID)
	}
}
