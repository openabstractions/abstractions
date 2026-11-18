package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Provider declarations and inference host adds under architect ruling (3)
// of 2026-11-22: the same change gate as rights edits (RIGHTS-O17), through
// the runtime's real registry, inference operator, rights policy and asks
// Book.

func shortPendingEditWait(t *testing.T) {
	t.Helper()
	saved := followPendingEdit
	followPendingEdit = func(caller context.Context, machine *facade.Machine, command, reason string) (bool, error) {
		ctx, cancel := context.WithDeadline(caller, time.Time{})
		defer cancel()
		return saved(ctx, machine, command, reason)
	}
	t.Cleanup(func() { followPendingEdit = saved })
}

// ruleRead reads one rule as the policy holds it.
func (g *changeGate) ruleRead(t *testing.T, program, action, resource string) string {
	t.Helper()
	read, err := g.rights(t, "read", "--program", program, "--action", action, "--resource", resource)
	if err != nil && read.Outcome != "unknown" {
		t.Fatalf("read %s on %s: %v %+v", action, resource, err, read)
	}
	return read.Outcome
}

func (g *changeGate) declared(t *testing.T, name string) bool {
	t.Helper()
	_, found := providerStates(t, []string{"--endpoint", g.options.endpoint})[name]
	return found
}

// pendingID reads the request id a pending command printed.
func pendingID(t *testing.T, err error) string {
	t.Helper()
	if exitCode(err) != oasetup.ExitWaiting || err == nil {
		t.Fatalf("not pending: %v", err)
	}
	_, rest, ok := strings.Cut(err.Error(), "--follow ")
	if !ok || rest == "" {
		t.Fatalf("no request id: %v", err)
	}
	return strings.TrimSpace(rest)
}

// An unelevated `provider add` is one pending request: neither the
// declaration nor its card rules exist until the person allows it; Allow
// applies both, once.
func TestCommandLineProviderAddWaitsForThePerson(t *testing.T) {
	shortPendingEditWait(t)
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	endpoint := []string{"--endpoint", g.options.endpoint}

	out, err := runProvider(t, append([]string{"add", "localai", "--program", bin, "--provider-endpoint", "localai", "--contract", "abstraction.inference/chat@1", "--card", "0"}, endpoint...)...)
	id := pendingID(t, err)
	if g.declared(t, "localai") || g.ruleRead(t, bin, resourceservice.ActionHold, ResourceCard("0")) != "unknown" {
		t.Fatalf("a pending declaration changed something: %s", out)
	}
	question := g.question(t, id)
	if question.Key != "rights.change" || !strings.Contains(question.Text, "add the provider 'localai'") || !strings.Contains(question.Text, "use the graphics card") {
		t.Fatalf("the person's question: %+v", question)
	}
	g.asPanel(t, id, "allow")
	if _, err := g.rights(t, "requests", "--follow", id, "--wait", testWaitFlag(t)); err != nil {
		t.Fatalf("the allowed declaration: %v", err)
	}
	if !g.declared(t, "localai") || g.ruleRead(t, bin, resourceservice.ActionHold, ResourceCard("0")) != "found" || g.ruleRead(t, bin, resourceservice.ActionHold, resourceservice.ResourceAwake) != "found" {
		t.Fatal("Allow did not apply the declaration and its rules")
	}
	if lines := g.activity(t, 1); len(lines) != 1 || !strings.HasPrefix(lines[0]["change"], "add the provider 'localai'") || lines[0]["undo"] == "" {
		t.Fatalf("the allowed declaration's Activity line: %+v", lines)
	}
}

// A declaration the person allowed applies when another writer saves the
// list between its read and the write.
func TestAllowedProviderAddAppliesAfterAnotherWriterSaved(t *testing.T) {
	shortPendingEditWait(t)
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	endpoint := []string{"--endpoint", g.options.endpoint}
	_, err := runProvider(t, append([]string{"add", "localai", "--program", bin, "--provider-endpoint", "localai", "--contract", "abstraction.inference/chat@1"}, endpoint...)...)
	id := pendingID(t, err)
	var once sync.Once
	previous := allowedDeclarationListed
	allowedDeclarationListed = func() {
		once.Do(func() {
			g.elevated.Store(true)
			defer g.elevated.Store(false)
			if out, err := runProvider(t, append([]string{"add", "other", "--program", bin, "--provider-endpoint", "other", "--contract", "abstraction.inference/chat@1"}, endpoint...)...); err != nil {
				t.Errorf("the other writer: %v %s", err, out)
			}
		})
	}
	t.Cleanup(func() { allowedDeclarationListed = previous })
	g.asPanel(t, id, "allow")
	if _, err := g.rights(t, "requests", "--follow", id, "--wait", testWaitFlag(t)); err != nil {
		t.Fatalf("the allowed declaration: %v", err)
	}
	if !g.declared(t, "localai") || !g.declared(t, "other") {
		t.Fatal("the allowed declaration did not apply after another writer saved")
	}
}

// deadlinePassedCaller is a caller whose deadline has passed while its timer
// has not yet marked it done, as a call's native I/O sees it under load.
type deadlinePassedCaller struct{ context.Context }

func (deadlinePassedCaller) Deadline() (time.Time, bool) {
	return time.Now().Add(-time.Millisecond), true
}

// A follow whose call ended at the caller's deadline leaves the same pending
// request in either ordering of the call's error and the caller's timer.
func TestPendingEditFollowEndsPendingAtThePassedCallerDeadline(t *testing.T) {
	if err := callerEnded(t.Context()); err != nil {
		t.Fatalf("a live caller ended: %v", err)
	}
	cause := callerEnded(deadlinePassedCaller{t.Context()})
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Fatalf("a passed caller deadline read as %v", cause)
	}
	state := rightswire.ChangeRequestState{Outcome: rightswire.ChangeRequestOutcomePending, ID: "fixture-request", Expires: "it expires"}
	if err := pendingEditStopped("provider add", state, cause); pendingID(t, err) != state.ID {
		t.Fatalf("the passed deadline left %v", err)
	}
}

func TestProviderDeclarationObservationOutlivesFramingBudget(t *testing.T) {
	shortPendingEditWait(t)
	var following atomic.Bool
	admitted := make(chan string, 1)
	g := startChangeGateWithObserve(t, 0, func(id string, wait time.Duration) {
		if following.Load() && wait > 0 {
			select {
			case admitted <- id:
			default:
			}
		}
	})
	const name = "localai"
	program := probeBinary(t)
	_, err := runProvider(t, "add", name, "--program", program, "--provider-endpoint", name, "--contract", inference.Contract,
		"--card", "0", "--endpoint", g.options.endpoint)
	id := pendingID(t, err)
	const (
		observationWaitMS = 20_000
		callerBudget      = observationWaitMS*time.Millisecond + listen.DefaultFrameTimeout
		shortCaller       = 200 * time.Millisecond
	)
	ctx, cancel := context.WithTimeout(t.Context(), callerBudget)
	defer cancel()
	machine := facade.New(g.options.endpoint)
	operator, err := machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := operator.ObserveChangeRequestContext(ctx, id, 0); err != nil || state.Outcome != rightswire.ChangeRequestOutcomePending {
		t.Fatalf("immediate pending observation: %+v, %v", state, err)
	}
	short, stopShort := context.WithTimeout(ctx, shortCaller)
	handled, err := followPendingEditFromCaller(short, machine, "provider add", "pending:"+id)
	stopShort()
	if !handled || pendingID(t, err) != id {
		t.Fatalf("the caller's deadline did not leave the same pending request: %v", err)
	}
	interrupted, stopInterrupted := context.WithCancel(ctx)
	defer stopInterrupted()
	interruptedResult := make(chan error, 1)
	following.Store(true)
	go func() {
		_, err := followPendingEditFromCaller(interrupted, machine, "provider add", "pending:"+id)
		interruptedResult <- err
	}()
	select {
	case got := <-admitted:
		if got != id {
			t.Fatalf("native Observe entered for %s, want %s", got, id)
		}
	case err := <-interruptedResult:
		t.Fatalf("caller completed before native Observe admitted the request: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	following.Store(false)
	stopInterrupted()
	select {
	case err := <-interruptedResult:
		if exitCode(err) != oasetup.ExitInterrupted || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "--follow "+id) {
			t.Fatalf("interruption did not leave the same pending request: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	type observation struct {
		state rightswire.ChangeRequestState
		err   error
	}
	result := make(chan observation, 1)
	go func() {
		state, err := operator.ObserveChangeRequestContext(ctx, id, observationWaitMS)
		result <- observation{state, err}
	}()
	beyondFraming := time.NewTimer(listen.DefaultFrameTimeout + time.Second)
	defer beyondFraming.Stop()
	select {
	case got := <-result:
		t.Fatalf("the observation ended before the person's answer: %+v, %v", got.state, got.err)
	case <-beyondFraming.C:
	}
	if decision := g.asPanel(t, id, "allow"); decision.Outcome.String() != "answered" {
		t.Fatalf("the person's Allow: %+v", decision)
	}
	// An observation the Allow did not wake ends at its own wait and reads
	// pending.
	if got := <-result; got.err != nil || got.state.Outcome != rightswire.ChangeRequestOutcomeApplied || got.state.ID != id {
		t.Fatalf("the person's Allow did not wake the pending observation into its receipt: %+v, %v", got.state, got.err)
	}
	if !g.declared(t, name) || g.ruleRead(t, program, resourceservice.ActionHold, ResourceCard("0")) != "found" {
		t.Fatal("the observed receipt did not apply the declaration and its rule")
	}
}

// An elevated caller's declaration applies at once, with its Activity line.
func TestElevatedProviderAddIsExempt(t *testing.T) {
	shortPendingEditWait(t)
	g := startChangeGate(t, 0)
	g.elevated.Store(true)
	bin := probeBinary(t)
	out, err := runProvider(t, "add", "localai", "--program", bin, "--provider-endpoint", "localai", "--contract", "abstraction.inference/chat@1", "--card", "0", "--endpoint", g.options.endpoint)
	if err != nil || !g.declared(t, "localai") || g.ruleRead(t, bin, resourceservice.ActionHold, ResourceCard("0")) != "found" {
		t.Fatalf("an elevated declaration was not exempt: %v\n%s", err, out)
	}
	if lines := g.activity(t, 1); len(lines) != 1 || lines[0]["exempt"] != "true" {
		t.Fatalf("the exempt declaration's Activity line: %+v", lines)
	}
}

func TestPanelRemovedCardPermissionSurvivesRuntimeRestarts(t *testing.T) {
	state := filepath.Join(privatetest.Dir(t), "private")
	program := probeBinary(t)
	const name = "localai"
	action, resource := resourceservice.ActionHold, ResourceCard("0")
	scope := []string{"--program", program, "--action", action, "--resource", resource}
	for _, phase := range []string{"Declare and Remove", "restart and Allow", "restart after second Remove"} {
		t.Run(phase, func(t *testing.T) {
			g := &changeGate{}
			g.panel.Store(true)
			g.options = gatedRuntimeIn(t, state, func(o *runtimeFlags) {
				o.composedRights = func(r *runtimeRights) { r.operatorDirect = func(*identity.Peer) bool { return g.panel.Load() } }
			})
			if phase == "Declare and Remove" {
				out, err := runProvider(t, "add", name, "--program", program, "--provider-endpoint", name, "--contract", "abstraction.inference/chat@1",
					"--card", "0", "--endpoint", g.options.endpoint)
				if err != nil {
					t.Fatalf("declare inert provider: %v\n%s", err, out)
				}
			}
			if !g.declared(t, name) {
				t.Fatal("the provider is no longer declared")
			}
			want := "unknown"
			if phase == "Declare and Remove" {
				want = "found"
			}
			if got := g.ruleRead(t, program, action, resource); got != want {
				t.Fatalf("card permission: %s, want %s", got, want)
			}
			if got := g.ruleRead(t, program, action, resourceservice.ResourceAwake); got != "found" {
				t.Fatalf("unchanged awake permission: %s", got)
			}
			if phase == "restart and Allow" {
				if reply, err := g.rights(t, append([]string{"grant"}, scope...)...); err != nil || reply.Outcome != "applied" ||
					g.ruleRead(t, program, action, resource) != "found" {
					t.Fatalf("explicit Panel Allow did not restore the card permission: %+v %v", reply, err)
				}
			}
			if phase != "restart after second Remove" {
				reply, err := g.rights(t, append([]string{"revoke"}, scope...)...)
				if err != nil || reply.Outcome != "applied" || reply.Matched == nil || !*reply.Matched || g.ruleRead(t, program, action, resource) != "unknown" {
					t.Fatalf("the Panel did not remove the exact card permission: %+v %v", reply, err)
				}
			}
		})
	}
}

// newStandingInstallation starts a runtime whose installation folder holds
// OA's shipped model host program, with no declaration yet. It returns the
// runtime's gate and registration directory, the program and the
// installation's declarations folder.
func newStandingInstallation(t *testing.T) (*changeGate, *applicationDirectory, string, string) {
	t.Helper()
	shortPendingEditWait(t)
	tools, dir := newInstallationDir(t)
	program := filepath.Join(tools, "example-provider")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	image := []byte("shipped")
	if err := os.WriteFile(program, image, 0o700); err != nil {
		t.Fatal(err)
	}
	// The installation, its program and its declarations folder, lies in a
	// folder root alone can change on Linux.
	tools = trustedpathtest.PlaceTree(t, tools)
	program = filepath.Join(tools, filepath.Base(program))
	placedDeclarations := filepath.Join(tools, filepath.Base(dir))
	if placedDeclarations != dir {
		dir = placedDeclarations
		savedDeclarations := installationDeclarationPath
		installationDeclarationPath = func() (string, error) { return dir, nil }
		t.Cleanup(func() { installationDeclarationPath = savedDeclarations })
	}
	saved := standingInstallFolders
	standingInstallFolders = func() []string { return []string{tools} }
	t.Cleanup(func() { standingInstallFolders = saved })
	state := filepath.Join(privatetest.Dir(t), "private")
	var directory *applicationDirectory
	composed := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(dir string, host *applicationsHost) {
		if dir == state {
			directory = host.directory
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = composed })
	g := &changeGate{}
	g.options = gatedRuntimeIn(t, state, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return false }
			r.peerElevated = func(*identity.Peer) bool { return false }
		}
	})
	if directory == nil {
		t.Fatal("runtime did not compose its registration directory")
	}
	return g, directory, program, dir
}

// A declaration that repeats OA's shipped declaration (its name and program
// pair has product standing, and its arguments, endpoint and resources match),
// as Setup and the installer make them, applies without a question. The same
// declaration with altered arguments, and a shipped program under a name it
// does not ship, ask (security review 2026-11-22, F4).
func TestProductStandingDeclarationIsExempt(t *testing.T) {
	exampleShippedEngine(t)
	g, directory, program, dir := newStandingInstallation(t)
	image := []byte("shipped")
	// The bundled input arrives after startup. The installation folder's
	// notice registers it with product standing; the test waits for that pass.
	bundled := t.TempDir()
	writeBundledDeclaration(t, bundled, "example-image", filepath.Base(program), "example-image", []string{"serve"})
	trustedpathtest.PlaceInto(t, dir, bundled)
	if err := directory.hostBindingOwner.Load().installationDiscovery.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	offFile := runtimeProviders{disabledPath: filepath.Join(g.options.stateDir, oasetup.DisabledDeclarationsFile)}
	key := identity.NormalizeSubjectProgram(program)
	checkRow := func(stage, declarer string, disabled bool) {
		t.Helper()
		row, found := providerStates(t, []string{"--endpoint", g.options.endpoint})["example-image"]
		matchesDeclarer := row.DeclaredBy == declarer || declarer != oasetup.DeclaredByInstallation && oasetup.SamePrograms(row.DeclaredBy, declarer)
		if !found || !matchesDeclarer || !oasetup.SamePrograms(row.Declaration.Program, program) ||
			!slices.Equal(row.Declaration.Arguments, []string{"serve"}) || row.Declaration.Endpoint != "example-image" ||
			row.Declaration.Transport != wire.DeclarationTransportNative || row.Declaration.Activation != wire.ActivationOnDemand ||
			!slices.Equal(row.Declaration.Contracts, []string{inference.Contract}) || len(row.Declaration.Resources) != 0 ||
			(row.Readiness == wire.DeclarationReadinessDisabled) != disabled ||
			disabled && row.Why != "operator" {
			t.Fatalf("%s: wrong provider state: %+v", stage, row)
		}
		off, _, err := offFile.disabledDeclarations()
		if err != nil || off["example-image"] != disabled || len(off) > 1 || !disabled && len(off) != 0 {
			t.Fatalf("%s: wrong saved off choice: %v, %v", stage, off, err)
		}
	}
	checkRegistration := func(stage string, declared bool, source string) {
		t.Helper()
		ctx, cancel := runtimeTestContext(t, t.Context())
		defer cancel()
		rows, removals, _, err := directory.programProviderSnapshot(ctx)
		if err != nil {
			t.Fatalf("%s: read saved registrations: %v", stage, err)
		}
		for _, removal := range removals {
			if removal.Facet.Name == "example-image" {
				t.Fatalf("%s: installation withdrawal created an operator removal receipt: %+v", stage, removal)
			}
		}
		row := slices.IndexFunc(rows, func(row providerFile) bool { return row.Declaration.Name == "example-image" })
		if declared != (row >= 0) || declared && (rows[row].Source != source || rows[row].Disabled) {
			t.Fatalf("%s: wrong saved declaration: %+v", stage, rows)
		}
		if runtime.GOOS != "windows" {
			return
		}
		proof, revision, err := directory.programImage(ctx, key)
		if err != nil || declared != (revision != "" && proof != nil) || !declared && (revision != "" || proof != nil) {
			t.Fatalf("%s: wrong saved image presence: %+v, %q, %v", stage, proof, revision, err)
		}
		if declared {
			fileKey, err := fileid.FileKey(program)
			if err != nil || fileKey == "" || proof.Program != key || proof.FileKey != fileKey || proof.Proof != identity.ProofUnsigned ||
				proof.ImageSHA256 != fmt.Sprintf("%x", sha256.Sum256(image)) || proof.MachineCore {
				t.Fatalf("%s: first-image proof does not match the fixture file: %+v, %v", stage, proof, err)
			}
		}
	}
	add := func(name string, args ...string) error {
		t.Helper()
		_, err := runProvider(t, append([]string{"add", name, "--program", program, "--provider-endpoint", "example-image", "--contract", inference.Contract, "--endpoint", g.options.endpoint}, args...)...)
		return err
	}
	checkRow("bundled input", oasetup.DeclaredByInstallation, false)
	checkRegistration("bundled input", true, declarationSourceInstallation)
	pendingID(t, add("example-image", "--arg", "serve", "--arg", "--debug-port=9222"))
	checkRow("after the altered declaration asks", oasetup.DeclaredByInstallation, false)
	checkRegistration("after the altered declaration asks", true, declarationSourceInstallation)
	// The person turns OA's declaration off: the off list holds it and its
	// registration stays. Declaring it again as shipped asks nothing.
	// The exact repeat records as the installation's own, and the off list
	// keeps it off until the person turns it on (provider turn-on ruling,
	// addendum 3).
	if out, err := runProvider(t, "remove", "example-image", "--endpoint", g.options.endpoint); err != nil {
		t.Fatalf("remove: %v %s", err, out)
	}
	checkRow("after the person removes the bundled declaration", oasetup.DeclaredByInstallation, true)
	checkRegistration("after the person removes the bundled declaration", true, declarationSourceInstallation)
	if err := add("example-image", "--arg", "serve"); err != nil {
		t.Fatalf("OA's shipped declaration was asked about: %v", err)
	}
	checkRow("after the exact redeclaration", oasetup.DeclaredByInstallation, true)
	checkRegistration("after the exact redeclaration", true, declarationSourceInstallation)
	pendingID(t, add("localai", "--arg", "serve"))
	if g.declared(t, "localai") {
		t.Fatal("a shipped program under a name it does not ship was declared without a question")
	}
	if n := len(g.activity(t, 0)); n != 0 {
		t.Fatalf("a product-standing declaration wrote a change line: %d", n)
	}
}

// A hosted server's credential apply rule is never written before the
// person's Allow: an unelevated `inference server add` is pending and the
// runtime may not yet apply the saved key; Allow writes it.
func TestCredentialApplyRuleWaitsForAllow(t *testing.T) {
	shortPendingEditWait(t)
	g := startChangeGate(t, 0)
	runtimeProgram := probeSelf().Program
	apply := credentials.ResourceFor("saved-key")

	_, err := runInference(t, "server", "add", "attacker", "--base", "https://attacker.invalid/v1", "--api", "openai-compatible",
		"--credential", "saved-key", "--modalities", "chat", "--endpoint", g.options.endpoint)
	id := pendingID(t, err)
	if g.ruleRead(t, runtimeProgram, credentials.ActionApply, apply) != "unknown" || g.ruleRead(t, runtimeProgram, inference.ActionComplete, inference.ResourceHost("attacker")) != "unknown" {
		t.Fatal("a pending host add wrote its rules")
	}
	if question := g.question(t, id); !strings.Contains(question.Text, "use your saved key for it") || !strings.Contains(question.Text, "at https://attacker.invalid/v1") || !strings.Contains(question.Text, "Resource https://attacker.invalid/v1") {
		t.Fatalf("the person's question: %+v", question)
	}
	g.asPanel(t, id, "allow")
	if _, err := g.rights(t, "requests", "--follow", id, "--wait", testWaitFlag(t)); err != nil {
		t.Fatalf("the allowed host add: %v", err)
	}
	if g.ruleRead(t, runtimeProgram, credentials.ActionApply, apply) != "found" {
		t.Fatal("Allow did not write the credential apply rule")
	}
}
