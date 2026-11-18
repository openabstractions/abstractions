package setup

import (
	"context"
	"strings"
	"testing"
)

// Runtime owns request cooldown. The Panel step uses its native question owner
// each time it is admitted; the old journal timestamp supplies no decision.
func TestStepRequestLeavesCooldownToRuntime(t *testing.T) {
	w := newStepWorld(t)
	request := func() SetupStep {
		s := w.step()
		s.Requester = &StepRequester{App: "OpenCode", Use: "code"}
		return s
	}
	w.answer = false
	if outcome, err := request().Run(context.Background()); err != nil || outcome != stepAnsweredNotNow || w.asked != 1 {
		t.Fatalf("first request = %q, %v asked %d", outcome, err, w.asked)
	}
	state, _ := w.step().Load(context.Background())
	if !state.Declined() || state.RequestDeclinedAt != "" {
		t.Fatalf("journal = %+v", state)
	}
	if _, err := w.step().save(context.Background(), func(st *StepState) error { st.RequestDeclinedAt = "2026-11-02T10:00:00Z"; return nil }); err != nil {
		t.Fatal(err)
	}
	if outcome, err := request().Run(context.Background()); err != nil || outcome != stepAnsweredNotNow || w.asked != 2 {
		t.Fatalf("second request = %q, %v asked %d notices %d", outcome, err, w.asked, len(w.notices))
	}
	// Settings uses that same native question owner.
	settings := w.step()
	if outcome, err := settings.Run(context.Background()); err != nil || outcome != stepAnsweredNotNow || w.asked != 3 {
		t.Fatalf("Settings run = %q, %v asked %d", outcome, err, w.asked)
	}
	if state, _ := w.step().Load(context.Background()); state.RequestDeclinedAt != "" {
		t.Fatalf("a Settings Not now counted as a request's: %+v", state)
	}
}

// A request for pictures on a computer without an installed picture engine
// says so in one sentence and asks about no other use. With an engine it
// asks about pictures only.
func TestStepRequestForAUseWithNoOffer(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	f.offer.Reason = "the reviewed picture engine is no longer installed"
	request := func() SetupStep {
		s := f.with(w, w.step())
		s.Requester = &StepRequester{App: "Easel Studio", Use: UseImage}
		return s
	}
	if outcome, err := request().Run(context.Background()); err != nil || outcome != stepCannotRun || w.asked != 0 {
		t.Fatalf("run = %q, %v asked %d", outcome, err, w.asked)
	}
	if n := w.last(); n.Title != "Pictures are unavailable" || n.Body != "Easel Studio asked for pictures. Install a reviewed picture engine from Setup first." {
		t.Fatalf("notice = %+v", n)
	}
	f.offer.Reason = ""
	w.answer = false
	if _, err := request().Run(context.Background()); err != nil || w.asked != 1 {
		t.Fatalf("image request asked %d, %v", w.asked, err)
	}
	if q := w.questions[0]; q.Title != "Easel Studio wants to set up a picture model for this account. Set it up?" || q.Instruction != "About 15 GB to download." ||
		!strings.HasPrefix(q.Details, "FLUX.2 Klein 4B becomes the default picture model on this account. ") {
		t.Fatalf("question = %+v", q)
	}
}

// A request for pictures whose picture provider did not answer in time
// says so and never asks to install an engine; nothing is recorded.
func TestStepRequestForPicturesWhoseProviderWasLate(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	f.offer.Reason = PictureProviderLate
	s := f.with(w, w.step())
	s.Requester = &StepRequester{App: "Easel Studio", Use: UseImage}
	if outcome, err := s.Run(context.Background()); err != nil || outcome != stepCannotRun || w.asked != 0 {
		t.Fatalf("run = %q, %v asked %d", outcome, err, w.asked)
	}
	if n := w.last(); n.Title != "Pictures are unavailable" || n.Body != "The picture engine didn't answer in time. Try again." {
		t.Fatalf("notice = %+v", n)
	}
	if state, _ := w.step().Load(context.Background()); state.Pictures || state.RequestDeclinedAt != "" {
		t.Fatalf("a late provider was recorded: %+v", state)
	}
}
