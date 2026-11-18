//go:build windows

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go/client"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// templateModelBytes is a model file the template's engine reads: a
// .safetensors file with no tensors whose header metadata holds text, and a
// description that makes it as long as the smallest model file the
// runtime's model store takes.
func templateModelBytes(t *testing.T, text string) []byte {
	t.Helper()
	header, err := json.Marshal(map[string]map[string]string{"__metadata__": {"text": text, "description": strings.Repeat("a test model ", 8)}})
	if err != nil {
		t.Fatal(err)
	}
	header = append(header, bytes.Repeat([]byte(" "), (8-len(header)%8)%8)...)
	return append(binary.LittleEndian.AppendUint64(nil, uint64(len(header))), header...)
}

// offerBed is the engine template's package installed for this account,
// offering models whose files a server on 127.0.0.1 serves, with a real
// runtime on the product's layout: Download's root is <state>/jobs.
type offerBed struct {
	t     *testing.T
	root  string
	tools string
	// engine is the package's engine and facet its provider facet.
	engine   string
	facet    string
	program  string
	panel    string
	lastRows string
	options  runtimeFlags
	stop     func()
	files    map[string][]byte
	offers   []map[string]any
}

// offerFile is one file of an offer: role, name and body.
type offerFile struct {
	role, name string
	body       []byte
}

func newOfferBed(t *testing.T) *offerBed {
	t.Helper()
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	return newPackageOfferBed(t, "engine-template", "engine-template", func(tools string) (string, string) {
		root := filepath.Join(tools, enginePackagesDir, "engine-template")
		packTemplateRoot(t, vcvars, root)
		return root, filepath.Join(root, "engine-template-provider.exe")
	})
}

// newSdOfferBed is the bed with OpenAbstractions for stable-diffusion.cpp
// installed: its picture facet serves the stand-in engine, whose package
// takes a diffusion model, a text encoder and a VAE.
func newSdOfferBed(t *testing.T) *offerBed {
	t.Helper()
	return newPackageOfferBed(t, "sdcpp", "modelhost-media", func(tools string) (string, string) {
		pkg := stageSdPackage(t, tools, "")
		return pkg.root, pkg.program
	})
}

// newPackageOfferBed installs the package stage makes in the tools folder
// and answers its bed.
func newPackageOfferBed(t *testing.T, engine, facet string, stage func(tools string) (root, program string)) *offerBed {
	t.Helper()
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	b := &offerBed{t: t, tools: tools, engine: engine, facet: facet, files: map[string][]byte{}}
	b.root, b.program = stage(tools)
	// The package root lies in the installation's engines folder, where its
	// models.json is read.
	standingInstallFolders = func() []string { return []string{tools} }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, b.program) }
	imageIsOurs(t, true)
	return b
}

// offer adds an offer of model to the package's models.json, with its files
// served on 127.0.0.1.
func (b *offerBed) offer(server *httptest.Server, model, title string, modalities []string, files ...offerFile) {
	b.t.Helper()
	var list []map[string]any
	for _, f := range files {
		b.files[f.name] = f.body
		list = append(list, map[string]any{"role": f.role, "name": f.name, "path": f.name,
			"artifact": map[string]any{"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(f.body)), "size": len(f.body)},
			"sources":  []map[string]string{{"scheme": "http", "locator": server.URL + "/" + f.name}}})
	}
	b.offers = append(b.offers, map[string]any{"model": model, "title": title, "engine": b.engine,
		"modalities": modalities, "license": "MIT", "files": list})
	encoded, err := json.Marshal(map[string]any{"offers": b.offers})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.root, "models.json"), encoded, 0o600); err != nil {
		b.t.Fatal(err)
	}
	writeSums(b.t, b.root)
}

// serve answers the offered files and counts each answer.
func (b *offerBed) serve() *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		body, ok := b.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, name, time.Unix(1, 0), bytes.NewReader(body))
	}))
	b.t.Cleanup(server.Close)
	return server
}

// start runs the runtime on the bed's state and lets this test binary chat
// with the package's provider.
func (b *offerBed) start() {
	b.t.Helper()
	self := testProgram(b.t)
	var err error
	if b.options.stateDir == "" {
		state := privateTestState(b.t)
		name := fmt.Sprintf("offers-%d-%d", os.Getpid(), gatedRuntimeSeq.Add(1))
		b.options, err = parseTestRuntime(b.t, []string{"--isolated", name, "--state-dir", state}, io.Discard)
		if err != nil {
			b.t.Fatal(err)
		}
		_, _, namespace, err := credentialsEndpoints(b.options)
		if err != nil {
			b.t.Fatal(err)
		}
		b.t.Cleanup(func() { removeStoreItems(b.t, namespace) })
		// A copy of this test binary is the person's Panel, which reads
		// the Download rows and makes the Download call.
		b.panel = filepath.Join(b.t.TempDir(), "oa-offer-panel.exe")
		copyProgram(b.t, self, b.panel)
		b.options.operatorProgram = b.panel
	}
	b.stop = startInferenceRuntime(b.t, b.options)
	b.t.Cleanup(func() {
		if !b.t.Failed() {
			return
		}
		//unchecked: the tree only explains the failure
		_ = filepath.WalkDir(b.options.stateDir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				b.t.Logf("state file %s %d", strings.TrimPrefix(path, b.options.stateDir), info.Size())
			}
			if strings.HasSuffix(path, ".jsonl.gz") {
				f, err := os.Open(path)
				if err != nil {
					return nil
				}
				defer f.Close()
				z, err := gzip.NewReader(f)
				if err != nil {
					return nil
				}
				raw, _ := io.ReadAll(z)
				for _, line := range strings.Split(string(raw), "\n") {
					lower := strings.ToLower(line)
					for _, word := range []string{"held", "engine packages", "packing", "offer", "recipe", "store list", "model host"} {
						if strings.Contains(lower, word) {
							b.t.Log("record " + line)
							break
						}
					}
				}
			}
			return nil
		})
	})
	dumpPackageLogs(b.t, b.options.endpoint, b.program, b.facet)
	setCompleteRule(b.t, b.options.endpoint, identity.NormalizeSubjectProgram(self), b.facet, true)
	if b.engine != "engine-template" {
		gwGrant(b.t, b.options, identity.NormalizeSubjectProgram(self), contentWriteAction, "output:image")
		gwGrant(b.t, b.options, identity.NormalizeSubjectProgram(self), contentReadAction, "output:image")
		return
	}
	if reply := b.ask("engine-template", "Say hi."); replyText(reply) != "Hello from the engine template." {
		b.t.Fatalf("the package's provider answered %s %q, text %q", reply.Outcome, reply.Reason, replyText(reply))
	}
}

// panelCall runs this test binary's copy, the isolated runtime's Panel, for
// one call of the Models page: "rows" answers the Download rows' models,
// "download <model>" makes the Download call.
func (b *offerBed) panelCall(args ...string) string {
	b.t.Helper()
	self := testProgram(b.t)
	// The words travel as a JSON list: a path in them may hold a space.
	call, err := json.Marshal(args)
	if err != nil {
		b.t.Fatal(err)
	}
	cmd := exec.CommandContext(b.t.Context(), b.panel, "-test.run=^TestOfferPanelCall$")
	cmd.Env = append(os.Environ(), "OA_TEST_OFFER_PANEL_ENDPOINT="+b.options.endpoint, "OA_TEST_OFFER_PANEL_RUNTIME="+self,
		"OA_TEST_OFFER_PANEL_CALL="+string(call))
	output, err := cmd.CombinedOutput()
	for _, line := range strings.Split(string(output), "\n") {
		if answer, ok := strings.CutPrefix(strings.TrimSpace(line), "offer panel: "); ok {
			return answer
		}
	}
	b.t.Fatalf("the Panel's call %v: %v\n%s", args, err, output)
	return ""
}

// downloadRow reports whether the Models page shows a Download row of model.
func (b *offerBed) downloadRow(model string) bool {
	b.t.Helper()
	answer := b.panelCall("rows")
	if answer != b.lastRows {
		b.t.Logf("the Download rows read %q", answer)
		b.lastRows = answer
	}
	return slices.Contains(strings.Fields(answer), model)
}

// download makes the Models page's call for model's offer: the exact read,
// then the reservation with a fresh key.
func (b *offerBed) download(model string) {
	b.t.Helper()
	eventuallyInTest(b.t, "the Download row of "+model, func() bool { return b.downloadRow(model) })
	if answer := b.panelCall("download", model); answer != "accepted" {
		b.t.Fatalf("the Download of %s: %s", model, answer)
	}
}

// TestOfferPanelCall is the Panel's side of panelCall, run in this test
// binary's copy.
func TestOfferPanelCall(t *testing.T) {
	endpoint := os.Getenv("OA_TEST_OFFER_PANEL_ENDPOINT")
	if endpoint == "" {
		t.Skip("runs as the Panel of an offer test")
	}
	who, _, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	expect := listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(os.Getenv("OA_TEST_OFFER_PANEL_RUNTIME")))}
	binding, err := client.NewVerified(endpoint, expect).ResolveService(t.Context(), "abstraction.facade/applications@3", client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	var call []string
	if err := json.Unmarshal([]byte(os.Getenv("OA_TEST_OFFER_PANEL_CALL")), &call); err != nil {
		t.Fatal(err)
	}
	if len(call) == 2 && call[0] == "unhost" {
		var output, diagnostics bytes.Buffer
		err := modelsHostCommand("models unhost", []string{"--endpoint", endpoint, "--timeout", testWaitFlag(t), call[1]}, &output, &diagnostics)
		fmt.Printf("offer panel: %v %s\n", err, strings.Join(strings.Fields(output.String()+diagnostics.String()), " "))
		return
	}
	if len(call) > 1 && call[0] == "provider" {
		var output, diagnostics bytes.Buffer
		err := providerCommand(append(call[1:], "--endpoint", endpoint, "--timeout", testWaitFlag(t)), &output, &diagnostics)
		fmt.Printf("offer panel: %v %s\n", err, strings.Join(strings.Fields(output.String()+diagnostics.String()), " "))
		return
	}
	if len(call) == 2 && call[0] == "allow" {
		fmt.Printf("offer panel: %s\n", offerPanelAllow(t, endpoint, expect, call[1]))
		return
	}
	if len(call) > 0 && (call[0] == "storage" || call[0] == "remove") {
		fmt.Printf("offer panel: %s\n", offerPanelStorage(t, endpoint, expect, call))
		return
	}
	door := applications.NewApplicationsOperatorClient(binding.Transport().WithContext(t.Context()))
	page, err := door.ListModelOffers("")
	if err != nil {
		t.Fatal(err)
	}
	if len(call) == 1 && call[0] == "rows" {
		var models []string
		for _, r := range page.Rows {
			models = append(models, r.Model)
		}
		fmt.Printf("offer panel: %s %s\n", page.Outcome, strings.Join(models, " "))
		return
	}
	if len(call) != 2 || call[0] != "download" {
		t.Fatalf("no Panel call %v", call)
	}
	at := slices.IndexFunc(page.Rows, func(r applications.ModelOfferRow) bool { return r.Model == call[1] })
	if at < 0 {
		fmt.Printf("offer panel: no row (%s %s)\n", page.Outcome, page.Reason)
		return
	}
	row := page.Rows[at]
	plan, err := door.ReadModelOffer(row.Provider, row.Model, row.Engine)
	if err != nil || plan.Outcome != applications.OutcomePage {
		fmt.Printf("offer panel: read %+v %v\n", plan, err)
		return
	}
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := door.ReserveOfferDownload(plan.Token, key)
	if err != nil || accepted.Outcome != job.AcceptanceOutcomeAccepted {
		fmt.Printf("offer panel: reserve %+v %v\n", accepted, err)
		return
	}
	fmt.Println("offer panel: accepted")
}

// listed is the router's offer of model for profile, as the Models page
// lists it.
func (b *offerBed) listed(profile, model string) (routerwire.Offer, bool) {
	b.t.Helper()
	routes, err := client.New(b.options.endpoint).ResolveRouter(b.t.Context(), client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		b.t.Fatal(err)
	}
	snapshot, err := routes.WithContext(b.t.Context()).Offer(routerclient.OfferRequest{Profile: profile, Placement: routerwire.PlacementAny})
	if err != nil {
		b.t.Fatal(err)
	}
	at := slices.IndexFunc(snapshot.Offers, func(o routerwire.Offer) bool { return slices.Contains(o.Names, model) })
	if at < 0 {
		return routerwire.Offer{}, false
	}
	return snapshot.Offers[at], true
}

// ask is one chat turn on model, past the provider's activation.
func (b *offerBed) ask(model, prompt string) inferenceclient.Reply {
	b.t.Helper()
	chat, err := client.New(b.options.endpoint).ResolveInferenceChat(b.t.Context(), client.Requirements{})
	if err != nil {
		b.t.Fatal(err)
	}
	type turn struct {
		reply inferenceclient.Reply
		err   error
	}
	got := startPastActivation(b.t, func() turn {
		reply, err := chat1Complete(b.t.Context(), chat, inferenceclient.Request{Model: model, Options: &inferenceclient.Options{MaxOutput: 16},
			Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: prompt}}}}})
		return turn{reply, err}
	}, func(r turn) bool {
		return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
	})
	if got.err != nil {
		b.t.Fatalf("complete %s: %v", model, got.err)
	}
	b.t.Logf("%s answered %s %q, text %q", model, got.reply.Outcome, got.reply.Reason, replyText(got.reply))
	return got.reply
}

// A person downloads a model the engine template's package offers through
// the call the Models page makes. Once the job ends, the model is in the
// model list under the offer's title and a chat turn is answered from the
// downloaded file, through its name in the held folder inside Download's
// root.
func TestADownloadedTemplateOfferAnswers(t *testing.T) {
	b := newOfferBed(t)
	server := b.serve()
	const model, title, text = "model-c", "Model C", "Gamma answers here."
	b.offer(server, model, title, []string{"chat"}, offerFile{"weights", "c.safetensors", templateModelBytes(t, text)})
	b.start()
	if _, ok := b.listed("chat", model); ok {
		t.Fatal("the model is listed before its download")
	}
	b.download(model)
	var offer routerwire.Offer
	eventuallyInTest(t, "the downloaded model in the model list", func() bool {
		var ok bool
		offer, ok = b.listed("chat", model)
		return ok
	})
	t.Logf("the model list's row: %+v", offer)
	if offer.Title != title {
		t.Errorf("the model list shows %s as %q, want the offer's title %q", model, offer.Title, title)
	}
	if reply := b.ask(model, "Say hi."); reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != text {
		t.Fatalf("%s answered %s %q, text %q, want %q", model, reply.Outcome, reply.Reason, replyText(reply), text)
	}
	held := filepath.Join(b.options.stateDir, "jobs", heldPlacesDir)
	var names []string
	//unchecked: an unreadable folder fails the comparison below
	_ = filepath.WalkDir(held, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, d.Name())
		}
		return nil
	})
	if !slices.Equal(names, []string{"c.safetensors"}) {
		t.Errorf("the held folder in Download's root holds %v, want the one downloaded file", names)
	}
}

// offerPanelStorage is the Storage page's side of panelCall: "storage"
// answers the model store's removable digests and the bytes the content
// counts; "remove <digest>" removes that model file as the page's Remove
// does and answers the outcome and the holders.
func offerPanelStorage(t *testing.T, endpoint string, expect listen.ServerExpectation, call []string) string {
	machine := client.NewVerified(endpoint, expect)
	local := client.Requirements{Scope: client.ScopeLocal}
	inventory, err := machine.ResolveService(t.Context(), client.StorageRemovalInventoryContract,
		client.Requirements{Scope: client.ScopeLocal, Guarantees: []string{storageservice.RemovalInventoryGuarantee}})
	if err != nil {
		t.Fatal(err)
	}
	catalogue := content.NewInventorySourceClient(inventory.Transport().WithContext(t.Context()))
	targets := map[string]string{}
	var digests []string
	for cursor := ""; ; {
		page, err := catalogue.Snapshot(cursor, 6)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Objects {
			if item.Store != "oa-models" {
				continue
			}
			digests = append(digests, item.Object.Digest)
			if eligible, err := catalogue.Verify(item.Object.Locator); err == nil && len(eligible.Objects) == 1 {
				targets[item.Object.Digest] = eligible.Objects[0].Object.Locator
			}
		}
		if page.Complete || page.Continuation == "" {
			break
		}
		cursor = page.Continuation
	}
	remover, err := machine.ResolveService(t.Context(), client.StorageRemoverContract, local)
	if err != nil {
		t.Fatal(err)
	}
	door := content.NewContentRemoverClient(remover.Transport().WithContext(t.Context()))
	if call[0] == "storage" {
		usage, err := door.Usage()
		if err != nil {
			t.Fatal(err)
		}
		var bytes int64
		for _, app := range usage.Usage.Applications {
			bytes += app.Bytes
		}
		return fmt.Sprintf("%d %s", bytes, strings.Join(digests, " "))
	}
	if len(call) != 2 || targets[call[1]] == "" {
		return "no target among " + strings.Join(digests, " ")
	}
	out, err := door.Remove(targets[call[1]])
	if err != nil {
		t.Fatal(err)
	}
	var holders []string
	for _, h := range out.Holders {
		holders = append(holders, h.Program)
	}
	return strings.TrimSpace(out.Outcome.String() + " " + strings.Join(holders, " "))
}

// askLong is a chat turn on model that takes up to max words of the answer.
func (b *offerBed) askLong(model string, max int64) inferenceclient.Reply {
	b.t.Helper()
	chat, err := client.New(b.options.endpoint).ResolveInferenceChat(b.t.Context(), client.Requirements{})
	if err != nil {
		b.t.Error(err)
		return inferenceclient.Reply{}
	}
	reply, err := chat1Complete(b.t.Context(), chat, inferenceclient.Request{Model: model, Options: &inferenceclient.Options{MaxOutput: max},
		Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Say all of it."}}}}})
	if err != nil {
		b.t.Error(err)
	}
	return reply
}

// heldNames are the held folder's files inside Download's root, by their
// path below it, with what os.Stat says of each.
func (b *offerBed) heldNames() map[string]os.FileInfo {
	b.t.Helper()
	held := filepath.Join(b.options.stateDir, "jobs", heldPlacesDir)
	out := map[string]os.FileInfo{}
	//unchecked: a folder that cannot be read leaves the map short, which the callers compare
	_ = filepath.WalkDir(held, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := os.Stat(path); err == nil {
				rel, _ := filepath.Rel(held, path)
				out[filepath.ToSlash(rel)] = info
			}
		}
		return nil
	})
	return out
}

// catalogueRecords are the model store's catalogue records, by name, with
// their bytes: a file hashed again is recorded again.
func (b *offerBed) catalogueRecords() map[string]string {
	b.t.Helper()
	dir := filepath.Join(b.options.stateDir, "models", "catalogue")
	entries, err := os.ReadDir(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				b.t.Fatal(err)
			}
			out[e.Name()] = string(raw)
		}
	}
	return out
}

// listedSoon waits until the model list shows model.
func (b *offerBed) listedSoon(model string) {
	b.t.Helper()
	eventuallyInTest(b.t, model+" in the model list", func() bool {
		_, ok := b.listed("chat", model)
		return ok
	})
}

// A second download of the package finishes while the first model answers a
// long chat: that answer runs to its end. The Download row of a model goes
// once it is hosted. After a restart of the runtime both models answer, and
// no file is hashed or linked again. The person's Remove on the Models page
// takes the model from the list and keeps its file, so no Download row
// returns. The Storage page's removal of that file frees its bytes, and
// the Download row returns.
func TestATemplateDownloadKeepsAnswersAndRestarts(t *testing.T) {
	b := newOfferBed(t)
	server := b.serve()
	long := strings.TrimSpace(strings.Repeat("alpha ", 200))
	b.offer(server, "model-a", "Model A", []string{"chat"}, offerFile{"weights", "a.safetensors", templateModelBytes(t, long)})
	b.offer(server, "model-b", "Model B", []string{"chat"}, offerFile{"weights", "b.safetensors", templateModelBytes(t, "Beta answers here.")})
	b.start()
	b.declarePictureSource()

	b.download("model-a")
	b.listedSoon("model-a")
	if b.downloadRow("model-a") {
		t.Error("the Download row of model-a stays once it is hosted")
	}
	answer := make(chan inferenceclient.Reply, 1)
	go func() { answer <- b.askLong("model-a", 400) }()
	// The answer has begun before the second download.
	if reply := b.ask("model-b", "Say hi."); reply.Outcome == inferenceclient.ReplyOutcomeCompleted {
		t.Fatalf("model-b answers before its download: %q", replyText(reply))
	}
	b.download("model-b")
	b.listedSoon("model-b")
	if reply := b.ask("model-b", "Say hi."); reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != "Beta answers here." {
		t.Fatalf("model-b answered %s %q, text %q", reply.Outcome, reply.Reason, replyText(reply))
	}
	select {
	case reply := <-answer:
		if reply.Outcome != inferenceclient.ReplyOutcomeCompleted || strings.Join(strings.Fields(replyText(reply)), " ") != long {
			t.Fatalf("the long answer of model-a ended %s %q after %d words", reply.Outcome, reply.Reason, len(strings.Fields(replyText(reply))))
		}
	case <-t.Context().Done():
		t.Fatal("the long answer of model-a did not end")
	}

	names, records := b.heldNames(), b.catalogueRecords()
	if len(names) != 2 || len(records) != 2 {
		t.Fatalf("before the restart: held names %v, catalogue records %d", names, len(records))
	}
	b.stop()
	b.start()
	for model, want := range map[string]string{"model-a": "alpha alpha", "model-b": "Beta answers here."} {
		b.listedSoon(model)
		if reply := b.ask(model, "Say hi."); reply.Outcome != inferenceclient.ReplyOutcomeCompleted || !strings.HasPrefix(replyText(reply), want) {
			t.Errorf("after the restart %s answered %s %q, text %q", model, reply.Outcome, reply.Reason, replyText(reply))
		}
	}
	after := b.heldNames()
	for name, info := range names {
		if now, ok := after[name]; !ok || !os.SameFile(info, now) || !now.ModTime().Equal(info.ModTime()) {
			t.Errorf("the held name %s changed across the restart", name)
		}
	}
	if len(after) != len(names) {
		t.Errorf("held names after the restart: %d, before %d", len(after), len(names))
	}
	if now := b.catalogueRecords(); !maps.Equal(now, records) {
		t.Errorf("the catalogue was written again across the restart: %d records", len(now))
	}

	var object, digest string
	for name := range names {
		if strings.HasSuffix(name, "/a.safetensors") {
			object, digest = name, "sha256:"+strings.Split(name, "/")[0]
		}
	}
	// The Models page's Remove is the Panel's models unhost.
	if answer := b.panelCall("unhost", heldPlaceStore+"/"+object); !strings.HasPrefix(answer, "<nil>") {
		t.Fatalf("the Models page's Remove: %s", answer)
	}
	eventuallyInTest(t, "model-a leaving the model list", func() bool {
		_, ok := b.listed("chat", "model-a")
		return !ok
	})
	if b.downloadRow("model-a") {
		t.Error("the Download row of model-a is back while its file is held")
	}
	// The Remove takes the held name away and keeps the file for the
	// Storage page.
	eventuallyInTest(t, "model-a's held name leaving", func() bool {
		_, ok := b.heldNames()[object]
		return !ok
	})
	if listed := strings.Fields(b.panelCall("storage")); !slices.Contains(listed, digest) {
		t.Fatalf("the Storage page does not list model-a's file %s: %v", digest, listed)
	}

	// The Storage page's removal frees the file, and the Download row of
	// model-a comes back.
	b.permitPanel(inventoryReadAction, storageservice.InventoryResource)
	b.permitPanel(contentRemoveAction, storageservice.RemovalAccount)
	if answer := b.panelCall("remove", digest); answer != "removed" {
		t.Fatalf("the Storage page's removal of %s: %s", digest, answer)
	}
	//unchecked: a folder that cannot be read leaves no name to find
	_ = filepath.WalkDir(b.options.stateDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := os.Stat(path); err == nil && os.SameFile(info, names[object]) {
				t.Errorf("model-a's file stays at %s after the Storage page's removal", path)
			}
		}
		return nil
	})
	if listed := strings.Fields(b.panelCall("storage")); slices.Contains(listed, digest) {
		t.Errorf("the Storage page lists model-a's file after its removal: %v", listed)
	}
	eventuallyInTest(t, "the Download row of model-a back after the Storage page's removal", func() bool { return b.downloadRow("model-a") })
	if reply := b.ask("model-b", "Say hi."); reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != "Beta answers here." {
		t.Errorf("model-b after model-a's removal answered %s %q, text %q", reply.Outcome, reply.Reason, replyText(reply))
	}
}

// declarePictureSource declares Setup's picture-store source as Setup
// does: the installation's own inventoryd, registered by the person's
// Panel, reading an empty picture folder as the store oa-picture. With a
// source read, the runtime's held-offer pass is the full pass.
func (b *offerBed) declarePictureSource(held ...offerFile) {
	b.t.Helper()
	pictures := filepath.Join(b.t.TempDir(), "pt")
	if err := os.MkdirAll(pictures, 0o700); err != nil {
		b.t.Fatal(err)
	}
	// Setup's catalogue pins each file it placed by size and SHA-256, and
	// names the set the files make.
	root := map[string]any{"store": setupPictureStore, "path": pictures, "holder": "", "expected_file_key": ""}
	var pins []map[string]any
	var paths []string
	for _, f := range held {
		if err := os.WriteFile(filepath.Join(pictures, f.name), f.body, 0o600); err != nil {
			b.t.Fatal(err)
		}
		pins = append(pins, map[string]any{"path": f.name, "size": len(f.body), "sha256": fmt.Sprintf("%x", sha256.Sum256(f.body)), "role": f.role})
		paths = append(paths, f.name)
	}
	if len(held) > 0 {
		root["files"], root["models"] = pins, []map[string]any{{"name": "setup-picture-set", "files": paths}}
	}
	raw, err := json.Marshal(map[string]any{"extra_roots": []map[string]any{root}})
	if err != nil {
		b.t.Fatal(err)
	}
	config := filepath.Join(b.t.TempDir(), "inventoryd.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		b.t.Fatal(err)
	}
	program := filepath.Join(b.tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	if err := os.Rename(buildLocalStoresInventoryd(b.t), program); err != nil {
		b.t.Fatal(err)
	}
	if answer := b.panelCall("provider", "add", setupPictureProviderName, "--program", program, "--provider-endpoint", "oa_setup_picture",
		"--contract", storageInventorySource, "--store", setupPictureStore,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken,
		"--arg", "--config", "--arg", config, "--arg", "--config-roots-only"); !strings.HasPrefix(answer, "<nil>") {
		b.t.Fatalf("declare the picture source: %s", answer)
	}
	endpoint := []string{"--endpoint", b.options.endpoint, "--timeout", testWaitFlag(b.t)}
	eventuallyInTest(b.t, "the picture source ready with its store", func() bool {
		state := providerStates(b.t, endpoint)[setupPictureProviderName]
		return state.Readiness == wire.DeclarationReadinessReady && slices.Equal(state.Accepted, []string{"store:" + setupPictureStore})
	})
}

// permitPanel writes the person's rule that lets the Panel copy take action
// on resource.
func (b *offerBed) permitPanel(action, resource string) {
	b.t.Helper()
	account, err := user.Current()
	if err != nil {
		b.t.Fatal(err)
	}
	operator, err := client.New(b.options.endpoint).ResolveRightsOperator(b.t.Context(), client.Requirements{})
	if err != nil {
		b.t.Fatal(err)
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: b.panel}, Action: action, Resource: resource, Permit: true}
	for {
		page, err := operator.ListPolicyContext(b.t.Context(), "", 1)
		if err != nil || page.Outcome.String() != "page" {
			b.t.Fatalf("list policy: %+v %v", page, err)
		}
		edit, err := operator.SetRuleContext(b.t.Context(), page.Revision, rule)
		if err == nil && edit.Outcome.String() == "conflict" {
			continue
		}
		if err != nil || edit.Outcome.String() != "applied" {
			b.t.Fatalf("set rule: %+v %v", edit, err)
		}
		return
	}
}

// picture asks model for one picture and answers how the reply ended.
func (b *offerBed) picture(model string) string {
	b.t.Helper()
	image, err := client.New(b.options.endpoint).ResolveInferenceImage(b.t.Context(), client.Requirements{})
	if err != nil {
		b.t.Fatal(err)
	}
	type generated struct {
		results []iwire.ImageResult
		reply   iwire.ImageReply
		err     error
	}
	got := startPastActivation(b.t, func() generated {
		// The test listens as long as its wait: a host that hosting the set
		// just restarted publishes its binding while the call waits.
		ctx, cancel := testWaitContext(b.t, b.t.Context())
		defer cancel()
		results, reply, err := image1Generate(ctx, image, iwire.ImageRequest{Model: model, Mode: iwire.ImageModeGenerate, Prompt: "one red pixel",
			Size: "auto", Count: 1, Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
		return generated{results, reply, err}
	}, func(g generated) bool { return g.err == nil && g.reply.Reason == "activating:"+b.facet })
	if got.err != nil {
		return got.err.Error()
	}
	return fmt.Sprintf("%s %s %d", got.reply.Outcome, got.reply.Reason, len(got.results))
}

// The picture set an installed stable-diffusion.cpp package offers is three
// files: a diffusion model, a text encoder and a VAE. The Models page's
// Download fetches all three; the set is hosted as one model and makes a
// picture. After a restart of the runtime it makes a picture again, and no
// file is hashed or linked again.
func TestADownloadedPictureSetAnswersAndRestarts(t *testing.T) {
	b := newSdOfferBed(t)
	server := b.serve()
	var files []offerFile
	for _, role := range []string{"diffusion_model", "text_encoder", "vae"} {
		files = append(files, offerFile{role, "set-" + role + ".safetensors", templateModelBytes(t, "the "+role+" of the set")})
	}
	b.offer(server, "picture-set", "Picture Set", []string{"image"}, files...)
	b.start()
	b.declarePictureSource()

	b.download("picture-set")
	eventuallyInTest(t, "picture-set in the picture list", func() bool {
		_, ok := b.listed("image", "picture-set")
		return ok
	})
	if b.downloadRow("picture-set") {
		t.Error("the Download row of picture-set stays once it is hosted")
	}
	// The set's hosting edits the picture facet's declaration; the permit
	// the app holds still answers.
	if answer := b.picture("picture-set"); answer != "completed  1" {
		t.Fatalf("picture-set made %s", answer)
	}
	names, records := b.heldNames(), b.catalogueRecords()
	if len(names) != 3 || len(records) != 3 {
		t.Fatalf("held names %v, catalogue records %d; want the set's three files", slices.Collect(maps.Keys(names)), len(records))
	}

	b.stop()
	b.start()
	eventuallyInTest(t, "picture-set in the picture list after the restart", func() bool {
		_, ok := b.listed("image", "picture-set")
		return ok
	})
	if answer := b.picture("picture-set"); answer != "completed  1" {
		t.Errorf("after the restart picture-set made %s", answer)
	}
	after := b.heldNames()
	for name, info := range names {
		if now, ok := after[name]; !ok || !os.SameFile(info, now) || !now.ModTime().Equal(info.ModTime()) {
			t.Errorf("the held name %s changed across the restart", name)
		}
	}
	if len(after) != len(names) {
		t.Errorf("held names after the restart: %d, before %d", len(after), len(names))
	}
	if now := b.catalogueRecords(); !maps.Equal(now, records) {
		t.Errorf("the catalogue was written again across the restart: %d records", len(now))
	}
}

// A picture set whose three files the picture store already holds when the
// package offers it is hosted from those files with no Download, and makes
// a picture.
func TestAHeldPictureSetAnswers(t *testing.T) {
	b := newSdOfferBed(t)
	server := b.serve()
	var files []offerFile
	for _, role := range []string{"diffusion_model", "text_encoder", "vae"} {
		files = append(files, offerFile{role, "held-" + role + ".safetensors", templateModelBytes(t, "the held "+role)})
	}
	b.offer(server, "held-set", "Held Set", []string{"image"}, files...)
	b.start()
	b.declarePictureSource(files...)
	eventuallyInTest(t, "held-set in the picture list", func() bool {
		_, ok := b.listed("image", "held-set")
		return ok
	})
	if b.downloadRow("held-set") {
		t.Error("the held set keeps a Download row")
	}
	if answer := b.picture("held-set"); answer != "completed  1" {
		t.Fatalf("held-set made %s", answer)
	}
}

// withoutPictureSet leaves the package's picture facet with no set: its line
// names no --model and no --part, and the facet hosts nothing.
func (b *offerBed) withoutPictureSet() {
	b.t.Helper()
	path := filepath.Join(b.root, packageDeclarationFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		b.t.Fatal(err)
	}
	pictures := &spec.Providers[0]
	var kept []string
	for i := 0; i < len(pictures.Arguments); i++ {
		if word := pictures.Arguments[i]; word == "--model" || word == "--part" {
			i++
			continue
		}
		kept = append(kept, pictures.Arguments[i])
	}
	pictures.Arguments = kept
	pictures.Models = nil
	if err := os.WriteFile(path, registration.EncodeRegistrationSpec(spec), 0o600); err != nil {
		b.t.Fatal(err)
	}
	writeSums(b.t, b.root)
}

// A picture facet that starts with no set hosts a downloaded set and makes
// a picture with it.
func TestAPictureFacetWithNoSetAnswersADownloadedSet(t *testing.T) {
	b := newSdOfferBed(t)
	b.withoutPictureSet()
	server := b.serve()
	var files []offerFile
	for _, role := range []string{"diffusion_model", "text_encoder", "vae"} {
		files = append(files, offerFile{role, "first-" + role + ".safetensors", templateModelBytes(t, "the first "+role)})
	}
	b.offer(server, "first-set", "First Set", []string{"image"}, files...)
	b.start()
	b.declarePictureSource()
	b.download("first-set")
	eventuallyInTest(t, "first-set in the picture list", func() bool {
		_, ok := b.listed("image", "first-set")
		return ok
	})
	if b.downloadRow("first-set") {
		t.Error("the Download row of first-set stays once it is hosted")
	}
	// The facet served nothing before, so the app has used it never: the
	// person answers its first use.
	self := testProgram(t)
	setCompleteRule(t, b.options.endpoint, identity.NormalizeSubjectProgram(self), b.facet, true)
	if answer := b.picture("first-set"); answer != "completed  1" {
		t.Fatalf("first-set made %s", answer)
	}
}
