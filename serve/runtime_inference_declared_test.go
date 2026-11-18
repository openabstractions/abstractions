package main

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/modelobserver"
	router "github.com/openabstractions/abstraction-router/go"
)

// No serve test reads a real product record: every runtime a test composes
// probes an empty fixture machine unless the test sets its own, or composes
// through isolatedRuntime's ProductHosts option (supervised_test.go), which
// rebinds declarationEnv to defaultDeclarationEnv for one runtime.
func init() {
	declarationEnv = fixtureDeclarations(nil, nil)
	// Tests read the catalogue the installer ships.
	// A build with -trimpath records a module path here; go test runs in the
	// package folder, which then stands in for it.
	// A copy of this binary a test starts in another folder reads the path
	// the starting test process found, from its environment.
	installed := os.Getenv(hostKindsTestVariable)
	fromWorkingFolder := false
	if installed == "" {
		_, self, _, _ := goruntime.Caller(0)
		here := filepath.Dir(self)
		if !filepath.IsAbs(here) {
			here, _ = os.Getwd()
			fromWorkingFolder = true
		}
		installed = filepath.Join(here, "..", "installer", "engines", router.HostKindsFile)
		os.Setenv(hostKindsTestVariable, installed)
	}
	hostKindsPath = func() string { return installed }
	// A copy of this binary a test starts in a sandbox may not read the
	// catalogue, and a copy the shell starts in its own folder with the
	// shell's environment finds none there; each runs with no core kinds.
	if file, err := os.Open(installed); errors.Is(err, fs.ErrPermission) || fromWorkingFolder && errors.Is(err, fs.ErrNotExist) {
		return
	} else if err == nil {
		file.Close()
	}
	if err := router.LoadHostKinds(hostKindsPath()); err != nil {
		panic(err)
	}
}

// hostKindsTestVariable carries the catalogue's path to the copies of this
// test binary a test starts.
const hostKindsTestVariable = "OA_TEST_HOST_KINDS"

func fixtureDeclarations(files, env map[string]string) func(func(error)) router.ProbeEnv {
	return func(report func(error)) router.ProbeEnv {
		return router.ProbeEnv{GOOS: "linux", Home: "/fixture-home",
			Getenv: func(name string) string { return env[name] },
			ReadFile: func(path string) ([]byte, error) {
				if body, ok := files[path]; ok {
					return []byte(body), nil
				}
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			},
			Log: func(product, reason string) {
				if report != nil {
					report(errors.New(product + ": " + reason))
				}
			}}
	}
}

// A runtime without local entries lists the hosts the products declare and
// the ones the installation declares, each with its declared_by; withdrawing
// an installed host disables it by name and keeps the rest.
func TestRuntimeDefaultListsProductDeclaredHosts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":[],"models":[]}`))
	}))
	defer server.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(map[string]string{"/fixture-home/.lmstudio/.internal/http-server-config.json": `{"port":` + port + `}`},
		map[string]string{"OLLAMA_HOST": server.URL})
	t.Cleanup(func() { declarationEnv = saved })
	placeInstallationDeclarations(t, "lemonade", "lmstudio", "ollama")
	// Exercise default discovery at its actual constructor with fixture state,
	// without opening an account runtime or relying on a private-runtime waiver.
	p, err := openFixtureRuntimeProviders(t, runtimeFlags{}, t.TempDir(), inferenceHosts{}, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	byName := map[string]iwire.HostEntry{}
	for _, f := range p.hostFiles() {
		byName[f.Declaration.Name] = f.hostEntry()
	}
	ollamaBy, ollamaBase, studioBy, studioBase := "ollama", server.URL, "lmstudio", server.URL
	if !identity.LoopbackCeiling().Bindable && runtime.GOOS != "darwin" {
		ollamaBy, ollamaBase, studioBy, studioBase = "installation", "http://127.0.0.1:11434", "installation", "http://127.0.0.1:1234"
	}
	if h := byName["ollama"]; h.DeclaredBy != ollamaBy || h.Base != ollamaBase {
		t.Fatalf("ollama %+v", h)
	}
	if h := byName["lmstudio"]; h.DeclaredBy != studioBy || h.Base != studioBase {
		t.Fatalf("lmstudio %+v", h)
	}
	// Lemonade records no address: the installation declares it.
	if h := byName["lemonade"]; h.DeclaredBy != "installation" || h.Base != "http://127.0.0.1:13305" {
		t.Fatalf("lemonade %+v", h)
	}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	if result := p.remove(revision, "lemonade"); result.Outcome != fwire.DeclarationEditOutcomeApplied {
		t.Fatal(result)
	}
	var names []string
	files := p.hostFiles()
	for _, f := range files {
		if !f.Disabled {
			names = append(names, f.Declaration.Name+"/"+f.DeclaredBy)
		}
	}
	slices.Sort(names)
	if strings.Join(names, " ") != "lmstudio/"+studioBy+" ollama/"+ollamaBy {
		t.Fatalf("after removing lemonade: %v", names)
	}
	// The withdrawal is recorded, not performed: the installation's file
	// stays, and the registry lists it disabled.
	for _, s := range p.hostStates(files) {
		if s.Declaration.Name == "lemonade" && (s.Readiness != fwire.DeclarationReadinessDisabled || s.DeclaredBy != "installation") {
			t.Fatalf("lemonade after withdrawal %+v", s)
		}
	}
}

// A product declaration at one of the runtime's own windows, such as the
// standard Ollama port while OA holds it, is never surveyed: asking the
// runtime itself would wait on its own survey. Once the runtime releases the
// address, a server there is surveyed as the product again.
func TestProductSurveyLeavesOutTheRuntimesOwnWindows(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable && runtime.GOOS != "darwin" {
		t.Skip("current listener-program identity is unsupported on this platform")
	}
	var listings atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		listings.Add(1)
		w.Write([]byte(`{"data":[],"models":[]}`))
	}))
	defer server.Close()
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": server.URL})
	t.Cleanup(func() { declarationEnv = saved })
	p, err := openFixtureRuntimeProviders(t, runtimeFlags{}, t.TempDir(), inferenceHosts{}, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	own := true
	p.setOwnWindows(func(base string) bool { return own && base == server.URL })
	p.forgetProducts()
	before := listings.Load()
	if got := p.productDeclarationsContext(ctx); len(got) != 0 || listings.Load() != before {
		t.Fatalf("the runtime's own window was surveyed: %+v, %d listings", got, listings.Load()-before)
	}
	own = false
	p.forgetProducts()
	got := p.productDeclarationsContext(ctx)
	if len(got) != 1 || got[0].Declaration.Name != "ollama" || got[0].ProductPresence == "" || listings.Load() == before {
		t.Fatalf("a product at a released address: %+v, %d listings", got, listings.Load()-before)
	}
}

func TestProductPromotionRequiresLiveServerAndPreservesSavedDeclarations(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable && runtime.GOOS != "darwin" {
		t.Skip("current listener-program identity is unsupported on this platform")
	}
	var listings atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		listings.Add(1)
		w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(map[string]string{"/fixture-home/.lmstudio/.internal/http-server-config.json": `{"port":` + port + `}`}, nil)
	t.Cleanup(func() { declarationEnv = saved })
	_, installed := newInstallationDir(t)
	program := testProgram(t)
	writeBundledDeclaration(t, installed, "managed", program, "managed", nil)
	p, err := openFixtureRuntimeProviders(t, runtimeFlags{}, t.TempDir(), inferenceHosts{}, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	files, revision, err := p.read()
	if err != nil || !slices.ContainsFunc(files, func(f providerFile) bool {
		return f.Declaration.Name == "lmstudio" && f.Source == declarationSourceProduct
	}) {
		t.Fatal("live empty listing was not promoted", files, err)
	}
	if !slices.ContainsFunc(files, func(f providerFile) bool {
		return f.Declaration.Name == "managed" && f.Declaration.Activation == "on_demand" && f.Source == declarationSourceInstallation
	}) {
		t.Fatal("on-demand installation lost", files)
	}
	// An explicit offline connection remains a person's saved registration.
	if result := p.add(revision, newHostFile(iwire.HostEntry{Name: "ollama", Kind: "ollama", Base: server.URL}, "operator")); result.Outcome != fwire.DeclarationEditOutcomeApplied {
		t.Fatal(result)
	}
	if err := p.disable("lmstudio"); err != nil {
		t.Fatal(err)
	}
	if files := p.hostFiles(); !slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == "lmstudio" && f.Disabled }) {
		t.Fatal("live discovery bypassed disabled name", files)
	}
	if err := p.enable("lmstudio"); err != nil {
		t.Fatal(err)
	}
	surveyAt := time.Now().Add(-10 * time.Second)
	p.routerHostSnapshot = func() ([]router.HostState, time.Time) {
		return []router.HostState{{Host: "lmstudio", Base: server.URL, DeclaredBy: "lmstudio", Up: false}}, surveyAt
	}
	before := listings.Load()
	for range 2 {
		p.forgetProducts()
		if got := p.productDeclarations(); len(got) != 0 || !p.productAt.Equal(surveyAt) || listings.Load() != before {
			t.Fatal("same-owner negative replay changed evidence or extended its lifetime", got, p.productAt, surveyAt, listings.Load()-before)
		}
	}
	// An unowned reading or an operator shadow is independent evidence. It
	// cannot suppress a fresh, process-bound listing of this product.
	for _, owner := range []string{"", "operator"} {
		p.routerHostSnapshot = func() ([]router.HostState, time.Time) {
			return []router.HostState{{Host: "lmstudio", Base: server.URL, DeclaredBy: owner, Up: false}}, surveyAt
		}
		p.forgetProducts()
		before := listings.Load()
		got := p.productDeclarations()
		if len(got) != 1 || got[0].DeclaredBy != "lmstudio" || !p.productAt.After(surveyAt) || listings.Load() <= before {
			t.Fatalf("owner %q suppressed fresh product evidence: %+v %v", owner, got, p.productAt)
		}
		if runtime.GOOS != "darwin" && (got[0].ProductPresence != "verified" || got[0].ProductProgram == "") {
			t.Fatalf("owner %q bypassed native product proof: %+v", owner, got)
		}
	}
	p.routerHostSnapshot = nil
	server.Close() // Product record remains after shutdown or uninstall.
	p.forgetProducts()
	files, _, err = p.read()
	if err != nil || slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == "lmstudio" }) {
		t.Fatal("stale product file registered an absent server", files, err)
	}
	for _, name := range []string{"ollama", "managed"} {
		if !slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == name }) {
			t.Fatal("offline saved or on-demand provider lost", name, files)
		}
	}
	// A fresh runtime sees the surviving file and still registers no product.
	fresh, err := openFixtureRuntimeProviders(t, runtimeFlags{}, t.TempDir(), inferenceHosts{}, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if files := fresh.hostFiles(); slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == "lmstudio" }) {
		t.Fatal("stale file was promoted at construction", files)
	}
}

func TestProductPromotionTimeoutIsolationAndSurveyReuse(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable && runtime.GOOS != "darwin" {
		t.Skip("current listener-program identity is unsupported on this platform")
	}
	listed := make(chan struct{})
	var listedOnce sync.Once
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":[]}`))
		listedOnce.Do(func() { close(listed) })
	}))
	defer live.Close()
	// The slow product answers only after the live one has listed, and then
	// with a failure: its survey outlasts the live product's in every run.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-listed:
			http.Error(w, "late", http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	candidates := []*router.Host{router.LMStudio(live.URL), router.Ollama(slow.URL)}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	if got, _ := liveProductHosts(ctx, candidates, nil); len(got) != 1 || got[0].Host.Name != "lmstudio" {
		t.Fatal("slow product discarded fast listing", got)
	}
	// A product that never answers ends with the survey's context.
	entered := make(chan struct{}, 1)
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer hung.Close()
	survey, end := context.WithCancel(ctx)
	defer end()
	surveyed := make(chan []modelobserver.Reading, 1)
	go func() {
		got, _ := liveProductHosts(survey, []*router.Host{router.Ollama(hung.URL)}, nil)
		surveyed <- got
	}()
	select {
	case <-entered:
		end()
	case got := <-surveyed:
		t.Fatal("the hung product's survey ended before its request", got)
	case <-ctx.Done():
		t.Fatal("the hung product was never asked")
	}
	select {
	case got := <-surveyed:
		if len(got) != 0 {
			t.Fatal("a product that never answered was promoted", got)
		}
	case <-ctx.Done():
		t.Fatal("the survey outlasted its context")
	}
	// An ordinary Up reading lacks process provenance and is freshly listed.
	surveyAt := time.Now().Add(-10 * time.Second)
	snapshot := func() ([]router.HostState, time.Time) {
		return []router.HostState{{Host: "lmstudio", Base: live.URL, Up: true}}, surveyAt
	}
	if got, observed := liveProductHosts(context.Background(), candidates[:1], snapshot); len(got) != 1 || !observed.After(surveyAt) {
		t.Fatal("ordinary router Up was not freshly observed", got, observed)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if got, _ := liveProductHosts(canceled, candidates[:1], snapshot); len(got) != 0 {
		t.Fatal("canceled discovery promoted a product", got)
	}
	live.Close()
	if got, _ := liveProductHosts(context.Background(), candidates[:1], snapshot); len(got) != 0 {
		t.Fatal("cached server reading bypassed current program presence", got)
	}
	stale := func() ([]router.HostState, time.Time) {
		states, _ := snapshot()
		return states, time.Now().Add(-productDeclarationAge - time.Second)
	}
	if got, _ := liveProductHosts(context.Background(), candidates[:1], stale); len(got) != 0 {
		t.Fatal("stale live reading promoted an absent product", got)
	}
	foreign := func() ([]router.HostState, time.Time) {
		states, at := snapshot()
		states[0].Hosted = true
		return states, at
	}
	if got, _ := liveProductHosts(context.Background(), candidates[:1], foreign); len(got) != 0 {
		t.Fatal("another transport's reading promoted an absent product", got)
	}
}

func TestProductRefreshLeavesRegistryLockAvailable(t *testing.T) {
	for _, operation := range []string{"list", "add", "replace", "remove"} {
		t.Run(operation, func(t *testing.T) { testProductRefreshRegistryLock(t, operation) })
	}
}

func testProductRefreshRegistryLock(t *testing.T, operation string) {
	entered, release := make(chan struct{}), make(chan struct{})
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), products: func(context.Context) []providerFile {
		close(entered)
		<-release
		return nil
	}}
	done := make(chan struct{})
	go func() {
		switch operation {
		case "list":
			p.listPinned()
		case "add":
			p.add("stale", providerFile{})
		case "replace":
			p.replace("stale", providerFile{})
		case "remove":
			p.remove("stale", "unknown")
		}
		close(done)
	}()
	<-entered
	if !p.mu.TryLock() {
		close(release)
		<-done
		t.Fatal("product discovery held registry mutation lock")
	}
	// A read under the mutation lock uses a snapshot without joining discovery.
	_, _, err := p.readCached()
	p.mu.Unlock()
	close(release)
	<-done
	if err != nil {
		t.Fatal(err)
	}
}

func TestProductInvalidationDiscardsRefreshInFlight(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	p := &runtimeProviders{products: func(context.Context) []providerFile {
		close(entered)
		<-release
		return []providerFile{{DeclaredBy: "obsolete"}}
	}}
	done := make(chan struct{})
	go func() { p.productDeclarations(); close(done) }()
	<-entered
	p.forgetProducts()
	close(release)
	<-done
	if len(p.cachedProducts()) != 0 || p.productHas {
		t.Fatal("invalidated discovery republished obsolete product")
	}
}

func TestProductPresenceRegistryReadback(t *testing.T) {
	for _, presence := range []string{"verified", "unverified"} {
		t.Run(presence, func(t *testing.T) {
			file := newHostFile(iwire.HostEntry{Name: "lmstudio", Kind: "lmstudio", Base: "http://127.0.0.1:12345"}, "lmstudio")
			file.Source, file.ProductPresence = declarationSourceProduct, presence
			p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), products: func(context.Context) []providerFile { return []providerFile{file} }, routerHostStates: func() []router.HostState {
				return []router.HostState{{Host: "lmstudio", Base: file.Declaration.Host.Base, Up: true}}
			}}
			entries, _, err := p.listPinned()
			if err != nil || len(entries) != 1 {
				t.Fatal(entries, err)
			}
			state := entries[0].State
			if state.Readiness != fwire.DeclarationReadinessReady || state.Why != "host:presence_"+presence || state.Host == nil || !strings.Contains(state.Host.Why, "program presence "+presence) {
				t.Fatal("registry obscured observation provenance", state)
			}
		})
	}
}

func TestRuntimeSettingsIsolationPrivateDeclarationsNeverProbeAccount(t *testing.T) {
	saved := declarationEnv
	t.Cleanup(func() { declarationEnv = saved })
	declarationEnv = func(func(error)) router.ProbeEnv {
		return router.ProbeEnv{GOOS: "linux", Home: "/forbidden-owner", Getenv: func(string) string { panic("private product environment read") },
			ReadFile: func(string) ([]byte, error) { panic("private product record read") },
			Stat:     func(string) bool { panic("private product record stat") }}
	}
	placeInstallationDeclarations(t, "comfyui") // selected carrier artifact metadata
	// The old private-absent-config route called this unscoped constructor.
	// Its actual producer reaches the forbidden fake callback: an inert RED
	// control, without consulting any real record or executing a status command.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("legacy discovery route did not reach fake product callback")
			}
		}()
		p, _ := openFixtureProviders(t, t.TempDir(), true, func(error) {})
		if p != nil {
			p.Close()
		}
	}()
	state := t.TempDir()
	config, err := loadInferenceHosts(filepath.Join(state, "inference", inferenceHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	p, err := openFixtureRuntimeProviders(t, runtimeFlags{privateState: true}, state, config, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	if files := p.hostFiles(); len(files) != 1 || files[0].Declaration.Name != "comfyui" || files[0].Source != declarationSourceInstallation {
		t.Fatalf("private absent config lost selected artifact or inherited products: %v", files)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, filepath.Join(state, "inference", inferenceHostsFile), `{"local":[{"kind":"ollama","base":"http://127.0.0.1:11434"}]}`)
	if err := migrateProviderState(state, func(err error) { t.Error(err) }); err != nil {
		t.Fatal(err)
	}
	config, err = loadInferenceHosts(filepath.Join(state, "inference", inferenceHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	p, err = openFixtureRuntimeProviders(t, runtimeFlags{privateState: true}, state, config, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	files := p.hostFiles()
	configured := false
	for _, file := range files {
		configured = configured || file.Declaration.Host.Base == "http://127.0.0.1:11434"
	}
	if len(files) != 2 || !configured {
		t.Fatalf("private configured host lost: %+v", files)
	}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "lmstudio", Kind: "lmstudio", Base: "http://127.0.0.1:11435"}
	if result := p.add(revision, newHostFile(entry, "operator")); result.Outcome != fwire.DeclarationEditOutcomeApplied {
		t.Fatal(result)
	}
	if files := p.hostFiles(); len(files) != 3 {
		t.Fatalf("private explicit registration lost: %+v", files)
	}
}

func TestRuntimeSettingsIsolationExplicitDiscoveryChoiceIsPreserved(t *testing.T) {
	saved := declarationEnv
	t.Cleanup(func() { declarationEnv = saved })
	placeInstallationDeclarations(t, "comfyui")
	for _, choice := range []bool{false, true} {
		calls := 0
		declarationEnv = func(report func(error)) router.ProbeEnv {
			calls++
			return fixtureDeclarations(nil, nil)(report)
		}
		p, err := openFixtureRuntimeProviders(t, runtimeFlags{privateState: true}, t.TempDir(), inferenceHosts{Declared: &choice}, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		p.hostFiles()
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		if (calls > 0) != choice {
			t.Fatalf("explicit declared=%v invoked fixture producer %d times", choice, calls)
		}
	}
}
