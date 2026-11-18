//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// heldTemplateModel is the model of the held offer the template package
// offers.
const heldTemplateModel = "template-held"

// heldTemplateFile is a .safetensors file whose header's "text" is words,
// the model file the engine template reads.
func heldTemplateFile(words string) []byte {
	header := []byte(`{"__metadata__":{"text":"` + words + `"}}`)
	out := binary.LittleEndian.AppendUint64(nil, uint64(len(header)))
	return append(out, header...)
}

// heldTemplateOffer is the template package's models.json with one offer
// of heldTemplateModel whose weights are file.
func heldTemplateOffer(file []byte) (models []byte, digest string) {
	sum := sha256.Sum256(file)
	digest = "sha256:" + hex.EncodeToString(sum[:])
	offers := registration.ModelOffers{Offers: []registration.ModelOffer{{
		Model: heldTemplateModel, Title: "Template Held", Engine: "engine-template", Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "held.safetensors", Artifact: request.Artifact{Digest: digest, Size: int64(len(file))},
			Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/held.safetensors"}}}},
	}}}
	return registration.EncodeModelOffers(&offers), digest
}

// heldTemplate is the installed template with its runtime's providers.
type heldTemplate struct {
	templateInUse
	p *runtimeProviders
	// inventory is what the test adds to the composed inventory the store
	// lists read.
	inventory *atomic.Pointer[[]router.HeldObject]
}

// installHeldTemplate installs the template package of repo, this checkout
// when empty, offering file as heldTemplateModel.
func installHeldTemplate(t *testing.T, repo, words string, file []byte) (heldTemplate, string) {
	t.Helper()
	models, digest := heldTemplateOffer(file)
	var composed atomic.Pointer[runtimeProviders]
	inventory := &atomic.Pointer[[]router.HeldObject]{}
	inventory.Store(&[]router.HeldObject{})
	u := installTemplate(t, templateInstall{words: words, repo: repo, models: models, providers: func(p *runtimeProviders) {
		if p.storeLists != nil {
			read := p.storeLists.holdings
			p.storeLists.holdings = func() []router.HeldObject { return append(read(), *inventory.Load()...) }
		}
		composed.Store(p)
	}})
	p := composed.Load()
	if p == nil || p.storeLists == nil {
		t.Fatal("the runtime composed no providers with store lists")
	}
	return heldTemplate{u, p, inventory}, digest
}

// place puts file in the runtime's held folder as a download's link does
// and answers its object in oa-models.
func (h heldTemplate) place(t *testing.T, digest string, file []byte) string {
	t.Helper()
	held := h.p.heldFolder()
	if held == "" {
		t.Fatal("the runtime names no held folder")
	}
	short := heldPlaceKey(digest)
	if err := os.MkdirAll(filepath.Join(held, short), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(held, short, "held.safetensors"), file, 0o600); err != nil {
		t.Fatal(err)
	}
	return short + "/held.safetensors"
}

// host runs the held-offer pass over an inventory in which oa-models holds
// digest as object, hashed, and has the runtime's registry projection
// take the change; the store lists read the same holding.
func (h heldTemplate) host(t *testing.T, digest, object string) {
	t.Helper()
	h.inventory.Store(&[]router.HeldObject{{Store: heldPlaceStore, Names: []string{object}, Digest: digest, Evidence: content.EvidenceHashed, Object: object}})
	m := heldGGUF(heldPlaceStore, object, digest, map[string]string{"format": "safetensors"})
	m.Manifest.Entries[0].Evidence = content.EvidenceHashed
	inv := storageservice.ComposedInventory{Stores: readStores(heldPlaceStore), Manifests: []content.ManifestHolders{m}}
	if _, err := h.p.reconcileModelHost(t.Context(), inv, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if err := h.p.refreshProgramRegistrationsChecked(); err != nil {
		t.Fatal(err)
	}
}

// child is the template provider's running process id, 0 when none runs.
func (h heldTemplate) child() int {
	h.p.mu.Lock()
	s := h.p.supervisors["engine-template"]
	h.p.mu.Unlock()
	if s == nil {
		return 0
	}
	if c := s.liveServerChild(); c != nil {
		return c.process.PID
	}
	return 0
}

// started is what the template provider's running process started with.
func (h heldTemplate) started() ([]string, bool) {
	l := h.p.storeLists
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.started["engine-template"]
	return slices.Clone(s), ok
}

// listed is the stores the template provider's list file names.
func (h heldTemplate) listed(t *testing.T) []string {
	t.Helper()
	d := providerDeclaration{Name: "engine-template", Program: h.program}
	c, err := source.LoadConfig(filepath.Join(h.p.storeLists.dir, providerStoreListName(d)))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range c.ExtraRoots {
		out = append(out, r.Store)
	}
	return out
}

func (u templateInUse) askModel(t *testing.T, model string, max int64) templateTurn {
	reply, err := u.chat.Complete(t.Context(), inferenceclient.Request{Model: model, Options: &inferenceclient.Options{MaxOutput: max},
		Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Answer."}}}}})
	return templateTurn{reply, err}
}

// TestAProviderWhoseListGainsAStoreStartsAgainAfterItsOpenAnswer installs
// the engine template package with an offer and has a recipe of that offer
// naming the store oa-models arrive while an answer is open. The open
// answer ends with every word; the next call is answered by a new process
// that started with oa-models on its list; three more passes start
// nothing.
func TestAProviderWhoseListGainsAStoreStartsAgainAfterItsOpenAnswer(t *testing.T) {
	file := heldTemplateFile("held words")
	first := strings.TrimSpace(strings.Repeat("first ", 150))
	h, digest := installHeldTemplate(t, "", first, file)
	before := h.child()
	if before == 0 {
		t.Fatal("no template provider runs after the first answer")
	}
	if s, _ := h.started(); slices.Contains(s, heldPlaceStore) {
		t.Fatalf("the provider started with %q before any recipe", s)
	}
	object := h.place(t, digest, file)
	open := h.openAnswer(t, 400)
	h.host(t, digest, object)

	r := awaitTurn(t, open, "the open answer")
	if r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || r.words() != first {
		t.Errorf("the answer open while the list gained a store ended %v %s %q with %d characters, want every word", r.err, r.reply.Outcome, r.reply.Reason, len(r.words()))
	}
	next := h.ask(t.Context(), 4)
	if next.err != nil || next.reply.Outcome != inferenceclient.ReplyOutcomeCompleted {
		t.Fatalf("the call after the open answer: %v %s %q", next.err, next.reply.Outcome, next.reply.Reason)
	}
	after := h.child()
	if after == 0 || after == before {
		t.Fatalf("the call after the list gained a store was answered by process %d, the first was %d", after, before)
	}
	if s, ok := h.started(); !ok || !slices.Contains(s, heldPlaceStore) {
		t.Fatalf("the new process started with %q (%v), want %s", s, ok, heldPlaceStore)
	}
	if l := h.listed(t); !slices.Equal(l, []string{heldPlaceStore}) {
		t.Fatalf("the list names %q", l)
	}
	for i := range 3 {
		h.p.relaunchForStoreLists(t.Context())
		if now := h.child(); now != after {
			t.Fatalf("pass %d with an unchanged list: process %d runs, want %d", i+1, now, after)
		}
	}
	if r := h.ask(t.Context(), 4); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || h.child() != after {
		t.Errorf("a call after the passes: %v %s %q by process %d, want %d", r.err, r.reply.Outcome, r.reply.Reason, h.child(), after)
	}
}

// installedPackageLibrary is the commit whose model server library the
// engine packages a person has installed today were built with: it reads
// its store list once, at its start.
const installedPackageLibrary = "92c44548ed"

// exportCheckout writes paths of this repository at commit into a folder
// of the test and answers the folder.
func exportCheckout(t *testing.T, commit string, paths ...string) string {
	t.Helper()
	dir := t.TempDir()
	archive := filepath.Join(t.TempDir(), "checkout.tar")
	args := append([]string{"-C", "..", "archive", "--output", archive, commit}, paths...)
	if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git archive %s: %v\n%s", commit, err, out)
	}
	tar := filepath.Join(os.Getenv("SystemRoot"), "System32", "tar.exe")
	if out, err := exec.CommandContext(t.Context(), tar, "-xf", archive, "-C", dir).CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	return dir
}

// holdInRouter tells the router that oa-models holds digest as object,
// hashed, as the runtime's inventory does once a download is linked there.
func (h heldTemplate) holdInRouter(t *testing.T, digest, object string) {
	t.Helper()
	if h.p.hostBindings == nil || h.p.hostBindings.router == nil {
		t.Fatal("the providers have no router")
	}
	r := h.p.hostBindings.router
	r.SetHeld(append(r.Held(), router.HeldObject{Store: heldPlaceStore, Names: []string{object}, Digest: digest, Evidence: content.EvidenceHashed,
		Descriptor: map[string]string{"format": "safetensors"}, Object: object}))
}

// TestAnInstalledPackageServesAHeldFileAfterOneRestart builds the engine
// template package with the model server library of the packages a person
// has installed, which reads its store list only at its start. When a
// recipe of its offer names a file in oa-models, the runtime starts the
// provider once more; the new process reads the list at its start and
// answers the offer's model from the file by its path below the held
// folder, and the package's own model keeps answering. Three more passes
// start nothing.
func TestAnInstalledPackageServesAHeldFileAfterOneRestart(t *testing.T) {
	if os.Getenv("OA_ENDPOINT_VCVARS") == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	repo := exportCheckout(t, installedPackageLibrary, "go.work", "openabstractions-flat", "adopters/engine-template")
	file := heldTemplateFile("held words")
	h, digest := installHeldTemplate(t, repo, "own words", file)
	before := h.child()
	object := h.place(t, digest, file)
	h.host(t, digest, object)
	h.holdInRouter(t, digest, object)

	r := startPastActivation(t, func() templateTurn { return h.askModel(t, heldTemplateModel, 4) }, func(r templateTurn) bool {
		return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
	})
	if r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || r.words() != "held words" {
		t.Fatalf("the held model: %v %s %q with %q, want the held file's words", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	}
	after := h.child()
	if after == 0 || after == before {
		t.Fatalf("the held model was answered by process %d, the first was %d", after, before)
	}
	if s, ok := h.started(); !ok || !slices.Contains(s, heldPlaceStore) {
		t.Fatalf("the new process started with %q (%v), want %s", s, ok, heldPlaceStore)
	}
	if own := h.ask(t.Context(), 4); own.err != nil || own.words() != "own words" {
		t.Errorf("the package's own model: %v %s %q with %q", own.err, own.reply.Outcome, own.reply.Reason, own.words())
	}
	for i := range 3 {
		h.p.relaunchForStoreLists(t.Context())
		if now := h.child(); now != after {
			t.Fatalf("pass %d with an unchanged list: process %d runs, want %d", i+1, now, after)
		}
	}
}
