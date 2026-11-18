package setup

import (
	"context"
	"errors"
	"os"
	"testing"
)

// A fresh per-machine install (preview-1031f): "OpenCode setup stopped.
// Setup could not finish." with no step journal and no reason anywhere.
// Every way a run stops before the person's answer now names its stage in
// the notice, keeps the reason in the journal without changing the phase,
// and hands it to OA logging; a later run that asks clears it.
func TestStepStoppedBeforeTheAnswerSaysWhyAndKeepsIt(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(w *stepWorld, s *SetupStep)
		title  string
		body   string
		stage  string
	}{
		{"question not shown", func(_ *stepWorld, s *SetupStep) {
			s.Owners.Ask = func(context.Context, StepQuestion) (bool, error) {
				return false, errors.New("TaskDialogIndirect: 0x80070057")
			}
		}, "Couldn't finish setup", "The setup question could not be shown. Open Models and choose Set up.", stageQuestion},
		{"pick without a reviewed plan", func(w *stepWorld, s *SetupStep) {
			s.Owners.Fit = func(context.Context, string) (StepFit, error) {
				pick := w.pick()
				pick.Digest = "sha256:another"
				return StepFit{Pick: &pick, PoolBytes: 1 << 40}, nil
			}
		}, "Couldn't finish setup", "No download is available for the model that fits this computer. Open Models and choose Set up.", stagePlan},
		{"fit unreadable", func(_ *stepWorld, s *SetupStep) {
			s.Owners.Fit = func(context.Context, string) (StepFit, error) { return StepFit{}, errors.New("catalog@1: forbidden") }
		}, "Couldn't finish setup", "OpenAbstractions cannot tell now which model fits this computer. Open Models and choose Set up.", stageFit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newStepWorld(t)
			s := w.step()
			var logged []StepStopped
			s.Owners.Record = func(_ context.Context, stopped StepStopped, who string) error {
				logged = append(logged, stopped)
				return errors.New("abstraction.logging: not_ready")
			}
			c.break_(w, &s)
			if _, err := s.RunAndReport(context.Background()); err == nil {
				t.Fatal("a stopped run reported success")
			}
			if n := w.last(); n.Title != c.title || n.Body != c.body {
				t.Fatalf("notice = %+v", n)
			}
			state, err := w.step().Load(context.Background())
			if err != nil || state.Progress != stepNew || state.Stopped == nil || state.Stopped.Stage != c.stage ||
				state.Stopped.Reason+" Open Models and choose Set up." != c.body || state.Stopped.Detail == "" {
				t.Fatalf("journal = %+v %+v, %v", state, state.Stopped, err)
			}
			if pending, _ := w.step().Pending(context.Background()); pending {
				t.Fatal("a stopped record reads as approved work")
			}
			if len(logged) != 1 || *state.Stopped != logged[0] {
				t.Fatalf("logged %+v", logged)
			}
			// The next run asks and finishes; the record goes.
			if outcome, err := w.step().Run(context.Background()); err != nil || outcome != stepSetUp {
				t.Fatalf("next run = %q, %v", outcome, err)
			}
			if state, _ := w.step().Load(context.Background()); state.Stopped != nil {
				t.Fatalf("a finished run kept %+v", state.Stopped)
			}
		})
	}
	// A journal that cannot be read still gives its own sentence and logs.
	w := newStepWorld(t)
	s := w.step()
	if err := os.WriteFile(s.JournalPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	logged := 0
	s.Owners.Record = func(context.Context, StepStopped, string) error { logged++; return nil }
	if _, err := s.RunAndReport(context.Background()); err == nil {
		t.Fatal("an unreadable journal reported success")
	}
	if n := w.last(); n.Body != "Setup progress couldn't be read. Open Models and choose Set up." || logged != 1 {
		t.Fatalf("notice = %+v logged %d", n, logged)
	}
}
