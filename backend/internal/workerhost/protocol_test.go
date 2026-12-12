package workerhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func intPtr(v int) *int { return &v }

// A host on the supported protocol takes new workers.
func TestSpawnOnSupportedProtocol(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	host.protocol = intPtr(ProtocolVersion)
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("Spawn on a supported host: %v", err)
	}
}

// A host on an unsupported protocol, or one from before protocol versions,
// refuses new workers with WORKER_HOST_NEEDS_UPDATE and the command that
// updates it, without the spawn or revival reaching the host. Workers already
// running there can still be listed, messaged and killed.
func TestNeedsUpdateRefusesNewWorkersOnly(t *testing.T) {
	cases := []struct {
		name    string
		set     func(*fakeHost)
		version int
		// hostBehind: the host is the side to update, so the refusal gives
		// the command that installs this computer's release there.
		hostBehind bool
	}{
		{"older version", func(f *fakeHost) { f.protocol = intPtr(ProtocolVersion - 1) }, ProtocolVersion - 1, true},
		{"newer version", func(f *fakeHost) { f.protocol = intPtr(ProtocolVersion + 1) }, ProtocolVersion + 1, false},
		{"missing version", func(f *fakeHost) { f.legacy = true }, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
			svc.version = "0.3.0"
			// Paired and started a worker while the host was compatible.
			if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
				t.Fatalf("Pair: %v", err)
			}
			if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			host.mu.Lock()
			tc.set(host)
			host.mu.Unlock()

			_, spawnErr := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
			_, _, restoreErr := svc.RestoreRemoteSession(ctx, "vm-app-1", RestoreInput{})
			for label, err := range map[string]error{"spawn": spawnErr, "restore": restoreErr} {
				var api *apierr.Error
				if !errors.As(err, &api) || api.Code != "WORKER_HOST_NEEDS_UPDATE" || api.Kind != apierr.KindConflict {
					t.Fatalf("%s: got %v, want a WORKER_HOST_NEEDS_UPDATE conflict", label, err)
				}
				if api.Details["protocolVersion"] != tc.version {
					t.Fatalf("%s: details = %v", label, api.Details)
				}
				want := UpdateCommand("0.3.0")
				if tc.hostBehind {
					if !strings.Contains(api.Message, "needs an update") || !strings.Contains(api.Message, want) ||
						api.Details["updateCommand"] != want {
						t.Fatalf("%s: %q %v does not say to update the server or give the command %q", label, api.Message, api.Details, want)
					}
				} else {
					// Installing this computer's older release on the server
					// would downgrade it: say to update this computer instead.
					if _, ok := api.Details["updateCommand"]; ok || strings.Contains(api.Message, "install-worker-host") ||
						!strings.Contains(api.Message, "update AO on this computer") {
						t.Fatalf("%s: %q %v must tell this computer to update and give no server command", label, api.Message, api.Details)
					}
				}
			}
			host.mu.Lock()
			spawned, actions := len(host.spawned), append([]string(nil), host.actions...)
			host.mu.Unlock()
			if spawned != 1 || len(actions) != 0 {
				t.Fatalf("a refused spawn or revival reached the host: spawned=%d actions=%v", spawned, actions)
			}

			if _, err := svc.GetRemoteSession(ctx, "vm-app-1"); err != nil {
				t.Fatalf("GetRemoteSession: %v; want the running worker", err)
			}
			if err := svc.SendRemoteSession(ctx, "vm-app-1", SendInput{Message: "hello"}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if err := svc.KillRemoteSession(ctx, "vm-app-1"); err != nil {
				t.Fatalf("Kill: %v", err)
			}
		})
	}
}

// Pairing a host from before protocol versions succeeds: it is a host that
// needs an update, not an error.
func TestPairAcceptsHostWithoutProtocolVersion(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
	host.legacy = true
	if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword}); err != nil {
		t.Fatalf("Pair a legacy host: %v", err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); apiCode(err) != "WORKER_HOST_NEEDS_UPDATE" {
		t.Fatalf("Spawn on a legacy host: got %v, want WORKER_HOST_NEEDS_UPDATE", err)
	}
}

func TestUpdateCommandNamesTheControllerRelease(t *testing.T) {
	if got := UpdateCommand("v0.3.0"); !strings.HasSuffix(got, "install-worker-host.sh | bash -s -- --version 0.3.0") {
		t.Fatalf("UpdateCommand(v0.3.0) = %q", got)
	}
	if got := UpdateCommand(""); !strings.HasSuffix(got, "install-worker-host.sh | bash") {
		t.Fatalf("UpdateCommand for a development build = %q", got)
	}
}

// syncedSettingsShapes pins the JSON shape of the project settings a
// controller copies to its hosts to the protocol version that carries it. A
// host decodes them strictly, so a release that adds a field must bump
// ProtocolVersion: an older host then asks for an update instead of refusing
// the settings as an invalid body.
var syncedSettingsShapes = map[int]string{
	1: "c92325fde6cdbb1a",
	2: "c92325fde6cdbb1a",
	3: "1f93517543507b06",
}

func TestSyncedSettingsShapeChangesBumpTheProtocol(t *testing.T) {
	config := reflect.TypeFor[domain.ProjectConfig]()
	fields := map[string]reflect.StructField{}
	for i := range config.NumField() {
		field := config.Field(i)
		fields[jsonFieldName(field)] = field
	}
	var lines []string
	for _, name := range syncedProjectFields {
		field, ok := fields[name]
		if !ok {
			t.Fatalf("synced field %q is not a project config field", name)
		}
		lines = append(lines, settingsShape(field.Type, name, map[reflect.Type]bool{})...)
	}
	if ProtocolVersion >= parkingProtocolVersion {
		lines = append(lines, "placement header "+domain.WorkerAutoParkIdleHeader+": integer minutes, zero disables")
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	got := hex.EncodeToString(sum[:8])
	if want := syncedSettingsShapes[ProtocolVersion]; got != want {
		t.Fatalf("the synced project settings changed shape (%s, protocol %d pins %q). Bump ProtocolVersion and add {%d: %q} to syncedSettingsShapes, so older hosts ask for an update instead of refusing the settings.\n%s",
			got, ProtocolVersion, want, ProtocolVersion+1, got, strings.Join(lines, "\n"))
	}
}

func jsonFieldName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "" {
		return field.Name
	}
	return name
}

func settingsShape(typ reflect.Type, path string, open map[reflect.Type]bool) []string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Struct:
		if open[typ] || typ.PkgPath() == "time" {
			return []string{path + ":" + typ.String()}
		}
		open[typ] = true
		defer delete(open, typ)
		lines := []string{path + ":object"}
		for i := range typ.NumField() {
			field := typ.Field(i)
			name := jsonFieldName(field)
			if !field.IsExported() || name == "-" {
				continue
			}
			if field.Anonymous && field.Tag.Get("json") == "" {
				lines = append(lines, settingsShape(field.Type, path, open)[1:]...)
				continue
			}
			lines = append(lines, settingsShape(field.Type, path+"."+name, open)...)
		}
		return lines
	case reflect.Slice, reflect.Array:
		return append([]string{path + ":list"}, settingsShape(typ.Elem(), path+"[]", open)...)
	case reflect.Map:
		return append([]string{path + ":map"}, settingsShape(typ.Elem(), path+"{}", open)...)
	default:
		return []string{path + ":" + typ.Kind().String()}
	}
}
