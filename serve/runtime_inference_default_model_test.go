package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// pictureDefaultFixture is one local picture host serving one model, a
// runtime selection store and a provider resolving through it.
type pictureDefaultFixture struct {
	o   *inferenceOperator
	p   *inference.Provider
	app inference.Subject
}

func newPictureDefaultFixture(t *testing.T, models ...string) *pictureDefaultFixture {
	t.Helper()
	return newPictureDefaultFixtureWith(t, nil, models...)
}

// newPictureDefaultFixtureWith adds other hosts the caller may complete.
func newPictureDefaultFixtureWith(t *testing.T, others []*router.Host, models ...string) *pictureDefaultFixture {
	t.Helper()
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			data := []map[string]string{}
			for _, model := range models {
				data = append(data, map[string]string{"id": model})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(png)}}})
	}))
	t.Cleanup(server.Close)
	host := router.OpenAICompatible("picture-host", server.URL, "/v1", models)
	host.Profiles = []string{router.ProfileImage}
	host.BindingID = "fixture-picture"
	rt := router.New(append([]*router.Host{host}, others...)...)
	rt.Survey()
	rights, _, _ := inputAsks(t)
	rights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string { return "" }
	app := inference.Subject{Account: rights.owner, Program: setupTestApp}
	for _, h := range append([]*router.Host{host}, others...) {
		if err := rights.policy.Set(rwire.Subject{Account: app.Account, Program: app.Program}, inference.ActionComplete, inference.ResourceHost(h.Name), true); err != nil {
			t.Fatal(err)
		}
	}
	o := &inferenceOperator{dir: t.TempDir(), router: rt, credentials: &runtimeCredentials{runtimeRights: rights}}
	p, err := inference.New(inference.Config{
		Router: rt, ResolveSelectionV2: o.ResolveSelectionV2, Decide: o.credentials.decideInference,
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "unavailable"
		},
		LocalHTTP: func(context.Context, *router.Host) (*http.Client, error) { return server.Client(), nil },
		PrepareContentWrite: func(context.Context, inference.Subject, string, string, int64) (inference.ContentCommitter, inference.ContentOutcome) {
			return func(context.Context, string, []byte) inference.ContentOutcome { return inference.ContentResolved }, inference.ContentResolved
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return &pictureDefaultFixture{o: o, p: p, app: app}
}

// writeEarlierStore writes the store as an earlier version left it: account
// defaults with no mark of who chose them.
func (f *pictureDefaultFixture) writeEarlierStore(t *testing.T, profile string, models ...string) {
	t.Helper()
	policy := iwire.SelectionPolicyV2{Name: profile}
	for _, model := range models {
		policy.Candidates = append(policy.Candidates, iwire.SelectionCandidateV2{Model: model, Placement: iwire.CandidatePlacementLocal})
	}
	raw, err := json.Marshal(selectionIndex{Version: 1, Next: 1, Records: []selectionRecord{
		{Account: f.app.Account, Policy: policy, Revision: "selection-v1:0000000000000001"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.o.selectionPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *pictureDefaultFixture) startPicture(t *testing.T) iwire.AdmissionV2 {
	t.Helper()
	return f.p.StartImageV2(t.Context(), f.app, iwire.ImageRequestV2{Target: iwire.Target{SelectionPolicy: "oa-image-default"},
		Content: iwire.ImageRequestContent{Mode: iwire.ImageModeGenerate, Prompt: "a lighthouse", Size: "1024x1024", Count: 1,
			Guarantees: []iwire.RequestGuarantee{}, Extensions: map[string]string{}}})
}

// The picture default an earlier Setup wrote names a model this PC
// lacks, and another picture model is served: a request without a model
// runs on the served one and names both.
func TestEarlierPictureDefaultNotHereUsesTheServedModel(t *testing.T) {
	f := newPictureDefaultFixture(t, "present-picture")
	f.writeEarlierStore(t, router.ProfileImage, "absent-picture")
	a := f.startPicture(t)
	if a.Outcome != iwire.StartOutcomeAccepted || a.Model != "present-picture" || a.PreferredModel != "absent-picture" ||
		a.SelectionReason == nil || *a.SelectionReason != iwire.SelectionReasonPreferredRouteUnavailable {
		t.Fatalf("picture without a model: %+v", a)
	}
}

// A picture default the person saved stays as saved: with its model gone the
// request names it and runs nothing else.
func TestEffectiveSelectionPersonChoiceNotHere(t *testing.T) {
	f := newPictureDefaultFixture(t, "present-picture")
	saved := iwire.SelectionPolicyV2{Name: router.ProfileImage, Candidates: []iwire.SelectionCandidateV2{{Model: "absent-picture", Placement: iwire.CandidatePlacementLocal}}}
	change := f.o.putSelectionScopeV2(t.Context(), inference.Subject{Account: f.app.Account}, "", saved)
	if change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("save: %+v", change)
	}
	if a := f.startPicture(t); a.Outcome != iwire.StartOutcomeNoHost || a.Reason != "selection:not_here" {
		t.Fatalf("person's choice not here: %+v", a)
	}
	read := f.o.ReadEffective(t.Context(), f.app, "oa-image-default")
	if read.Revision != change.Revision || read.Policy == nil || read.Policy.Candidates[0].Model != "absent-picture" {
		t.Fatalf("effective read swapped the person's choice: %+v", read)
	}
}

// The first read marks the earlier defaults once. A save clears the mark of
// its record, and a store that cannot be decoded ends the request unchanged.
func TestSelectionStoreMarksEarlierDefaultsOnce(t *testing.T) {
	f := newPictureDefaultFixture(t, "present-picture")
	f.writeEarlierStore(t, router.ProfileImage, "absent-picture")
	read := f.o.ReadEffective(t.Context(), f.app, "oa-image-default")
	if read.Outcome != iwire.SelectionReadOutcomeFound || read.Revision != "" || read.Policy == nil || read.Policy.Candidates[0].Model != "present-picture" {
		t.Fatalf("effective read of an earlier default not here: %+v", read)
	}
	raw, err := os.ReadFile(f.o.selectionPath())
	if err != nil {
		t.Fatal(err)
	}
	var stored selectionIndex
	if err := json.Unmarshal(raw, &stored); err != nil || !stored.Marked || stored.Records[0].ChosenBy != chosenByOA || stored.Records[0].Revision != "selection-v1:0000000000000001" {
		t.Fatalf("marked store: %s", raw)
	}
	f.startPicture(t)
	if again, _ := os.ReadFile(f.o.selectionPath()); string(again) != string(raw) {
		t.Fatalf("a second read rewrote the store: %s", again)
	}
	saved := iwire.SelectionPolicyV2{Name: router.ProfileImage, Candidates: []iwire.SelectionCandidateV2{{Model: "absent-picture", Placement: iwire.CandidatePlacementLocal}}}
	if change := f.o.putSelectionScopeV2(t.Context(), inference.Subject{Account: f.app.Account}, "selection-v1:0000000000000001", saved); change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("save: %+v", change)
	}
	if a := f.startPicture(t); a.Reason != "selection:not_here" {
		t.Fatalf("a saved choice was looked past: %+v", a)
	}
	broken := []byte(`{"version":1`)
	if err := os.WriteFile(f.o.selectionPath(), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if a := f.startPicture(t); a.Outcome != iwire.StartOutcomeUnavailable || a.Reason != "selection:unavailable" {
		t.Fatalf("unreadable store: %+v", a)
	}
	if after, _ := os.ReadFile(f.o.selectionPath()); string(after) != string(broken) {
		t.Fatalf("an unreadable store changed: %s", after)
	}
}

// OA's pick goes by facts: the model last run, then the largest loaded, then
// the smallest digest. The names sort the opposite way.
func TestLocalPickOrdersByFactsNotNames(t *testing.T) {
	choices := []localChoice{
		{model: "a-model", digest: "sha256:ff"},
		{model: "b-model", digest: "sha256:01"},
		{model: "c-model"},
	}
	sortLocalChoices(choices)
	if choices[0].model != "b-model" || choices[2].model != "c-model" {
		t.Fatalf("by digest: %+v", choices)
	}
	choices = append(choices, localChoice{model: "d-model", fitBytes: 8 << 30}, localChoice{model: "e-model", fitBytes: 4 << 30})
	sortLocalChoices(choices)
	if choices[0].model != "d-model" || choices[1].model != "e-model" {
		t.Fatalf("by size that fits: %+v", choices)
	}
	choices = append(choices, localChoice{model: "z-model", lastRun: true})
	sortLocalChoices(choices)
	if choices[0].model != "z-model" {
		t.Fatalf("by last run: %+v", choices)
	}
}

// A store with no account default gets the mark once too, and a store the
// mark cannot be written to still answers from the marked index in memory.
func TestSelectionStoreMarkWrittenWithoutDefaultsAndServedWhenUnwritable(t *testing.T) {
	f := newPictureDefaultFixture(t, "present-picture")
	policy := iwire.SelectionPolicyV2{Name: "pictures", Candidates: []iwire.SelectionCandidateV2{{Model: "present-picture", Placement: iwire.CandidatePlacementLocal}}}
	raw, err := json.Marshal(selectionIndex{Version: 1, Next: 1, Records: []selectionRecord{
		{Account: f.app.Account, Program: f.app.Program, Policy: policy, Revision: "selection-v1:0000000000000001"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.o.selectionPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if read := f.o.ReadEffective(t.Context(), f.app, "pictures"); read.Outcome != iwire.SelectionReadOutcomeFound {
		t.Fatalf("read: %+v", read)
	}
	var stored selectionIndex
	if after, _ := os.ReadFile(f.o.selectionPath()); json.Unmarshal(after, &stored) != nil || !stored.Marked {
		t.Fatalf("store without account defaults stays unmarked: %s", after)
	}
	f.writeEarlierStore(t, router.ProfileImage, "absent-picture")
	f.o.dir = filepath.Join(f.o.dir, "unwritable")
	if err := os.MkdirAll(f.o.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	earlier, _ := os.ReadFile(filepath.Join(filepath.Dir(f.o.dir), selectionFile))
	if err := os.WriteFile(f.o.selectionPath(), earlier, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.o.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.o.selectionPath(), 0o600); _ = os.Chmod(f.o.dir, 0o700) })
	read := f.o.ReadEffective(t.Context(), f.app, "oa-image-default")
	if read.Outcome != iwire.SelectionReadOutcomeFound || read.Policy == nil || read.Policy.Candidates[0].Model != "present-picture" {
		t.Fatalf("an unwritable store refused: %+v", read)
	}
	if after, _ := os.ReadFile(f.o.selectionPath()); string(after) != string(earlier) {
		t.Fatalf("the unwritable store changed: %s", after)
	}
}

// A host with no list whose engine is starting or updating may hold the
// saved model: a request without a model waits there. An engine that is
// turned off or failed to start has no list coming, and OA's pick serves at
// once.
func TestEarlierDefaultWaitsWhileItsHostHasNoList(t *testing.T) {
	for _, state := range []struct {
		name    string
		pending bool
	}{{"turned off", false}, {"failed to start", false}, {"updating", true}} {
		t.Run(state.name, func(t *testing.T) {
			var listed atomic.Bool
			starting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !listed.Load() {
					http.Error(w, "down", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{}})
			}))
			t.Cleanup(starting.Close)
			other := router.OpenAICompatible("starting-host", starting.URL, "/v1", nil)
			other.Profiles = []string{router.ProfileImage}
			other.BindingID = "fixture-starting"
			other.ListPending = func() bool { return state.pending && !listed.Load() }
			f := newPictureDefaultFixtureWith(t, []*router.Host{other}, "present-picture")
			f.writeEarlierStore(t, router.ProfileImage, "absent-picture")
			a := f.startPicture(t)
			if !state.pending {
				if a.Outcome != iwire.StartOutcomeAccepted || a.Model != "present-picture" {
					t.Fatalf("a host with no list coming held the request: %+v", a)
				}
				return
			}
			if a.Outcome != iwire.StartOutcomeUnavailable || a.Reason != "selection:waiting" {
				t.Fatalf("a host without a list let the request move on: %+v", a)
			}
			listed.Store(true)
			if err := f.o.router.SurveyContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			if a := f.startPicture(t); a.Outcome != iwire.StartOutcomeAccepted || a.Model != "present-picture" {
				t.Fatalf("after the list: %+v", a)
			}
		})
	}
}

// Right after a start, with no journal, OA picks the largest model whose
// weights fit whole in the card's memory; names and digests run the other
// way. With the memory unknown the smallest digest wins, and a journal entry
// for a smaller model wins over size.
func TestLocalPickTakesTheLargestThatFits(t *testing.T) {
	f := newPictureDefaultFixture(t, "a-picture", "b-picture", "c-picture")
	f.o.router.SetHeld([]router.HeldObject{
		{Store: "fixture-store", Names: []string{"a-picture"}, Digest: "sha256:cc", Evidence: content.EvidenceHashed, Size: 16 << 30},
		{Store: "fixture-store", Names: []string{"b-picture"}, Digest: "sha256:bb", Evidence: content.EvidenceHashed, Size: 3 << 30},
		{Store: "fixture-store", Names: []string{"b-picture"}, Digest: "sha256:bd", Evidence: content.EvidenceHashed, Size: 3 << 30, Entry: 1},
		{Store: "fixture-store", Names: []string{"c-picture"}, Digest: "sha256:aa", Evidence: content.EvidenceHashed, Size: 1 << 30},
	})
	if err := f.o.router.SurveyContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	pick := func() string {
		t.Helper()
		record, ok, err := f.o.localSelectionDefault(t.Context(), f.app, "oa-image-default", router.ProfileImage)
		if err != nil || !ok {
			t.Fatalf("no pick: %v", err)
		}
		return record.Policy.Candidates[0].Model
	}
	f.o.cardPool = func() int64 { return 8 << 30 }
	if got := pick(); got != "b-picture" {
		t.Fatalf("with an 8 GB card OA picked %s", got)
	}
	f.o.cardPool = func() int64 { return 0 }
	if got := pick(); got != "c-picture" {
		t.Fatalf("with the memory unknown OA picked %s", got)
	}
	journal, err := inference.OpenJournal(filepath.Join(t.TempDir(), "journal"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(inference.Record{Profile: router.ProfileImage, Host: "picture-host", Model: "c-picture", Outcome: "completed"}); err != nil {
		t.Fatal(err)
	}
	f.o.journal = journal
	f.o.cardPool = func() int64 { return 8 << 30 }
	if got := pick(); got != "c-picture" {
		t.Fatalf("the model this account last ran lost to %s", got)
	}
}

// Right after the runtime's start an engine that starts on demand has not
// run: its host lists its declared models, and a saved choice of the person
// and a default OA marked both stay on their own model there.
func TestSavedChoiceOnAnIdleEngineStaysOnItsModel(t *testing.T) {
	for _, state := range []struct {
		name   string
		person bool
	}{{"person's choice", true}, {"marked default", false}} {
		t.Run(state.name, func(t *testing.T) {
			idle, err := router.NewNative("idle-picture-host", "unused", listen.ServerExpectation{Principal: identity.User{Kind: "posix", UID: 1}, Program: "/provider"},
				[]string{"idle-picture"}, []string{router.ProfileImage}, router.WithSurveyReady(func() bool { return false }))
			if err != nil {
				t.Fatal(err)
			}
			idle.BindingID = "fixture-idle"
			f := newPictureDefaultFixtureWith(t, []*router.Host{idle}, "present-picture")
			if state.person {
				saved := iwire.SelectionPolicyV2{Name: router.ProfileImage, Candidates: []iwire.SelectionCandidateV2{{Model: "idle-picture", Placement: iwire.CandidatePlacementLocal}}}
				if change := f.o.putSelectionScopeV2(t.Context(), inference.Subject{Account: f.app.Account}, "", saved); change.Outcome != iwire.EditOutcomeApplied {
					t.Fatalf("save: %+v", change)
				}
			} else {
				f.writeEarlierStore(t, router.ProfileImage, "idle-picture")
			}
			a := f.startPicture(t)
			if a.Reason == "selection:not_here" || a.Reason == "selection:waiting" || a.Model == "present-picture" || a.Host == "picture-host" {
				t.Fatalf("the idle engine's model was passed over: %+v", a)
			}
			t.Logf("idle engine answer: %+v", a)
		})
	}
}
