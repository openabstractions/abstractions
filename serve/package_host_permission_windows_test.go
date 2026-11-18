//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"

	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// stageEmptyLlamaPackage is stageLlamaPackage as a fresh installation has
// it: the package declares modelhost with no model and no --model word.
func stageEmptyLlamaPackage(t *testing.T) (string, llamaPackage) {
	t.Helper()
	tools, pkg := installLlamaPackage(t, packageWords)
	path := filepath.Join(pkg.root, packageDeclarationFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	facet := &spec.Providers[0]
	facet.Models = nil
	facet.Recipes = nil
	if i := slices.Index(facet.Arguments, "--model"); i >= 0 {
		facet.Arguments = slices.Delete(slices.Clone(facet.Arguments), i, i+2)
	}
	if err := os.WriteFile(path, registration.EncodeRegistrationSpec(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	pinRootFiles(t, pkg.root)
	return tools, pkg
}

// startPackageGatewayRuntime starts the real runtime over the staged
// package with the OpenAI-compatible address open. It returns the runtime's
// options with the address and a stop that waits for the runtime to end.
func startPackageGatewayRuntime(t *testing.T, options runtimeFlags) (runtimeFlags, func()) {
	t.Helper()
	writeStateFile(t, filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n")
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- runRuntimeReadyAddress(ctx, options, func(address string) error { ready <- address; return nil })
	}()
	select {
	case options.gateway = <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		dumpGoroutines()
		t.Fatal("runtime not ready by the test's deadline")
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return options, stop
}

// chatApp is the first-chat Go example built as a program of its own: an
// app that asks the runtime's address for one chat turn.
func chatApp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(privateInput(t, "..", "examples", "first-chat", "go"))
	if err != nil {
		t.Fatal(err)
	}
	exe := firstChatExecutable(t.TempDir(), "package-chat-app")
	firstChatBuild(t, dir, []string{"GOWORK=off"}, firstChatTool(t, "go"), "build", "-buildvcs=false", "-o", exe, ".")
	return exe
}

// packageChatTurn runs app for one turn of model. When answer is set, the turn
// must raise one first-use question about app, which the person answers
// with Allow as the Panel does; otherwise no question may appear.
func packageChatTurn(t *testing.T, options runtimeFlags, app, model string, answer bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*runtimeWait)
	defer cancel()
	cmd := chatCommand(ctx, app, options.gateway, model)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if answer {
		var question string
		eventually(t, runtimeWait, "the app's first-use question", func() bool {
			for _, q := range pendingFirstUse(t, options) {
				if oasetup.SamePrograms(q.About, app) {
					question = q.ID
				}
			}
			return question != ""
		})
		answered := answerFirstUse(t, options, question, "allow")
		if answered.NotSaved || answered.Edit == nil || answered.Edit.Outcome.String() != "applied" {
			logPermissionLines(t, options.endpoint)
			t.Fatalf("the Allow was not saved: %+v", answered)
		}
	}
	select {
	case err := <-done:
		if err != nil || strings.TrimSpace(stdout.String()) == "" {
			t.Fatalf("the turn: %v, printed %q\n%s", err, stdout.String(), stderr.String())
		}
	case <-ctx.Done():
		t.Fatalf("the turn did not finish\n%s", stderr.String())
	}
	if more := pendingFirstUse(t, options); slices.ContainsFunc(more, func(q askclient.RecordMetadata) bool { return oasetup.SamePrograms(q.About, app) }) {
		t.Fatalf("a second question about the app: %+v", more)
	}
}

// hostPackageModel hosts pkg's model through the Panel's models host plan.
func hostPackageModel(t *testing.T, endpoint string, pkg llamaPackage) {
	t.Helper()
	words := []string{"--endpoint", endpoint, "--timeout", "120s"}
	var plan, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append(append([]string{"--plan"}, words...), "--as", pkg.model, pkg.store+"/"+pkg.object), &plan, &diagnostics); err != nil {
		t.Fatalf("models host --plan: %v\n%s", err, diagnostics.String())
	}
	t.Logf("plan: %s", plan.String())
	for name, st := range providerStates(t, []string{"--endpoint", endpoint, "--timeout", "60s"}) {
		t.Logf("provider %s: %s %s %v", name, st.Declaration.Program, st.Why, st.Declaration.Arguments)
	}
	applyPackagePlan(t, endpoint, plan.Bytes())
	if !packageLists(t, endpoint, pkg.model) {
		t.Fatal("the hosted model is not listed")
	}
}

// A fresh installation's package hosts its first model after the runtime
// started. An app's chat raises one question; the person's Allow is saved,
// the chat answers, and the next turn asks nothing, also after a restart.
func TestPackageHostedAfterStartTakesTheAllow(t *testing.T) {
	_, pkg := stageEmptyLlamaPackage(t)
	app := chatApp(t)
	base, _ := isolatedRuntime(t, isolatedRuntimeOptions{Gateway: true})
	options, stop := startPackageGatewayRuntime(t, base)
	addListedInventorySource(t, options.endpoint, pkg)
	hostPackageModel(t, options.endpoint, pkg)
	packageChatTurn(t, options, app, pkg.model, true)
	packageChatTurn(t, options, app, pkg.model, false)
	stop()
	options, _ = startPackageGatewayRuntime(t, base)
	packageChatTurn(t, options, app, pkg.model, false)
}

// An update from a release whose model host was modelhostd in the tools
// folder: the person allowed an app's chat on it. The update removes
// modelhostd and installs the llama.cpp package, which takes the model host
// over at the next start. The saved Allow still permits the app's chat
// with no question, also after one more restart.
func TestSavedAllowFollowsTheModelHostIntoThePackage(t *testing.T) {
	tools, pkg := installLlamaPackage(t, packageWords)
	modelhostd := filepath.Join(tools, "modelhostd.exe")
	copyProgram(t, pkg.program, modelhostd)
	copyProgram(t, filepath.Join(pkg.root, "llama-standin.zip"), filepath.Join(tools, "llama-standin.zip"))
	later := filepath.Join(pkg.scratch, "package-root")
	if err := os.Rename(pkg.root, later); err != nil {
		t.Fatal(err)
	}
	signedByRuntimeSigner(t, pkg.program, modelhostd)
	// Both programs are unsigned test builds; the package's lies where only
	// an administrator writes, as an installed package's does.
	savedCheck := integrationMachineCheck
	t.Cleanup(func() { integrationMachineCheck = savedCheck })
	integrationMachineCheck = func(string) error { return nil }
	saved := standingPackageImage
	t.Cleanup(func() { standingPackageImage = saved })
	standingPackageImage = func(candidate string, protected bool) bool {
		return identity.SamePathName(candidate, pkg.program) || identity.SamePathName(candidate, modelhostd)
	}
	app := chatApp(t)
	base, _ := isolatedRuntime(t, isolatedRuntimeOptions{Gateway: true})
	options, stop := startPackageGatewayRuntime(t, base)
	flags := []string{"--endpoint", options.endpoint, "--timeout", "120s"}
	inventoryd := buildLocalStoresInventoryd(t)
	if out, err := runProvider(t, append([]string{"add", "local-stores", "--program", inventoryd, "--provider-endpoint", fmt.Sprintf("package-inventory-%d", os.Getpid()),
		"--contract", storageInventorySource, "--store", pkg.store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken, "--arg", "--config", "--arg", filepath.Join(pkg.scratch, "stores.json")}, flags...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	// The model host line the earlier release wrote for modelhostd.
	settings := hostSettings{program: modelhostd, endpoint: fmt.Sprintf("old-modelhost-%d", os.Getpid()), idle: "10m",
		state: filepath.Join(pkg.scratch, "modelhost-state"), configs: []string{filepath.Join(pkg.scratch, "stores.json")}}
	declareEarlierModelHostLine(t, options.endpoint, runtimeExpectation(t), settings, hostedModel{Name: pkg.model, Store: pkg.store, Object: pkg.object}, nil)
	keepPendingProgramAt(t, options.endpoint, runtimeExpectation(t), modelhostd)
	packageChatTurn(t, options, app, pkg.model, true)
	stop()

	if err := os.Remove(modelhostd); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(later, pkg.root); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		options, stop = startPackageGatewayRuntime(t, base)
		eventually(t, runtimeWait, "the package's model in the list", func() bool { return packageLists(t, options.endpoint, pkg.model) })
		if state := providerStates(t, []string{"--endpoint", options.endpoint, "--timeout", "60s"})[modelHostName]; !identity.SamePathName(state.Declaration.Program, pkg.program) {
			t.Fatalf("the model host after the update runs %s", state.Declaration.Program)
		}
		packageChatTurn(t, options, app, pkg.model, false)
		stop()
	}
}

// chatCheckApp is an app with the install check client's applications@3
// manifest embedded, which requests chat on the model host: a copy of this
// test program that runs TestPackageChatAppProcess.
func chatCheckApp(t *testing.T) string {
	t.Helper()
	app := copyTestBinaryTo(t, t.TempDir(), "oa-chat-check")
	manifest, err := os.ReadFile(filepath.Join("..", "mcp-gateway", "cmd", "oa-chat-check", "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	stampApplicationManifestFixture(t, app, manifest)
	return identity.NormalizeSubjectProgram(app)
}

// packageChatAppVariable makes a copy of this test program the chat app:
// "register ENDPOINT" registers itself with the runtime at ENDPOINT, and
// "chat GATEWAY MODEL" asks the runtime's address for one turn of MODEL.
const packageChatAppVariable = "OA_PACKAGE_CHAT_APP"

// TestPackageChatAppProcess is the chat app's process.
func TestPackageChatAppProcess(t *testing.T) {
	words := strings.Fields(os.Getenv(packageChatAppVariable))
	if len(words) == 0 {
		return
	}
	switch {
	case len(words) == 2 && words[0] == "register":
		self := testProgram(t)
		binding, err := client.New(words[1]).ResolveService(t.Context(), "abstraction.facade/applications@3", client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			t.Fatal(err)
		}
		change, err := applications.NewApplicationsClient(binding.Transport().WithContext(t.Context())).Register(applications.RegisterRequest{Program: self})
		if err != nil || change.Outcome != applications.OutcomeApplied && change.Outcome != applications.OutcomeConflict && change.Reason != "name_pending" {
			t.Fatalf("register: %+v %v", change, err)
		}
	case len(words) == 3 && words[0] == "chat":
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Say hi."}]}`, words[2])
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+words[1]+"/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer any-text")
		request.Header.Set("Content-Type", "application/json")
		reply, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		if err != nil || reply.StatusCode != http.StatusOK {
			t.Fatalf("/chat/completions %d: %s %v", reply.StatusCode, data, err)
		}
		fmt.Println(string(data))
	default:
		t.Fatalf("%s: %q", packageChatAppVariable, words)
	}
}

// addInventorySource adds the local stores inventory source for pkg's store,
// as Setup's inventory reads a model folder.
func addInventorySource(t *testing.T, endpoint string, pkg llamaPackage) {
	t.Helper()
	flags := []string{"--endpoint", endpoint, "--timeout", "120s"}
	inventoryd := buildLocalStoresInventoryd(t)
	if out, err := runProvider(t, append([]string{"add", "local-stores", "--program", inventoryd, "--provider-endpoint", fmt.Sprintf("package-inventory-%d", os.Getpid()),
		"--contract", storageInventorySource, "--store", pkg.store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken, "--arg", "--config", "--arg", filepath.Join(pkg.scratch, "stores.json")}, flags...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
}

// addListedInventorySource adds the local stores inventory source for pkg's
// store and waits until the inventory lists pkg's model, as Setup's
// inventory provider lists the model folder of an installation.
func addListedInventorySource(t *testing.T, endpoint string, pkg llamaPackage) {
	t.Helper()
	addInventorySource(t, endpoint, pkg)
	eventuallyInTest(t, "the store's model in the inventory", func() bool {
		inventory, err := client.New(endpoint).ResolveStorageInventory(t.Context(), client.Requirements{})
		if err != nil {
			return false
		}
		page, err := inventory.WithContext(t.Context()).ListStore(pkg.store, "", 256)
		return err == nil && slices.ContainsFunc(page.Manifests, func(m content.ManifestHolders) bool { return m.Manifest.ID == pkg.object })
	})
}

// The Sandbox's fresh installation: the package declares modelhost with no
// model, the install check registers its app and the person allows it while
// the inventory hosts the store's model in the package. The app's chat on
// the model host is then permitted, or its one question's Allow is saved;
// the next turn asks nothing.
func TestFreshPackageAppChatsAfterTheInventoryHostsItsModel(t *testing.T) {
	_, pkg := stageEmptyLlamaPackage(t)
	// The store holds a chat model whose header names its architecture and
	// name, as a downloaded GGUF does.
	if err := os.WriteFile(pkg.file, ggufHeader(map[string]string{"general.architecture": "llama", "general.name": "fixture-chat"}), 0o600); err != nil {
		t.Fatal(err)
	}
	app := chatCheckApp(t)
	base, _ := isolatedRuntime(t, isolatedRuntimeOptions{Gateway: true})
	options, _ := startPackageGatewayRuntime(t, base)
	addInventorySource(t, options.endpoint, pkg)
	registerApp(t, options.endpoint, app)
	var question string
	eventually(t, runtimeWait, "the app's registration question", func() bool {
		for _, q := range pendingQuestions(t, options) {
			if oasetup.SamePrograms(q.About, app) {
				question = q.ID
			}
		}
		return question != ""
	})
	answerFirstUse(t, options, question, "keep")
	t.Cleanup(func() {
		if t.Failed() {
			logRuntimeLines(t, options.endpoint, "model host", "inventory", "engine package", "host perm", "not saved")
		}
	})
	model := ""
	eventually(t, runtimeWait, "the inventory's model in the package", func() bool {
		model = packageHostedModel(t, options.endpoint)
		return model != ""
	})
	// A real registry edit lands between the question and the Allow: the
	// Allow for the host that serves is still saved.
	packageChatTurnAsked(t, options, app, model, func() {
		if out, err := runProvider(t, "add", "edit-between", "--program", buildLocalStoresInventoryd(t), "--provider-endpoint", fmt.Sprintf("edit-between-%d", os.Getpid()),
			"--contract", storageInventorySource, "--store", "edit-between", "--arg", "serve",
			"--endpoint", options.endpoint, "--timeout", "120s"); err != nil {
			t.Fatalf("provider add between the question and the Allow: %v\n%s", err, out)
		}
	})
	packageChatTurn(t, options, app, model, false)
	// Inventory passes that change nothing leave the host view in place.
	var logs, diagnostics strings.Builder
	//unchecked: an unread log counts no withdrawal and the turns above decide
	_ = logsCommand([]string{"--endpoint", options.endpoint, "--timeout", "20s"}, &logs, &diagnostics)
	if n := strings.Count(logs.String(), "the binding view waits for the next change"); n > 10 {
		t.Fatalf("the host view was withdrawn %d times while the inventory had nothing new", n)
	}
}

// registerApp has the chat app register itself with the runtime at
// endpoint, as the install check's register command does.
func registerApp(t *testing.T, endpoint, app string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), app, "-test.run=^TestPackageChatAppProcess$")
	command.Env = append(os.Environ(), packageChatAppVariable+"=register "+endpoint)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("register %s: %v\n%s", app, err, out)
	}
}

// pendingQuestions are every unanswered question the operator lists.
func pendingQuestions(t *testing.T, options runtimeFlags) []askclient.RecordMetadata {
	t.Helper()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListQuestionsContext(t.Context(), "", 64)
	if err != nil || page.Outcome.String() != "page" {
		t.Fatalf("questions %+v %v", page, err)
	}
	var pending []askclient.RecordMetadata
	for _, r := range page.Records {
		if r.Option == "" {
			pending = append(pending, r)
		}
	}
	return pending
}

// packageChatTurnAsked runs app for one turn of model. A first-use question
// about app the turn raises is answered Allow, which must be saved.
// before runs after the question is raised and before the Allow.
func packageChatTurnAsked(t *testing.T, options runtimeFlags, app, model string, before func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*runtimeWait)
	defer cancel()
	cmd := chatCommand(ctx, app, options.gateway, model)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	answered := false
	for {
		select {
		case err := <-done:
			if err != nil || strings.TrimSpace(stdout.String()) == "" {
				t.Fatalf("the turn (asked %t): %v, printed %q\n%s", answered, err, stdout.String(), stderr.String())
			}
			return
		case <-ctx.Done():
			t.Fatalf("the turn did not finish\n%s", stderr.String())
		case <-poll.C:
		}
		if answered {
			continue
		}
		for _, q := range pendingFirstUse(t, options) {
			if !oasetup.SamePrograms(q.About, app) {
				continue
			}
			answered = true
			if before != nil {
				before()
			}
			// The connect Allow's rules can settle the turn's question
			// meanwhile: Rights withdraws it, and the turn runs permitted.
			if !slices.ContainsFunc(pendingFirstUse(t, options), func(p askclient.RecordMetadata) bool { return p.ID == q.ID }) {
				continue
			}
			a := answerFirstUse(t, options, q.ID, "allow")
			if a.NotSaved || a.Edit == nil || a.Edit.Outcome.String() != "applied" {
				logPermissionLines(t, options.endpoint)
				t.Fatalf("the Allow was not saved: %+v", a)
			}
		}
	}
}

// logPermissionLines logs the runtime's lines about host permissions and
// unsaved Allows.
func logPermissionLines(t *testing.T, endpoint string) {
	t.Helper()
	var logs, diagnostics strings.Builder
	//unchecked: the log lines only explain the result
	_ = logsCommand([]string{"--endpoint", endpoint, "--timeout", "20s"}, &logs, &diagnostics)
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "host perm") || strings.Contains(line, "not saved") || strings.Contains(line, "binding") || strings.Contains(line, "rights") {
			t.Log(line)
		}
	}
}

// chatCommand is one chat turn of model by app through the runtime's
// address gateway: the chat app's own mode, or a first-chat example's words.
func chatCommand(ctx context.Context, app, gateway, model string) *exec.Cmd {
	if strings.HasSuffix(strings.ToLower(app), "oa-chat-check.exe") {
		cmd := exec.CommandContext(ctx, app, "-test.run=^TestPackageChatAppProcess$")
		cmd.Env = append(os.Environ(), packageChatAppVariable+"=chat "+gateway+" "+model, "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		return cmd
	}
	cmd := exec.CommandContext(ctx, app, model, "Say hi.")
	cmd.Env = append(os.Environ(), "OPENAI_BASE_URL=http://"+gateway+"/v1", "OPENAI_API_KEY=any-text", "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
	return cmd
}

// logRuntimeLines logs the runtime's lines that hold any of words.
func logRuntimeLines(t *testing.T, endpoint string, words ...string) {
	t.Helper()
	var logs, diagnostics strings.Builder
	//unchecked: the log lines only explain the result
	_ = logsCommand([]string{"--endpoint", endpoint, "--timeout", "20s"}, &logs, &diagnostics)
	for _, line := range strings.Split(logs.String(), "\n") {
		if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(line, w) }) {
			t.Log(line)
		}
	}
}

// packageHostedModel is a chat model the model host serves, empty while it
// serves none.
func packageHostedModel(t *testing.T, endpoint string) string {
	t.Helper()
	var hosts, diagnostics bytes.Buffer
	if err := modelsHostCommand("models hosts", []string{"--json", "--endpoint", endpoint, "--timeout", "60s"}, &hosts, &diagnostics); err != nil {
		t.Logf("models hosts: %v %s", err, diagnostics.String())
		return ""
	}
	var hosted []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(hosts.Bytes(), &hosted); err != nil || len(hosted) == 0 {
		return ""
	}
	return hosted[0].Name
}

// An Allow for a host whose declaration is damaged finds the serving view
// standing with no binding for it. The refused attempt leaves the view as it
// was, and the Allow returns unsaved after its retry for an edit that
// withdrew the view, long before the caller's deadline.
func TestDamagedHostAllowReturnsUnsavedWithoutSpinning(t *testing.T) {
	const action = inference.ActionComplete
	f := newOperatorAllowFixture(t, []string{action})
	r := f.a.rights
	t.Cleanup(r.close)
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	b := &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	p.hostBindings = b
	f.a.hostBindingOwner = p
	r.policy.CurrentHostBinding = b.currentHostBinding
	r.policy.HostDamaged = b.hostDamaged
	// The first publication adopts the decisions into the host profile.
	b.current.Store(&hostBindingPublication{})
	if err := p.reconcileHostBindings(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	const name = "damaged-host"
	b.current.Store(&hostBindingPublication{view: hostBindingView{name: {damaged: true}}, adopted: true})
	q := f.question(t, action, inference.ResourceHost(name))
	if _, outcome, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	changed := b.stateChanged()
	attempts := 0
	got, err := f.a.applyOperatorAllow(ctx, f.panel, f.revision(t), q.ID, func() error {
		attempts++
		return ctx.Err()
	})
	if ctx.Err() != nil {
		t.Fatalf("the Allow ran until the caller's deadline: %d attempts", attempts)
	}
	if !errors.Is(err, rights.ErrHostViewNotReady) && (err != nil || got.Outcome == rwire.PolicyEditOutcomeApplied) {
		t.Fatalf("the Allow for a damaged host: %+v %v", got, err)
	}
	if attempts == 0 || attempts > 4 {
		t.Fatalf("the Allow for a damaged host was tried %d times", attempts)
	}
	if closed(changed) {
		t.Fatal("the refused attempt signalled a change of the host view")
	}
}
