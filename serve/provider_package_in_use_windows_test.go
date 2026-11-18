//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
)

// templateInUse is an engine template package installed where only machine
// owners write, on a runtime that serves it, with a chat that asks its model.
type templateInUse struct {
	root, program string
	endpoint      string
	chat          interface {
		Complete(context.Context, inferenceclient.Request) (inferenceclient.Reply, error)
	}
}

type templateTurn struct {
	reply inferenceclient.Reply
	err   error
}

const (
	// answerUnderWay is how long an answer runs before the replacement: ten
	// of the engine's words, one every 100 ms, while the answer asks for more.
	answerUnderWay = time.Second
	// inUsePoll is how often the test reads the runtime's state; each wait
	// ends with the test context.
	inUsePoll = 50 * time.Millisecond
)

func (u templateInUse) ask(ctx context.Context, max int64, history ...inferenceclient.Message) templateTurn {
	messages := append(history, inferenceclient.Message{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Answer."}}})
	reply, err := u.chat.Complete(ctx, inferenceclient.Request{Model: "engine-template", Options: &inferenceclient.Options{MaxOutput: max}, Messages: messages})
	return templateTurn{reply, err}
}

func (r templateTurn) words() string { return strings.TrimSpace(replyText(r.reply)) }

// installTemplateInUse packs the engine template with words as its model,
// installs it in the tools folder's engines folder, starts a runtime, and
// has it answer once. standing is the image check of the package's
// program; nil passes any file at the program's path.
func installTemplateInUse(t *testing.T, words string, standing func(program string) bool) templateInUse {
	t.Helper()
	return installTemplateInUseAs(t, words, standing, false)
}

// installTemplateInUseAs is installTemplateInUse; with signed, every
// program in the tools folder that standing accepts reads as signed by one
// maker, as the builds a person installs are.
func installTemplateInUseAs(t *testing.T, words string, standing func(program string) bool, signed bool) templateInUse {
	t.Helper()
	return installTemplate(t, templateInstall{words: words, standing: standing, signed: signed})
}

// templateInstall is how installTemplate packs and serves the template.
type templateInstall struct {
	words    string
	standing func(program string) bool
	signed   bool
	// repo is the checkout whose template and libraries are built; empty
	// is this one.
	repo string
	// models, when given, is the package's models.json.
	models []byte
	// providers is handed the runtime's providers once they are composed.
	providers func(*runtimeProviders)
}

// installTemplate is installTemplateInUseAs with the choices of in.
func installTemplate(t *testing.T, in templateInstall) templateInUse {
	t.Helper()
	words, standing, signed := in.words, in.standing, in.signed
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	t.Cleanup(statetest.ProtectTemp())
	// The tools folder sits in the running runtime's folder, as an installed
	// runtime's engines folder does, and stands in for a folder only
	// administrators write. Every program reads as unsigned, as a preview's
	// test builds do; standing, when given, fails the administrator-only
	// check for a file it rejects.
	tools, err := os.MkdirTemp(filepath.Dir(testProgram(t)), "oa-engine-in-use-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tools) })
	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.MkdirAll(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	savedMachine, savedUser, savedImage, savedOwned := standingInstallFolders, standingUserInstallFolder, standingPackageImage, oasetup.HeldImageMachineOwned
	savedPath, savedCheck, savedVerify := installationDeclarationPath, integrationMachineCheck, verifyRegistryHeldImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage, oasetup.HeldImageMachineOwned = savedMachine, savedUser, savedImage, savedOwned
		installationDeclarationPath, integrationMachineCheck, verifyRegistryHeldImage = savedPath, savedCheck, savedVerify
	})
	installationDeclarationPath = func() (string, error) { return declarations, nil }
	inTools := func(path string) bool {
		return strings.HasPrefix(strings.ToLower(filepath.Clean(path)), strings.ToLower(tools)+string(filepath.Separator))
	}
	verifyRegistryHeldImage = func(file *os.File, _ *identity.Options) (identity.Code, identity.Proof, error) {
		if signed && inTools(file.Name()) && (standing == nil || standing(file.Name())) {
			return continuityPublisher, identity.ProofBound, nil
		}
		return identity.Code{}, identity.ProofUnsigned, nil
	}
	integrationMachineCheck = func(program string) error {
		if inTools(program) && (standing == nil || standing(program)) {
			return nil
		}
		return os.ErrPermission
	}
	// The runtime's hold on the program lets the installer rename it there.
	oasetup.HeldImageMachineOwned = func(_ *os.File, path string) error {
		if inTools(path) {
			return nil
		}
		return os.ErrPermission
	}
	root := filepath.Join(tools, enginePackagesDir, "engine-template")
	packTemplateFrom(t, vcvars, in.repo, root, words, "", in.models)
	program := filepath.Join(root, "engine-template-provider.exe")
	standingInstallFolders = func() []string { return []string{tools} }
	standingUserInstallFolder = func() string { return "" }
	standingPackageImage = func(candidate string, protected bool) bool {
		return identity.SamePathName(candidate, program)
	}

	options, _ := isolatedRuntime(t)
	options.composedProviders = in.providers
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, program, "engine-template")
	self := testProgram(t)
	setCompleteRule(t, options.endpoint, identity.NormalizeSubjectProgram(self), "engine-template", true)
	chat, err := client.New(options.endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	u := templateInUse{root: root, program: program, endpoint: options.endpoint, chat: chat1{chat}}
	warm := startPastActivation(t, func() templateTurn { return u.ask(t.Context(), 4) }, func(r templateTurn) bool {
		return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
	})
	if warm.err != nil || warm.reply.Outcome != inferenceclient.ReplyOutcomeCompleted {
		t.Fatalf("the first answer: %v %s %q", warm.err, warm.reply.Outcome, warm.reply.Reason)
	}
	return u
}

// openAnswer starts an answer of max words and returns once it is being
// written.
func (u templateInUse) openAnswer(t *testing.T, max int64) <-chan templateTurn {
	t.Helper()
	open := make(chan templateTurn, 1)
	go func() { open <- u.ask(t.Context(), max) }()
	// The engine writes one word every 100 ms; the replacement comes while
	// the answer is still being written.
	select {
	case <-time.After(answerUnderWay):
	case r := <-open:
		t.Fatalf("the answer ended before the replacement: %v %s %q", r.err, r.reply.Outcome, replyText(r.reply))
	}
	return open
}

// replaceWith replaces the installed package's files with from's, the way
// the package's installer does: the running provider program moves to its
// aside name and the new files take their places. The engine runs from the
// provider's own copy of the build.
func (u templateInUse) replaceWith(t *testing.T, from string) {
	t.Helper()
	aside := u.program + ".aside-1"
	for i := 2; ; i++ {
		if _, err := os.Lstat(aside); err != nil {
			break
		}
		aside = fmt.Sprintf("%s.aside-%d", u.program, i)
	}
	if err := os.Rename(u.program, aside); err != nil {
		t.Fatalf("move the running provider aside: %v", err)
	}
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(u.root, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o755)
	})
	if err != nil {
		t.Fatalf("write the new package files: %v", err)
	}
}

// replaceRest writes from's files other than the provider program into the
// installed package root.
func (u templateInUse) replaceRest(t *testing.T, from string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() == "engine-template-provider.exe" {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(u.root, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o755)
	})
	if err != nil {
		t.Fatalf("write the new package files: %v", err)
	}
}

func (u templateInUse) readiness(t *testing.T) fwire.DeclarationReadiness {
	t.Helper()
	registry, err := client.New(u.endpoint).ResolveRegistry(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := registry.WithContext(t.Context()).Declarations()
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range list.Declarations {
		if state.Declaration.Name == "engine-template" {
			return state.Readiness
		}
	}
	return fwire.DeclarationReadinessIdle
}

// awaitReadiness returns once the package's declaration reads a readiness
// that done accepts.
func (u templateInUse) awaitReadiness(t *testing.T, done func(fwire.DeclarationReadiness) bool) {
	t.Helper()
	for !done(u.readiness(t)) {
		select {
		case <-t.Context().Done():
			t.Fatalf("the declaration stayed %s", u.readiness(t))
		case <-time.After(inUsePoll):
		}
	}
}

func awaitTurn(t *testing.T, open <-chan templateTurn, what string) templateTurn {
	t.Helper()
	select {
	case got := <-open:
		return got
	case <-t.Context().Done():
		t.Fatalf("%s never ended", what)
	}
	return templateTurn{}
}

// TestAnAnswerOpenWhileItsPackageIsReplacedFinishes installs the engine
// template's package root signed, opens a long answer, and replaces the provider
// program the way the package's installer does: the running program moves
// to its aside name and a new file takes its place. The open answer ends
// completed with every word.
func TestAnAnswerOpenWhileItsPackageIsReplacedFinishes(t *testing.T) {
	words := strings.TrimSpace(strings.Repeat("first ", 60))
	u := installTemplateInUseAs(t, words, nil, true)
	open := u.openAnswer(t, 200)
	if err := os.Rename(u.program, u.program+".aside-1"); err != nil {
		t.Fatalf("move the running provider aside: %v", err)
	}
	moved, err := os.ReadFile(u.program + ".aside-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.program, moved, 0o755); err != nil {
		t.Fatal(err)
	}
	got := awaitTurn(t, open, "the open answer")
	t.Logf("the open answer: %v %s %q, %d characters", got.err, got.reply.Outcome, got.reply.Reason, len(replyText(got.reply)))
	if got.err != nil || got.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || got.words() != words {
		t.Errorf("the answer open during the replacement ended %v %s %q with %q, want every word", got.err, got.reply.Outcome, got.reply.Reason, replyText(got.reply))
	}
}

// TestACallAfterAPackageUpdateIsAnsweredByTheNewProgram replaces an
// installed unsigned package in the administrator-only engines folder with
// a build whose model has other words while an answer is open. The update
// ends the old program: the open answer ends unavailable as host:replaced
// with the words it had written, and the next call, made at once, waits
// within its own time and is answered by the new program.
func TestACallAfterAPackageUpdateIsAnsweredByTheNewProgram(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	next := filepath.Join(t.TempDir(), "engine-template")
	second := strings.TrimSpace(strings.Repeat("second ", 5))
	packTemplateRootRelease(t, vcvars, next, second, "0.1.1")
	first := strings.TrimSpace(strings.Repeat("first ", 150))
	u := installTemplateInUse(t, first, nil)
	open := u.openAnswer(t, 400)
	u.replaceWith(t, next)

	got := u.ask(t.Context(), 50)
	if got.err != nil || got.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || got.words() != second {
		t.Errorf("the call after the update: %v %s %q with %q, want the new program's %q", got.err, got.reply.Outcome, got.reply.Reason, got.words(), second)
	}
	r := awaitTurn(t, open, "the open answer")
	if r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeUnavailable || r.reply.Reason != "host:replaced" ||
		r.words() == "" || !strings.HasPrefix(first, r.words()) {
		t.Errorf("the answer open during the update ended %v %s %q with %q, want unavailable host:replaced after its first words", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	}
}

// TestCallsWithoutAPauseAcrossAPackageUpdateAllEnd replaces an installed
// unsigned package while a caller asks one short question after another.
// A call that began before the installer moved the program may end as
// host:replaced; every call that began after it is answered by the new
// program.
func TestCallsWithoutAPauseAcrossAPackageUpdateAllEnd(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	next := filepath.Join(t.TempDir(), "engine-template")
	packTemplateRootRelease(t, vcvars, next, "second", "0.1.1")
	u := installTemplateInUse(t, "first", nil)
	type call struct {
		afterMove bool
		turn      templateTurn
	}
	var moved atomic.Bool
	calls := make(chan call, 1)
	stop := make(chan struct{})
	go func() {
		defer close(calls)
		for {
			select {
			case <-stop:
				return
			default:
			}
			after := moved.Load()
			calls <- call{afterMove: after, turn: u.ask(t.Context(), 4)}
		}
	}()
	first := <-calls
	if first.turn.err != nil || first.turn.words() != "first" {
		t.Fatalf("the call before the update: %v %s %q with %q", first.turn.err, first.turn.reply.Outcome, first.turn.reply.Reason, first.turn.words())
	}
	moved.Store(true)
	u.replaceWith(t, next)
	answeredByNew := 0
	for c := range calls {
		r := c.turn
		switch {
		case r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeCompleted && r.words() == "second":
			answeredByNew++
		case !c.afterMove && r.err == nil && (r.words() == "first" || r.reply.Reason == "host:replaced"):
		default:
			t.Errorf("a call begun %s the move ended %v %s %q with %q", map[bool]string{true: "after", false: "before"}[c.afterMove], r.err, r.reply.Outcome, r.reply.Reason, r.words())
		}
		if answeredByNew == 3 {
			close(stop)
			for range calls {
			}
			break
		}
	}
	if answeredByNew < 3 {
		t.Errorf("%d calls were answered by the new program, want 3", answeredByNew)
	}
}

// TestAPackageProgramThatStaysAwayEndsTheCallOnce moves an installed
// unsigned package's running program aside, as an installer does before it
// writes the new file, and writes nothing. Two calls each end at once as
// program:missing, and the runtime logs the replaced file at most once: a
// file state asks for one installation pass at most.
func TestAPackageProgramThatStaysAwayEndsTheCallOnce(t *testing.T) {
	u := installTemplateInUse(t, "first", nil)
	if err := os.Rename(u.program, u.program+".aside-1"); err != nil {
		t.Fatalf("move the running provider aside: %v", err)
	}
	for i := range 2 {
		r := u.ask(t.Context(), 4)
		if r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeNoHost || r.reply.Reason != "program:missing" {
			t.Errorf("call %d with the program away: %v %s %q with %q", i+1, r.err, r.reply.Outcome, r.reply.Reason, r.words())
		}
	}
	allowLogRead(t, u.endpoint, u.program)
	var logs, diagnostics strings.Builder
	if err := logsCommand([]string{"--endpoint", u.endpoint, "--timeout", "20s"}, &logs, &diagnostics); err != nil {
		t.Fatalf("logs: %v %s", err, diagnostics.String())
	}
	if n := strings.Count(logs.String(), "file was replaced; calls wait for the installation pass"); n > 1 {
		t.Errorf("the replaced file was logged %d times, want once at most", n)
	}
}

// TestAProgramFilledAfterAPassIsAnsweredByTheNextCall replaces an installed
// unsigned package's program the way an installer that creates the new file
// first and fills it later does. A call made while the file is empty ends
// within its time; once the file is filled and closed, the next call is
// answered by the new program.
func TestAProgramFilledAfterAPassIsAnsweredByTheNextCall(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	next := filepath.Join(t.TempDir(), "engine-template")
	packTemplateRootRelease(t, vcvars, next, "second", "0.1.1")
	u := installTemplateInUse(t, "first", nil)
	if err := os.Rename(u.program, u.program+".aside-1"); err != nil {
		t.Fatalf("move the running provider aside: %v", err)
	}
	empty, err := os.OpenFile(u.program, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	r := u.ask(t.Context(), 4)
	t.Logf("the call while the file is empty: %v %s %q with %q", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	if r.err == nil && r.words() == "second" {
		t.Errorf("an empty program file answered")
	}
	raw, err := os.ReadFile(filepath.Join(next, "engine-template-provider.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
	u.replaceRest(t, next)
	if r := u.ask(t.Context(), 4); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || r.words() != "second" {
		t.Errorf("the call after the file was filled: %v %s %q with %q, want the new program's words", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	}
}

// TestAPackageUpdateThatFailsItsCheckEndsTheProgramUntilRepaired replaces
// an installed signed package with a build whose program fails the image
// check: it reads unsigned and fails the administrator-only check. The open
// answer ends whole; the program then ends, and a new call is refused as
// program:changed. An installer that places the good program again brings
// the model back without a runtime restart, with its permits.
func TestAPackageUpdateThatFailsItsCheckEndsTheProgramUntilRepaired(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	next := filepath.Join(t.TempDir(), "engine-template")
	packTemplateRootWords(t, vcvars, next, "second")
	refused, err := os.ReadFile(filepath.Join(next, "engine-template-provider.exe"))
	if err != nil {
		t.Fatal(err)
	}
	first := strings.TrimSpace(strings.Repeat("first ", 60))
	u := installTemplateInUseAs(t, first, func(program string) bool {
		raw, err := os.ReadFile(program)
		return err == nil && !bytes.Equal(raw, refused)
	}, true)
	good := filepath.Join(t.TempDir(), "engine-template")
	if err := os.CopyFS(good, os.DirFS(u.root)); err != nil {
		t.Fatal(err)
	}
	open := u.openAnswer(t, 200)
	u.replaceWith(t, next)
	if r := awaitTurn(t, open, "the open answer"); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || r.words() != first {
		t.Errorf("the answer open during the update ended %v %s %q with %d characters, want every word", r.err, r.reply.Outcome, r.reply.Reason, len(r.words()))
	}
	u.awaitReadiness(t, func(r fwire.DeclarationReadiness) bool { return r != fwire.DeclarationReadinessReady })
	if r := u.ask(t.Context(), 4); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeNoHost || r.reply.Reason != "program:changed" {
		t.Errorf("the call after a refused update: %v %s %q with %q, want no_host program:changed", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	}
	u.replaceWith(t, good)
	u.awaitReadiness(t, func(r fwire.DeclarationReadiness) bool { return r != fwire.DeclarationReadinessDisabled })
	if r := u.ask(t.Context(), 4); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || !strings.HasPrefix(r.words(), "first") {
		t.Errorf("the call after the repair: %v %s %q with %q, want the good program's words", r.err, r.reply.Outcome, r.reply.Reason, r.words())
	}
}

// TestAPackageRemovedWhileAnAnswerIsOpenLeavesAfterIt removes an installed
// package the way its uninstaller does while an answer is open. The answer
// ends whole, and then the provider leaves the declarations.
func TestAPackageRemovedWhileAnAnswerIsOpenLeavesAfterIt(t *testing.T) {
	first := strings.TrimSpace(strings.Repeat("first ", 60))
	u := installTemplateInUse(t, first, nil)
	open := u.openAnswer(t, 200)
	empty := t.TempDir()
	u.replaceWith(t, empty)
	entries, err := os.ReadDir(u.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() && !strings.Contains(e.Name(), ".aside-") {
			if err := os.Remove(filepath.Join(u.root, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if r := awaitTurn(t, open, "the open answer"); r.err != nil || r.reply.Outcome != inferenceclient.ReplyOutcomeCompleted || r.words() != first {
		t.Errorf("the answer open during the removal ended %v %s %q with %d characters, want every word", r.err, r.reply.Outcome, r.reply.Reason, len(r.words()))
	}
	u.awaitDeclarationGone(t)
}

// awaitDeclarationGone returns once the registry no longer lists the
// package's declaration, following the registry's own change feed.
func (u templateInUse) awaitDeclarationGone(t *testing.T) {
	t.Helper()
	registry, err := client.New(u.endpoint).ResolveRegistry(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	cursor := ""
	for {
		wait := int64(0)
		if deadline, ok := t.Deadline(); ok {
			wait = time.Until(deadline).Milliseconds() / 2
		}
		page, err := registry.WithContext(t.Context()).Observe(cursor, wait)
		if err != nil {
			t.Fatalf("the declaration stayed listed: %v", err)
		}
		if !slices.ContainsFunc(page.Declarations, func(state fwire.DeclarationState) bool { return state.Declaration.Name == "engine-template" }) {
			return
		}
		if page.Cursor == cursor {
			t.Fatal("the declaration stayed listed")
		}
		cursor = page.Cursor
	}
}

// TestAPackageRemovedWhileIdleLeaves removes an installed package the way
// its uninstaller does while no answer is open, once leaving the running
// program's aside file in the package root and once removing every file.
// The declaration leaves the registry either way, without a restart.
func TestAPackageRemovedWhileIdleLeaves(t *testing.T) {
	for _, keepAside := range []bool{true, false} {
		t.Run(map[bool]string{true: "aside file left", false: "every file removed"}[keepAside], func(t *testing.T) {
			u := installTemplateInUse(t, "first", nil)
			u.replaceWith(t, t.TempDir())
			entries, err := os.ReadDir(u.root)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.IsDir() || keepAside && strings.Contains(e.Name(), ".aside-") {
					continue
				}
				if err := os.Remove(filepath.Join(u.root, e.Name())); err != nil {
					t.Logf("remove %s: %v", e.Name(), err)
				}
			}
			u.awaitDeclarationGone(t)
		})
	}
}
