//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

func TestOpenCodeRunsInItsWorkspaceBoxAndGetsASecondFolderLive(t *testing.T) {
	// The runtime trusts the box declaration as a developer machine's build
	// in an administrator-owned install folder: this test binary, which is
	// the runtime and the launcher, counts its own folders as that.
	developerMachineForTest(t)
	// The installer script is private input: a published checkout ends here,
	// before the runtime starts.
	privateInput(t, "..", "adopters", "opencode", "official-install.js")
	options, applications := boxedOpenCodeFixtureRuntime(t)
	base := t.TempDir()
	// OpenCode's program lies under the account's local application data,
	// where its box declaration pins it.
	localData := filepath.Join(base, "local")
	t.Setenv("LOCALAPPDATA", localData)
	bin, plugin, ws, second, other, keys := filepath.Join(localData, "Programs", "OpenCode"), filepath.Join(base, "plugin"), filepath.Join(base, "site"),
		filepath.Join(base, "notes"), filepath.Join(base, "other-project"), filepath.Join(base, "home", ".ssh")
	for _, dir := range []string{bin, plugin, ws, second, other, keys} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		filepath.Join(plugin, "package.json"): `{"name":"@openabstractions/opencode","exports":{"./server":"./plugin.js"}}`,
		filepath.Join(plugin, "index.js"):     "provider fixture",
		filepath.Join(plugin, "plugin.js"):    "plugin fixture",
		filepath.Join(other, "secret.txt"):    "another project",
		filepath.Join(keys, "id_ed25519"):     "a key",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(base, "opencode.json")
	if err := os.WriteFile(config, []byte(`{"provider":{"oa":{"npm":"@openabstractions/opencode"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	program := copyTestBinaryTo(t, bin, "opencode")
	keepDeclaredOpenCodeFixture(t, options, applications, program, "Programs/OpenCode/opencode.exe")
	runtimeProgram, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(options.stateDir, "boxes")
	b, err := box.Locate(root, "opencode", ws)
	if err != nil {
		t.Fatal(err)
	}
	boxSID, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(b.Profile); err != nil {
			t.Error(err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	// A box receives no account default (RIGHTS-B1): the stand-in's identity
	// question is decided on the app's box rule.
	setBoxAppRule(t, ctx, machine, "opencode", host.QuestionAskAction, host.QuestionAskResource)
	operator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	finish := func(done <-chan error, diag func() string) openCodeSeen {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("box open: %v\n%s", err, diag())
			}
		case <-ctx.Done():
			t.Fatalf("box open did not end\n%s", diag())
		}
		raw, err := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
		if err != nil {
			t.Fatalf("the stand-in wrote no result: %v\n%s", err, diag())
		}
		var seen openCodeSeen
		if err := json.Unmarshal(raw, &seen); err != nil {
			t.Fatal(err)
		}
		return seen
	}

	// 1. The first launch: the person answers the box's folder question as
	// the operator while OpenCode waits.
	var stdout, diag bytes.Buffer
	orders := openCodeOrders{Read: []string{filepath.Join(other, "secret.txt"), filepath.Join(keys, "id_ed25519")}, AskFolders: []string{second}}
	run := func(orders openCodeOrders) <-chan error {
		raw, err := json.Marshal(orders)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, openCodeStandInOrders), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		//unchecked: an earlier run's result may be absent
		os.Remove(filepath.Join(ws, openCodeStandInResult))
		stdout.Reset()
		diag.Reset()
		guest := openCodeGuestData(t, plugin, config)
		done := make(chan error, 1)
		go func() {
			done <- openCodeBoxOpen(options, runtimeProgram, ws, program, plugin, guest, &stdout, &diag)
		}()
		return done
	}
	done := run(orders)
	var question askclient.RecordMetadata
	for question.ID == "" {
		select {
		case err := <-done:
			t.Fatalf("box open ended before its folder question: %v\n%s", err, diag.String())
		case <-ctx.Done():
			t.Fatalf("no folder question\n%s", diag.String())
		case <-time.After(200 * time.Millisecond):
		}
		page, err := operator.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			if r.Key == asks.BoxFolderChangeKey && r.Option == "" {
				if question.ID != "" {
					t.Fatalf("two folder questions: %+v %+v", question, r)
				}
				question = r
			}
		}
	}
	content, err := operator.ReadQuestionContentContext(ctx, question.ID)
	if err != nil || content.Content == nil {
		t.Fatalf("question content %+v %v", content, err)
	}
	if pinned, ok := asks.BoxDisplayOf(content.Content.Slots); !ok || pinned.Subject != b.Subject || pinned.Name() != "OpenCode in site" && pinned.Name() != "opencode in site" ||
		content.Content.Slots["folder"] != identity.CanonicalProgramPath(second) || content.Question.Program != b.Subject {
		t.Fatalf("the folder question %+v names the wrong box, folder or asker", content)
	}
	if decision, err := operator.AnswerQuestionContext(ctx, question.ID, "allow"); err != nil || decision.Outcome.String() != "answered" {
		t.Fatalf("the person's Allow %+v %v", decision, err)
	}
	seen := finish(done, diag.String)
	t.Logf("the first launch said:\n%s%s", diag.String(), stdout.String())
	if len(seen.Errors) != 0 {
		t.Fatalf("the stand-in: %+v\n%s", seen, diag.String())
	}
	if seen.Container != boxSID || seen.Box != "opencode/"+b.WorkspaceID {
		t.Errorf("the kernel reports the stand-in as %s %s, want the box %s %s", seen.Container, seen.Box, boxSID, b.Subject)
	}
	if asker, err := operator.ReadQuestionAskerContext(ctx, seen.AskID); err != nil || asker.Program != b.Subject {
		t.Errorf("the runtime recorded the stand-in as %+v (%v), want %s", asker.Program, err, b.Subject)
	}
	if seen.WroteWorkspace != "ok" {
		t.Errorf("the workspace write: %s", seen.WroteWorkspace)
	}
	for path, got := range seen.Reads {
		if got == "ok" {
			t.Errorf("the box read %s", path)
		}
	}
	if len(seen.Folders) != 1 || seen.Folders[0].Outcome != "answered" || seen.Folders[0].Option != "allow" || seen.Folders[0].Wrote != "ok" {
		t.Fatalf("the second folder: %+v", seen.Folders)
	}
	if data, err := os.ReadFile(filepath.Join(second, "granted.txt")); err != nil || string(data) != "boxed" {
		t.Fatalf("the live grant's write %q %v", data, err)
	}
	for _, folder := range []string{ws, second} {
		if holders, err := sandbox.Holders(folder, boxSID); err != nil || len(holders) != 0 {
			t.Errorf("%s keeps the box's entries after OpenCode ended: %v %v", folder, holders, err)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(b.Dir, "box.json")); err != nil || !strings.Contains(string(raw), "notes") {
		t.Fatalf("the box does not keep the second folder: %s %v", raw, err)
	}

	// 2. The person removes the folder; the next launch cannot write there.
	var removed, removeDiag bytes.Buffer
	if err := boxCommand([]string{"remove", "opencode", second, "--workspace", ws, "--state-dir", options.stateDir}, &removed, &removeDiag); err != nil {
		t.Fatalf("box remove: %v\n%s", err, removeDiag.String())
	}
	done = run(openCodeOrders{Second: second, WriteSecond: true})
	after := finish(done, diag.String)
	if len(after.Errors) != 0 || after.WroteWorkspace != "ok" || after.WroteSecond == "ok" {
		t.Fatalf("after box remove: %+v\n%s", after, diag.String())
	}
	if pending, err := operator.ListQuestionsContext(ctx, "", 64); err == nil {
		for _, r := range pending.Records {
			if r.Key == asks.BoxFolderChangeKey && r.ID != question.ID {
				t.Errorf("the second launch asked %+v", r)
			}
		}
	}
}
