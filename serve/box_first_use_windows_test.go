//go:build windows

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	modelclient "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The first-use probe is this test binary run in a box, or outside one: it
// resolves one model reference on the "hf" registry and writes the outcome.
const (
	boxFirstUseEndpoint = "OA_BOX_FIRST_USE_ENDPOINT"
	boxFirstUseOut      = "OA_BOX_FIRST_USE_OUT"
	// boxFirstUseAsk, when set, names the box the probe asks the folder
	// question about instead of resolving a model.
	boxFirstUseAsk = "OA_BOX_FIRST_USE_ASK"
	// boxFirstUseRegistry names the registry the probe resolves on.
	boxFirstUseRegistry = "OA_BOX_FIRST_USE_REGISTRY"
)

func init() {
	if endpoint := os.Getenv(boxFirstUseEndpoint); endpoint != "" {
		os.Exit(boxFirstUseProbe(endpoint))
	}
}

func boxFirstUseProbe(endpoint string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	// "-" only runs: the box has then run once in its workspace.
	if endpoint == "-" {
		return writeBoxFirstUse("ran")
	}
	if subject := os.Getenv(boxFirstUseAsk); subject != "" {
		outcome := ""
		app, err := client.New(endpoint).ResolveAsksApplication(ctx, client.Requirements{Scope: client.ScopeLocal})
		if err == nil {
			var asked asksapi.QuestionObservation
			asked, err = app.AskContext(ctx, asksapi.ApplicationQuestion{RequestKey: "box-folder", Key: asks.BoxFolderChangeKey,
				Slots: map[string]string{"box": subject, "folder": filepath.Dir(os.Getenv(boxFirstUseOut))}})
			outcome = asked.Outcome.String()
		}
		if err != nil {
			outcome = "error: " + err.Error()
		}
		return writeBoxFirstUse(outcome)
	}
	outcome := ""
	lookup, err := client.New(endpoint).ResolveModelResolver(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err == nil {
		var r modelclient.LookupResult
		ref := modelclient.Ref{Registry: os.Getenv(boxFirstUseRegistry), Repo: "org/model", Revision: "not/a/revision"}
		if r, err = lookup.WithContext(ctx).Resolve(ref); err == nil {
			outcome = r.Outcome.String()
		}
	}
	if err != nil {
		outcome = "error: " + err.Error()
	}
	return writeBoxFirstUse(outcome)
}

func writeBoxFirstUse(outcome string) int {
	if os.WriteFile(os.Getenv(boxFirstUseOut), []byte(outcome), 0o600) != nil {
		return 4
	}
	return 0
}

// TestABoxIsAFirstUseTargetThePersonAnswers runs one image in three boxes of
// one app and outside every box against a real runtime. The first box's
// refused lookup admits one first-use question about box:<app>, shown as
// "<app> in ws-a" and pinned with the box's workspace; an enrolled answerer
// is neither offered it nor can answer it; the person's Allow writes the
// permit for box:<app>. The second box is then permitted with no new
// question, and a box rule's deny on the third overrides the app's permit.
// The person's Never on the second box's question denies every box of the
// app. The image outside a box is still asked about itself (asks ASK-B1,
// ASK-R2, rights RIGHTS-B1).
func TestABoxIsAFirstUseTargetThePersonAnswers(t *testing.T) {
	const app = "box-asks"
	options := gatedRuntime(t)
	base := t.TempDir()
	bin, wsA, wsB, wsC, outside := filepath.Join(base, "bin"), filepath.Join(base, "ws-a"), filepath.Join(base, "ws-b"), filepath.Join(base, "ws-c"), filepath.Join(base, "outside")
	for _, dir := range []string{bin, wsA, wsB, wsC, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, app)
	root := filepath.Join(options.stateDir, "boxes")
	boxes := map[string]box.Box{}
	for _, ws := range []string{wsA, wsB, wsC} {
		b, err := box.Locate(root, app, ws)
		if err != nil {
			t.Fatal(err)
		}
		boxes[ws] = b
		t.Cleanup(func() {
			if err := sandbox.DeleteProfile(b.Profile); err != nil {
				t.Error(err)
			}
		})
	}
	runOn := func(workspace, endpoint, registry string) string {
		t.Helper()
		out := filepath.Join(workspace, "first-use.txt")
		// The run passes the variables into the box. They are removed after
		// it, and helpers this test starts later run as themselves.
		for name, value := range map[string]string{boxFirstUseEndpoint: endpoint, boxFirstUseOut: out, boxFirstUseRegistry: registry} {
			if err := os.Setenv(name, value); err != nil {
				t.Fatal(err)
			}
			defer os.Unsetenv(name)
		}
		var stdout, diag bytes.Buffer
		args := []string{app, workspace, "--program", program, "--state-dir", options.stateDir, "--env", boxFirstUseEndpoint, "--env", boxFirstUseOut, "--env", boxFirstUseRegistry}
		if err := runCommand(args, &stdout, &diag); err != nil {
			t.Fatalf("run in %s: %v\n%s", workspace, err, diag.String())
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("the boxed probe wrote nothing: %v\n%s", err, diag.String())
		}
		return string(data)
	}
	runIn := func(workspace, endpoint string) string { t.Helper(); return runOn(workspace, endpoint, "hf") }
	resolve := func(workspace string) string { t.Helper(); return runIn(workspace, options.endpoint) }
	// The test's deadline bounds its calls: the boxed runs between them
	// share no fixed window, and under load they take longer.
	ctx := t.Context()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	asksOperator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	appSubject := rightsclient.Subject{Account: probeSelf().Account, Program: "box:" + app}

	// 1. Box A's refused lookup admits one question about every box of the app.
	// Box A's record under the box root names its workspace; OA writes it
	// when it keeps a folder the person gives the box after its first run.
	if got := runIn(wsA, "-"); got != "ran" {
		t.Fatalf("box A's first run: %s", got)
	}
	notes := filepath.Join(base, "notes")
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	var granted, grantDiag bytes.Buffer
	if err := boxCommand([]string{"grant", app, notes, "--workspace", wsA, "--read", "--state-dir", options.stateDir}, &granted, &grantDiag); err != nil {
		t.Fatalf("box grant: %v\n%s", err, grantDiag.String())
	}
	if got := resolve(wsA); got != "forbidden" {
		t.Fatalf("box A's first lookup: %s", got)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 || pending[0].About != appSubject.Program || pending[0].Asker != app+" in ws-a" {
		t.Fatalf("pending after box A %+v, want one question about %s shown as %q", pending, appSubject.Program, app+" in ws-a")
	}
	question := pending[0]
	content, err := asksOperator.ReadQuestionContentContext(ctx, question.ID)
	if err != nil || content.Content == nil {
		t.Fatalf("question content %+v %v", content, err)
	}
	pinned, ok := asks.BoxDisplayOf(content.Content.Slots)
	if !ok || pinned.Subject != boxes[wsA].Subject || pinned.App != app || pinned.Folder != "ws-a" || pinned.Workspace != boxes[wsA].Workspace || pinned.Name() != question.Asker {
		t.Fatalf("pinned box display %+v (%v), want box A %s in %s", pinned, ok, boxes[wsA].Subject, boxes[wsA].Workspace)
	}
	if permission := content.Question.Details.Permission; permission == nil || permission.Targets[0].Program != appSubject.Program || permission.Targets[0].Action != host.ModelLookupAction {
		t.Fatalf("the question's target %+v, want %s", content.Question.Details.Permission, appSubject.Program)
	}

	// 2. An enrolled answerer is neither offered the question nor answers it.
	answerer := copyTestBinary(t, "oa-assistant")
	policy, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	enroll := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: answerer}, Action: asks.AnswerAction, Resource: rights.MetaScopeApps, Permit: true}
	if set, err := operator.SetRuleForContext(ctx, policy.Revision, enroll, 0, "Let the assistant answer OpenAbstractions questions for you"); err != nil || set.Outcome.String() != "applied" {
		t.Fatalf("enrolling the answerer %+v %v", set, err)
	}
	if page := respondAs(t, answerer, options, "list"); page.Outcome != "page" || listsQuestion(page, question.ID) {
		t.Fatalf("an enrolled answerer was offered the box's question %+v", page)
	}
	if out := respondAs(t, answerer, options, "answer", question.ID, "allow"); out.Outcome != "forbidden" || out.Effect == "applied" {
		t.Fatalf("an enrolled answerer answered the box's question %+v", out)
	}

	// 3. The person's Allow writes the permit for every box of the app.
	allowed := answerFirstUse(t, options, question.ID, "allow")
	if allowed.Edit == nil || allowed.Edit.Outcome.String() != "applied" {
		t.Fatalf("the person's allow %+v", allowed)
	}
	if rule, err := operator.ReadRuleContext(ctx, appSubject, host.ModelLookupAction, "hf"); err != nil || rule.Outcome.String() != "found" || rule.Record == nil || !rule.Record.Rule.Permit {
		t.Fatalf("the permit for %s %+v %v", appSubject.Program, rule, err)
	}

	// 4. Box B, the same app in another workspace, is permitted and asks nothing.
	if got := resolve(wsB); got == "forbidden" || strings.HasPrefix(got, "error") {
		t.Fatalf("box B after the app's allow: %s", got)
	}
	if again := pendingFirstUse(t, options); len(again) != 0 {
		t.Fatalf("box B raised a question %+v", again)
	}

	// 5. A box rule's deny on box C overrides the app's permit (RIGHTS-B1).
	policy, err = operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	deny := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: boxes[wsC].Subject}, Action: host.ModelLookupAction, Resource: "hf"}
	if set, err := operator.SetRuleContext(ctx, policy.Revision, deny); err != nil || set.Outcome.String() != "applied" {
		t.Fatalf("box C's deny %+v %v", set, err)
	}
	if got := resolve(wsC); got != "forbidden" {
		t.Fatalf("box C under its own deny: %s", got)
	}
	if again := pendingFirstUse(t, options); len(again) != 0 {
		t.Fatalf("box C's deny raised a question %+v", again)
	}

	// 6. Never on box B's question about another registry denies it for every
	// box of the app (RIGHTS-B1). Box B's first start recorded its workspace,
	// so its question shows the box by its folder.
	const other = "unconfigured-test-registry"
	if got := runOn(wsB, options.endpoint, other); got != "forbidden" {
		t.Fatalf("box B's first lookup on %s: %s", other, got)
	}
	second := pendingFirstUse(t, options)
	if len(second) != 1 || second[0].About != appSubject.Program || second[0].Asker != app+" in ws-b" {
		t.Fatalf("pending after box B's lookup on %s %+v", other, second)
	}
	answerFirstUse(t, options, second[0].ID, "never")
	if rule, err := operator.ReadRuleContext(ctx, appSubject, host.ModelLookupAction, other); err != nil || rule.Outcome.String() != "found" || rule.Record == nil || rule.Record.Rule.Permit {
		t.Fatalf("never's deny for %s %+v %v", appSubject.Program, rule, err)
	}
	if got := runOn(wsA, options.endpoint, other); got != "forbidden" {
		t.Fatalf("box A under the app's deny: %s", got)
	}
	if again := pendingFirstUse(t, options); len(again) != 0 {
		t.Fatalf("the app's deny raised a question %+v", again)
	}

	// 7. The image outside every box holds nothing of the boxes' permit, and
	// its own permission question also stays with the person.
	out := filepath.Join(outside, "first-use.txt")
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), boxFirstUseEndpoint+"="+options.endpoint, boxFirstUseOut+"="+out, boxFirstUseRegistry+"=hf")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unboxed probe: %v\n%s", err, output)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "forbidden" {
		t.Fatalf("the image outside a box: %q %v", data, err)
	}
	unboxed := pendingFirstUse(t, options)
	if len(unboxed) != 1 || !oasetup.SamePrograms(unboxed[0].About, program) {
		t.Fatalf("pending after the unboxed image %+v, want one about %s", unboxed, program)
	}
	if page := respondAs(t, answerer, options, "list"); page.Outcome != "page" || listsQuestion(page, unboxed[0].ID) {
		t.Fatalf("the enrolled answerer was offered the image's permission question %+v", page)
	}
}

// TestOnlyOAsLauncherAsksAboutARecordedBox admits the folder question about
// a box from the runtime's own program, OA's launcher, and from the box for
// itself (ruling 2026-12-05 batch 2, 7(b)), and only for a box recorded
// under the box root. The record pins the box's display; another program and
// an unrecorded box are refused (asks ASK-B1).
func TestOnlyOAsLauncherAsksAboutARecordedBox(t *testing.T) {
	const app = "box-asks"
	options := gatedRuntime(t)
	base := t.TempDir()
	bin, wsA, notes, other := filepath.Join(base, "bin"), filepath.Join(base, "ws-a"), filepath.Join(base, "notes"), filepath.Join(base, "other")
	for _, dir := range []string{bin, wsA, notes, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, app)
	boxA, err := box.Locate(filepath.Join(options.stateDir, "boxes"), app, wsA)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(boxA.Profile); err != nil {
			t.Error(err)
		}
	})
	run := func(workspace string, env map[string]string) string {
		t.Helper()
		out := filepath.Join(workspace, "first-use.txt")
		env[boxFirstUseOut] = out
		args := []string{app, workspace, "--program", program, "--state-dir", options.stateDir}
		for name, value := range env {
			if err := os.Setenv(name, value); err != nil {
				t.Fatal(err)
			}
			defer os.Unsetenv(name)
			args = append(args, "--env", name)
		}
		var stdout, diag bytes.Buffer
		if err := runCommand(args, &stdout, &diag); err != nil {
			t.Fatalf("run in %s: %v\n%s", workspace, err, diag.String())
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("the boxed probe wrote nothing: %v\n%s", err, diag.String())
		}
		return string(data)
	}
	if got := run(wsA, map[string]string{boxFirstUseEndpoint: "-"}); got != "ran" {
		t.Fatalf("box A's first run: %s", got)
	}
	var granted, diag bytes.Buffer
	if err := boxCommand([]string{"grant", app, notes, "--workspace", wsA, "--read", "--state-dir", options.stateDir}, &granted, &diag); err != nil {
		t.Fatalf("box grant: %v\n%s", err, diag.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	launcher, err := machine.ResolveAsksApplication(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(key, subject string) asksapi.QuestionObservation {
		t.Helper()
		asked, err := launcher.AskContext(ctx, asksapi.ApplicationQuestion{RequestKey: key, Key: asks.BoxFolderChangeKey, Slots: map[string]string{"box": subject, "folder": other}})
		if err != nil {
			t.Fatal(err)
		}
		return asked
	}
	// 1. OA's launcher asks about box A, and the record pins its display.
	asked := ask("folder-a", boxA.Subject)
	if asked.Outcome.String() != "pending" || asked.Answer == nil {
		t.Fatalf("the launcher's folder question %+v", asked)
	}
	operator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	content, err := operator.ReadQuestionContentContext(ctx, asked.Answer.ID)
	if err != nil || content.Content == nil {
		t.Fatalf("question content %+v %v", content, err)
	}
	pinned, ok := asks.BoxDisplayOf(content.Content.Slots)
	if !ok || pinned.Subject != boxA.Subject || pinned.Name() != app+" in ws-a" || pinned.Workspace != boxA.Workspace || content.Content.Slots["folder"] != other {
		t.Fatalf("pinned display %+v (%v) in %+v", pinned, ok, content.Content.Slots)
	}
	if !asks.PersonOnly(asks.Record{Key: asks.BoxFolderChangeKey, Content: content.Content}) {
		t.Fatal("the folder question is not the person's alone")
	}
	// 2. A box no record names is never asked about.
	if unknown := ask("folder-unknown", "box:"+app+"/0123456789abcdef"); unknown.Outcome.String() != "forbidden" {
		t.Fatalf("a question about an unrecorded box %+v", unknown)
	}
	// 3. The box asks it for itself; another program cannot ask it.
	if got := run(wsA, map[string]string{boxFirstUseEndpoint: options.endpoint, boxFirstUseAsk: boxA.Subject}); got != "pending" {
		t.Fatalf("the box asking for its own folder read %s", got)
	}
	helper := copyTestBinary(t, "oa-other-launcher")
	out := filepath.Join(other, "first-use.txt")
	cmd := exec.Command(helper)
	cmd.Env = append(os.Environ(), boxFirstUseEndpoint+"="+options.endpoint, boxFirstUseOut+"="+out, boxFirstUseAsk+"="+boxA.Subject)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("other program: %v\n%s", err, output)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "forbidden" {
		t.Fatalf("another program asked about box A: %q %v", data, err)
	}
}
