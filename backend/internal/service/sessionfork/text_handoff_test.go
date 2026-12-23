package sessionfork

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// textSources is fakeSources that can also start a fork fresh, with the
// conversation as text.
type textSources struct {
	fakeSources
	mode    domain.SessionForkContextMode
	refusal string
	asked   *int
}

func (f textSources) TextHandoffForkSource(_ context.Context, _ domain.SessionRecord, _ string) (Source, error) {
	if f.asked != nil {
		*f.asked++
	}
	if f.refusal != "" {
		return Source{Refusal: f.refusal}, nil
	}
	return Source{
		LatestTurnID: f.latestTurn, ContextMode: f.mode,
		Handoff: func(context.Context, ports.ForkTarget) (string, error) { return "notes", nil },
	}, nil
}

func TestTextHandoffForkStartsFresh(t *testing.T) {
	asked := 0
	s, sp, ln := newService(source(), func(s *Service) {
		s.deps.Sources = textSources{fakeSources: fakeSources{latestTurn: "turn-4"}, mode: domain.ForkContextTextHandoff, asked: &asked}
	})
	if _, err := s.ForkTurnWith(context.Background(), "p-1", "r1", "", ForkRequestOptions{TextHandoff: true}); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || len(sp.got) != 1 {
		t.Fatalf("asked=%d spawned=%d", asked, len(sp.got))
	}
	fork := sp.got[0].Fork
	if fork == nil || fork.Handoff == nil || fork.PrepareChat != nil || fork.PrepareTerminal != nil {
		t.Fatalf("want a text handoff spawn, got %+v", fork)
	}
	if len(ln.rows) != 1 || ln.rows[0].ContextMode != domain.ForkContextTextHandoff {
		t.Fatalf("lineage %+v", ln.rows)
	}
}

func TestForkWithoutTextHandoffKeepsTodaysSource(t *testing.T) {
	asked := 0
	s, sp, _ := newService(source(), func(s *Service) {
		s.deps.Sources = textSources{fakeSources: fakeSources{latestTurn: "turn-4"}, mode: domain.ForkContextTextHandoff, asked: &asked}
	})
	if _, err := s.ForkTurn(context.Background(), "p-1", "r1", ""); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || len(sp.got) != 1 {
		t.Fatalf("a plain fork asked for a text handoff: asked=%d spawned=%d", asked, len(sp.got))
	}
}

func TestTextHandoffRefusedBeforeAnythingStarts(t *testing.T) {
	cases := map[string]Sources{
		"agent layer without text handoffs": fakeSources{latestTurn: "turn-4"},
		"agent layer refuses":               textSources{fakeSources: fakeSources{latestTurn: "turn-4"}, refusal: CodeTextHandoffUnavailable},
		"agent layer answers natively":      textSources{fakeSources: fakeSources{latestTurn: "turn-4"}, mode: domain.ForkContextNativeCurrent},
	}
	for name, sources := range cases {
		t.Run(name, func(t *testing.T) {
			s, sp, ln := newService(source(), func(s *Service) { s.deps.Sources = sources })
			_, err := s.ForkTurnWith(context.Background(), "p-1", "r1", "", ForkRequestOptions{TextHandoff: true})
			if code := refusalCode(t, err); code != CodeTextHandoffUnavailable {
				t.Fatalf("code %s", code)
			}
			if len(sp.got) != 0 || len(ln.rows) != 0 {
				t.Fatalf("something started: spawned=%d lineage=%d", len(sp.got), len(ln.rows))
			}
		})
	}
}
