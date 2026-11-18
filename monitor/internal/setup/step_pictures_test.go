package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// pictureFake is the picture part's owners: the real model controller over
// its own fake transfer, an installed engine, and recorded configure and
// account-default effects.
type pictureFake struct {
	transfer     *stepTransfer
	plan         ModelPlan
	offer        StepPictureOffer
	configures   int
	configureErr error
	// chosen is the account's picture default; selects counts its writes.
	chosen  string
	selects int
	// engineSteps counts Engine transitions; the engine reads installed
	// after the second.
	engineSteps int
}

func newPictureFake(w *stepWorld) *pictureFake {
	payload := []byte("picture model weights fixture")
	sum := sha256.Sum256(payload)
	plan := ModelPlan{Model: "fixture-picture", Repository: "fixture/picture", Revision: "p1", Licenses: []string{"Apache-2.0", "MIT"},
		DownloadBytes: 16_000_000_000, PeakBytes: 21_000_000_000,
		Assets: []ModelAsset{{ID: "main", Path: "picture.safetensors", License: "Apache-2.0", LicenseURL: "https://www.apache.org/licenses/LICENSE-2.0",
			Download: PinnedDownload{URL: "https://huggingface.co/fixture/picture/resolve/p1/picture.safetensors", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(payload)), Label: "Picture weights"}}}}
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	return &pictureFake{transfer: &stepTransfer{payload: payload, state: "running", operation: "op-picture"}, plan: plan,
		offer: StepPictureOffer{Title: "FLUX.2 Klein 4B", Engine: SelectionEngine, EngineReady: true}}
}

func (f *pictureFake) controller(w *stepWorld) ModelController {
	plan := f.plan
	dir := filepath.Join(w.root, "models", "picture")
	return ModelController{Plan: &plan, JournalPath: filepath.Join(w.root, "picture-model.json"), StageDir: dir, ProviderRoot: dir,
		LocalResults: true, Transfer: f.transfer, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
}

// with binds the picture part to s; the step's wait completes both
// downloads unless w.waitErr says otherwise.
func (f *pictureFake) with(w *stepWorld, s SetupStep) SetupStep {
	s.Owners.Pictures = &StepPictures{Model: f.controller(w),
		Offer: func(context.Context) (StepPictureOffer, error) {
			offer := f.offer
			offer.Configured = f.configures > 0
			return offer, nil
		},
		Engine: func(_ context.Context, offer StepPictureOffer) (bool, error) {
			if offer.PlanID != f.offer.PlanID {
				return false, errors.New("another engine plan than the answered one")
			}
			f.engineSteps++
			if f.engineSteps < 2 {
				return false, nil
			}
			f.offer.EngineReady, f.offer.PackageBytes, f.offer.PackagePeakBytes = true, 0, 0
			return true, nil
		},
		Configure: func(context.Context) error {
			if f.configureErr != nil {
				return f.configureErr
			}
			f.configures++
			return nil
		},
		Selected: func(_ context.Context, model string) (bool, error) { return f.chosen == model, nil },
		Select: func(_ context.Context, model string) error {
			f.selects++
			f.chosen = model
			return nil
		},
	}
	s.Owners.Wait = func(ctx context.Context) error {
		w.waits++
		if w.waitErr != nil {
			return w.waitErr(w.waits)
		}
		w.transfer.state, f.transfer.state = "complete", "complete"
		return nil
	}
	return s
}

// Setup's Finish asks about nothing and starts no picture work; the person's
// own run from Models then sets up both parts.
func TestStepFinishLeavesSetupForAnExplicitRun(t *testing.T) {
	for _, name := range []string{"fresh", "previously set up"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newStepWorld(t)
			if name == "previously set up" {
				if outcome, err := w.step().Run(ctx); err != nil || outcome != stepSetUp {
					t.Fatalf("earlier explicit setup = %q, %v", outcome, err)
				}
			}
			f := newPictureFake(w)
			finish := f.with(w, w.step())
			finish.Finish = true
			before, err := finish.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			asked, notices := w.asked, len(w.notices)
			outcome, err := finish.RunAndReport(ctx)
			if err != nil || !outcome.FinishOpensPanel(err) || w.asked != asked || len(w.notices) != notices ||
				f.transfer.reserves != 0 || f.configures != 0 || f.selects != 0 {
				t.Fatalf("Finish = %q, %v; new questions %d, notices %d, picture jobs %d, configures %d, picture defaults %d",
					outcome, err, w.asked-asked, len(w.notices)-notices, f.transfer.reserves, f.configures, f.selects)
			}
			if after, err := finish.Load(ctx); err != nil || after.Progress != before.Progress || after.Pictures != before.Pictures {
				t.Fatalf("Finish journal = %+v, %v; earlier phase %q, pictures %v", after, err, before.Progress, before.Pictures)
			}
			if outcome, err := f.with(w, w.step()).Run(ctx); err != nil || outcome != stepSetUp || w.asked != asked+1 ||
				f.transfer.reserves != 1 || f.configures != 1 || f.chosen != f.plan.Model {
				t.Fatalf("explicit setup = %q, %v; new questions %d, picture jobs %d, configures %d, picture default %q",
					outcome, err, w.asked-asked, f.transfer.reserves, f.configures, f.chosen)
			}
		})
	}
}

// Acceptance (slice 2): the person's one question names the account's chat
// and picture models, the download and the free space for both, and no
// app; licences sit behind Show details. The answer then runs every owner.
func TestStepPicturesJoinTheOneQuestion(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	outcome, err := f.with(w, w.step()).Run(context.Background())
	if err != nil || outcome != stepSetUp {
		t.Fatalf("run = %q, %v", outcome, err)
	}
	if w.asked != 1 {
		t.Fatalf("asked %d questions", w.asked)
	}
	q := w.questions[0]
	if q.Title != "Set up the account's default chat and picture models?" || q.Instruction != "About 15 GB to download." ||
		!strings.HasPrefix(q.Details, "FLUX.2 Klein 4B becomes the default picture model on this account. 20 GB free needed. ") {
		t.Fatalf("question = %+v", q)
	}
	for _, want := range []string{"Licence: Apache-2.0", "Pictures: FLUX.2 Klein 4B", "Licences: Apache-2.0, MIT."} {
		if !strings.Contains(q.Details, want) {
			t.Fatalf("details lack %q: %s", want, q.Details)
		}
	}
	if strings.Contains(q.Details, "permissions") || strings.Contains(q.Instruction+q.Details, f.plan.Assets[0].Download.SHA256) {
		t.Fatalf("question names app permissions or a digest: %+v", q)
	}
	if f.transfer.reserves != 1 || f.configures != 1 || f.chosen != f.plan.Model {
		t.Fatalf("picture part: reserves %d configures %d default %q", f.transfer.reserves, f.configures, f.chosen)
	}
	if w.transfer.reserves != 1 || w.hosted != 1 || w.selects != 1 {
		t.Fatalf("chat part: reserves %d hosted %d selects %d", w.transfer.reserves, w.hosted, w.selects)
	}
	starts := []string{}
	for _, n := range w.notices {
		if strings.HasPrefix(n.Body, "Downloading") {
			starts = append(starts, n.Title+": "+n.Body+" @"+n.Operation)
		}
	}
	if len(starts) != 2 || starts[1] != "Setting up the default picture model: Downloading FLUX.2 Klein 4B, about 15 GB. Activity shows its progress. @op-picture" {
		t.Fatalf("start notices = %v", starts)
	}
	if n := w.last(); n.Title != "Apps are ready" || n.Body != "Apps use Qwen3.6 35B and make pictures on this computer." {
		t.Fatalf("last notice = %+v", n)
	}
	state, _ := w.step().Load(context.Background())
	if !state.Ready() || !state.Pictures || state.PicturePlanID != f.plan.ID {
		t.Fatalf("journal = %+v", state)
	}

	// A rerun with everything in place asks nothing and writes nothing.
	configures, selects := f.configures, f.selects
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepAlreadySetUp || w.asked != 1 {
		t.Fatalf("rerun = %q, %v asked %d", outcome, err, w.asked)
	}
	if f.configures != configures || f.selects != selects || f.transfer.reserves != 1 {
		t.Fatalf("rerun caused effects: configures %d defaults %d reserves %d", f.configures, f.selects, f.transfer.reserves)
	}
	if n := w.last(); n.Title != "Already set up" || n.Body != "Apps use Qwen3.6 35B and make pictures on this computer." {
		t.Fatalf("rerun notice = %+v", n)
	}
	// The person changing the picture default makes the step answer again.
	f.chosen = "another-picture-model"
	w.answer = false
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepAnsweredNotNow || w.asked != 2 {
		t.Fatalf("changed default = %q, %v asked %d", outcome, err, w.asked)
	}
}

// Not now writes only the setup state: no download, preparation or default.
func TestStepPicturesNotNowWritesNothing(t *testing.T) {
	w := newStepWorld(t)
	w.answer = false
	f := newPictureFake(w)
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepAnsweredNotNow {
		t.Fatalf("run = %q, %v", outcome, err)
	}
	if f.transfer.reserves != 0 || f.configures != 0 || f.selects != 0 {
		t.Fatalf("Not now caused effects: reserves %d configures %d defaults %d", f.transfer.reserves, f.configures, f.selects)
	}
}

// Without an installed picture engine the question is about chat alone.
func TestStepPicturesNotOfferedLeaveChatAlone(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	f.offer.Reason = "the reviewed picture engine is no longer installed"
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepSetUp {
		t.Fatalf("run = %q, %v", outcome, err)
	}
	if q := w.questions[0]; q.Title != "Set up the account's default chat model?" || q.Instruction != "About 1 GB to download." || !strings.HasPrefix(q.Details, "1 GB free needed. ") {
		t.Fatalf("question = %+v", q)
	}
	state, _ := w.step().Load(context.Background())
	if state.Pictures || f.configures != 0 || f.selects != 0 {
		t.Fatalf("journal = %+v configures %d defaults %d", state, f.configures, f.selects)
	}
}

// A chat-only answer meets a newly installed picture engine: the step asks
// once for the new work, then completes; the chat model is not downloaded
// again.
func TestStepPicturesAfterAChatOnlyAnswerAskOnce(t *testing.T) {
	w := newStepWorld(t)
	if outcome, err := w.step().Run(context.Background()); err != nil || outcome != stepSetUp {
		t.Fatalf("chat run = %q, %v", outcome, err)
	}
	f := newPictureFake(w)
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepSetUp || w.asked != 2 {
		t.Fatalf("pictures run = %q, %v asked %d", outcome, err, w.asked)
	}
	if q := w.questions[1]; q.Title != "Set up the account's default chat and picture models?" {
		t.Fatalf("second question = %+v", q)
	}
	if w.transfer.reserves != 1 || f.configures != 1 || f.chosen != f.plan.Model {
		t.Fatalf("chat reserves %d configures %d default %q", w.transfer.reserves, f.configures, f.chosen)
	}
}

// Review of 1a98de54a, B1: the chat model is hosted before the picture
// download, while the step is still approved. Remove from OA in that window
// is recorded, and neither the sign-in resume nor the person's Set up after
// an update's Finish hosts the model again; both finish pictures alone. The
// update's Finish itself only stops the work (owner, 2026-11-09).
func TestStepRemovalDuringPictureWorkHolds(t *testing.T) {
	for _, run := range []string{"sign-in resume", "update Finish"} {
		t.Run(run, func(t *testing.T) {
			w := newStepWorld(t)
			f := newPictureFake(w)
			session, signOut := context.WithCancel(context.Background())
			w.waitErr = func(int) error {
				if f.transfer.reserves > 0 {
					signOut()
					return session.Err()
				}
				w.transfer.state = "complete"
				return nil
			}
			if _, err := f.with(w, w.step()).Run(session); !errors.Is(err, context.Canceled) {
				t.Fatalf("first run = %v", err)
			}
			if state, _ := w.step().Load(context.Background()); !state.Approved() || !state.Hosted || w.hosted != 1 {
				t.Fatalf("interrupted journal = %+v hosted %d", state, w.hosted)
			}
			w.hostedNow, w.waitErr = false, nil
			if err := w.step().RecordRemoval(context.Background()); err != nil {
				t.Fatal(err)
			}
			if state, _ := w.step().Load(context.Background()); !state.RemovedFromOA {
				t.Fatalf("removal during picture work was not recorded: %+v", state)
			}
			if run == "update Finish" {
				stop := f.with(w, w.step())
				stop.Finish, stop.Update = true, true
				if outcome, err := stop.Run(context.Background()); err != nil || outcome != stepStoppedByUpdate || w.hosted != 1 || w.asked != 1 {
					t.Fatalf("update Finish = %q, %v hosted %d asked %d", outcome, err, w.hosted, w.asked)
				}
				if n := w.last(); n.Title != "Couldn't finish setup" || n.Body != "Setup paused while OpenAbstractions updated. Open Models and choose Set up." {
					t.Fatalf("stop notice = %+v", n)
				}
				if state, _ := w.step().Load(context.Background()); !state.Approved() || state.Stopped == nil || state.Stopped.Stage != stageUpdate {
					t.Fatalf("stopped journal = %+v", state)
				}
			} else if pending, err := w.step().Pending(context.Background()); err != nil || !pending {
				t.Fatalf("same-build sign-in pending = %v, %v", pending, err)
			}
			s := f.with(w, w.step())
			if outcome, err := s.Run(context.Background()); err != nil || outcome != stepSetUp || w.hosted != 1 || w.hostedNow || w.asked != 2 {
				t.Fatalf("%s = %q, %v hosted %d asked %d", run, outcome, err, w.hosted, w.asked)
			}
			if n := w.last(); n.Title != "Apps are ready" || n.Body != "Apps make pictures on this computer." {
				t.Fatalf("notice = %+v", n)
			}
			finish := f.with(w, w.step())
			finish.Finish = true
			if outcome, err := finish.Run(context.Background()); err != nil || !outcome.NothingToSetUp() || w.hosted != 1 || w.hostedNow {
				t.Fatalf("update Finish afterwards = %q, %v hosted %d", outcome, err, w.hosted)
			}
		})
	}
}

// Signing out during the picture download resumes the same job without a
// second start notice.
func TestStepPicturesResumeTheSameJob(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	// Sign-out ends the run's context while the picture job runs.
	session, signOut := context.WithCancel(context.Background())
	w.waitErr = func(n int) error {
		if f.transfer.reserves > 0 {
			signOut()
			return session.Err()
		}
		w.transfer.state = "complete"
		return nil
	}
	if _, err := f.with(w, w.step()).Run(session); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	if pending, _ := w.step().Pending(context.Background()); !pending || f.transfer.reserves != 1 {
		t.Fatalf("pending %v reserves %d", pending, f.transfer.reserves)
	}
	job := f.transfer.submits[0]
	w.waitErr = nil
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepSetUp || w.asked != 2 {
		t.Fatalf("resumed = %q, %v asked %d", outcome, err, w.asked)
	}
	for _, key := range f.transfer.submits {
		if key != job {
			t.Fatalf("resume submitted %q, first run %q", key, job)
		}
	}
	starts := 0
	for _, n := range w.notices {
		if strings.HasPrefix(n.Body, "Downloading FLUX") {
			starts++
		}
	}
	if f.transfer.reserves != 1 || starts != 1 {
		t.Fatalf("reserves %d picture start notices %d", f.transfer.reserves, starts)
	}
}

// Review 25 A3: a picture failure leaves a working chat model Ready, with
// one notice and no raw reason; the next run tries pictures again.
func TestStepPicturesFailureKeepsChatReady(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	f.configureErr = errors.New("lemonade: load refused at revision 7")
	if outcome, err := f.with(w, w.step()).RunAndReport(context.Background()); err != nil || outcome != stepSetUp {
		t.Fatalf("a picture failure hid a working chat model: %q, %v", outcome, err)
	}
	if n := w.last(); n.Title != "Apps are ready; couldn't finish setup" || n.Body != "Apps use Qwen3.6 35B on this computer. Pictures could not be set up. Open Models and choose Set up." {
		t.Fatalf("failure notice = %+v", n)
	}
	state, _ := w.step().Load(context.Background())
	if !state.Ready() || !state.Selected || !state.PicturesStopped || f.selects != 0 {
		t.Fatalf("journal = %+v defaults %d", state, f.selects)
	}
	reserves := w.transfer.reserves
	f.configureErr = nil
	if outcome, err := f.with(w, w.step()).RunAndReport(context.Background()); err != nil || outcome != stepSetUp || w.asked != 2 {
		t.Fatalf("retry = %q, %v asked %d", outcome, err, w.asked)
	}
	if state, _ := w.step().Load(context.Background()); state.PicturesStopped || f.chosen != f.plan.Model || w.transfer.reserves != reserves {
		t.Fatalf("after retry = %+v default %q reserves %d", state, f.chosen, w.transfer.reserves)
	}
	if n := w.last(); n.Title != "Apps are ready" {
		t.Fatalf("retry notice = %+v", n)
	}
	w2 := newStepWorld(t)
	f2 := newPictureFake(w2)
	s := f2.with(w2, w2.step())
	s.Owners.Wait = func(context.Context) error {
		w2.transfer.state, f2.transfer.state = "complete", "failed"
		return nil
	}
	if outcome, err := s.RunAndReport(context.Background()); err != nil || outcome != stepSetUp {
		t.Fatalf("a failed picture download hid a working chat model: %q, %v", outcome, err)
	}
	if n := w2.last(); n.Title != "Apps are ready; couldn't finish setup" || n.Body != "Apps use Qwen3.6 35B on this computer. The picture model download stopped before it finished. Open Models and choose Set up." {
		t.Fatalf("download failure notice = %+v", n)
	}
	// Trying again asks and resubmits the same failed download.
	retry := f2.with(w2, w2.step())
	retry.Owners.Wait = func(context.Context) error { f2.transfer.state = "complete"; return nil }
	if outcome, err := retry.RunAndReport(context.Background()); err != nil || outcome != stepSetUp || w2.asked != 2 {
		t.Fatalf("download retry = %q, %v asked %d", outcome, err, w2.asked)
	}
	if state, _ := w2.step().Load(context.Background()); state.PicturesStopped || f2.transfer.reserves != 1 || len(f2.transfer.submits) < 2 {
		t.Fatalf("after retry = %+v reserves %d submits %d", state, f2.transfer.reserves, len(f2.transfer.submits))
	}
}

// An app's RequestSetup reaches the person as the step's one question,
// naming the app that asked; the answer stays the person's.
func TestStepNamesTheRequestingApp(t *testing.T) {
	w := newStepWorld(t)
	s := w.step()
	s.Requester = &StepRequester{App: "Quill Editor", Use: UseCode}
	w.answer = false
	if outcome, err := s.Run(context.Background()); err != nil || outcome != stepAnsweredNotNow {
		t.Fatalf("run = %q, %v", outcome, err)
	}
	if q := w.questions[0]; q.Title != "Quill Editor wants to set up a chat model for this account. Set it up?" || q.Instruction != "About 1 GB to download." ||
		!strings.HasPrefix(q.Details, "Quill Editor can use this model. ") {
		t.Fatalf("question = %+v", q)
	}
	if w.transfer.reserves != 0 || w.selects != 0 {
		t.Fatal("a request caused effects before the person's answer")
	}
	if got := (StepRequester{App: "Easel Studio", Use: UseImage}).sentence(); got != "Set up pictures for Easel Studio?" {
		t.Fatalf("image sentence = %q", got)
	}
}

// Review B1 (2026-11-09): a Ready step whose picture model no longer reads
// configured (a stale preparing flag) is still answered work. The
// installer's Finish after an update leaves it stopped: no configure, no
// question, one stop notice, and no build that sign-in would resume it for.
func TestStepFinishAfterUpdateLeavesReadyWorkStopped(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome != stepSetUp {
		t.Fatalf("first run = %q, %v", outcome, err)
	}
	f.configures = 0 // the picture model now reads not configured
	hosted := w.hosted
	finish := f.with(w, w.step())
	finish.Finish, finish.Update = true, true
	outcome, err := finish.Run(context.Background())
	if err != nil || outcome != stepStoppedByUpdate {
		t.Fatalf("update Finish = %q, %v", outcome, err)
	}
	if f.configures != 0 || w.hosted != hosted || w.asked != 1 {
		t.Fatalf("update Finish ran work: configures %d hosted %d→%d asked %d", f.configures, hosted, w.hosted, w.asked)
	}
	if n := w.last(); n.Title != "Couldn't finish setup" || n.Body != "Setup paused while OpenAbstractions updated. Open Models and choose Set up." {
		t.Fatalf("stop notice = %+v", n)
	}
	state, _ := w.step().Load(context.Background())
	if !state.Ready() || state.Stopped == nil || state.Stopped.Stage != stageUpdate || state.Build != "" {
		t.Fatalf("stopped journal = %+v", state)
	}
	// The person's Set up afterwards prepares the picture model again.
	if outcome, err := f.with(w, w.step()).Run(context.Background()); err != nil || outcome == stepStoppedByUpdate || f.configures != 1 {
		t.Fatalf("Set up = %q, %v configures %d", outcome, err, f.configures)
	}
}
