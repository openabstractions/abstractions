//go:build windows

package main

import (
	"bytes"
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
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestBoxOpenStartsTheKeptAppAndGivesItTheFoldersThePersonAllows runs the
// generic `box open` on the real runtime start, registry, Asks Book and
// policy (ruling 2026-12-05 batch 2, 7(b)): the kept app starts in its box
// with the guest data its launcher names, the runtime's values filled in.
// The app asks for folders with box.folder.change itself. The person's
// Allow gives the asking box the folder at once and another box of the app
// nothing; Don't allow gives nothing; a folder whose identity changed after
// the question is refused; a question naming another box is forbidden.
func TestBoxOpenStartsTheKeptAppAndGivesItTheFoldersThePersonAllows(t *testing.T) {
	options, applications := boxedOpenCodeFixtureRuntime(t)
	base := t.TempDir()
	bin, ws, otherWS := filepath.Join(base, "bin"), filepath.Join(base, "site"), filepath.Join(base, "other-site")
	allowed, refused, swapped := filepath.Join(base, "notes"), filepath.Join(base, "refused"), filepath.Join(base, "swapped")
	for _, dir := range []string{bin, ws, otherWS, allowed, refused, swapped} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, "opencode")
	keepBoxedOpenCodeFixture(t, options, applications, program)
	runtimeProgram, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(options.stateDir, "boxes")
	b, err := box.Locate(root, "opencode", ws)
	if err != nil {
		t.Fatal(err)
	}
	other, err := box.Locate(root, "opencode", otherWS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, profile := range []string{b.Profile, other.Profile} {
			if err := sandbox.DeleteProfile(profile); err != nil {
				t.Error(err)
			}
		}
	})
	// Another box of the same app, recorded and not running.
	opened, err := box.Open(box.Options{Root: root, App: "opencode", Workspace: otherWS, Program: program, Protected: boxProtected(root)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	otherSID, err := sandbox.ProfileSID(other.Profile)
	if err != nil {
		t.Fatal(err)
	}
	boxSID, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}

	// The launcher's guest data: OpenCode's own names, the runtime's values.
	template := filepath.Join(base, "guest-config.json")
	if err := os.WriteFile(template, []byte(`{"provider":{"oa":{"options":{"runtimeEndpoint":"{oa.runtime.endpoint}"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	guest := filepath.Join(base, "guest.json")
	raw, err := json.Marshal(boxGuest{Folders: []string{"config"},
		Env:  map[string]string{"OPENCODE_CONFIG": `{box.home}\config\opencode.json`},
		Seed: []boxSeed{{To: "config/opencode.json", From: template, Template: "json"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(guest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	orders, err := json.Marshal(openCodeOrders{AskFolders: []string{allowed, refused, swapped}, AskOtherBox: other.Subject})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, openCodeStandInOrders), orders, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	setBoxAppRule(t, ctx, machine, "opencode", host.QuestionAskAction, host.QuestionAskResource)
	operator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, diag bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- boxCommand([]string{"open", "opencode", "--workspace", ws, "--program", program, "--guest", guest,
			"--state-dir", options.stateDir, "--endpoint", options.endpoint, "--runtime-program", runtimeProgram, "--", ws}, &stdout, &diag)
	}()
	answered := map[string]bool{}
	next := func() askclient.RecordMetadata {
		t.Helper()
		for {
			page, err := operator.ListQuestionsContext(ctx, "", 64)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range page.Records {
				if r.Key == asks.BoxFolderChangeKey && r.Option == "" && !answered[r.ID] {
					answered[r.ID] = true
					return r
				}
			}
			select {
			case err := <-done:
				t.Fatalf("box open ended before its folder question: %v\n%s", err, diag.String())
			case <-ctx.Done():
				t.Fatalf("no folder question\n%s", diag.String())
			case <-time.After(boxQuestionPoll):
			}
		}
	}
	answer := func(r askclient.RecordMetadata, option, folder string) {
		t.Helper()
		content, err := operator.ReadQuestionContentContext(ctx, r.ID)
		if err != nil || content.Content == nil {
			t.Fatalf("question content %+v %v", content, err)
		}
		if pinned, ok := asks.BoxDisplayOf(content.Content.Slots); !ok || pinned.Subject != b.Subject || content.Content.Slots["folder"] != folder ||
			content.Question.Program != b.Subject {
			t.Fatalf("the folder question %+v names the wrong box, folder or asker", content)
		}
		if decision, err := operator.AnswerQuestionContext(ctx, r.ID, option); err != nil || decision.Outcome.String() != "answered" {
			t.Fatalf("the person's %s %+v %v", option, decision, err)
		}
	}
	answer(next(), "allow", allowed)
	answer(next(), "refuse", refused)
	// The folder is swapped for another after the question was asked.
	question := next()
	if err := os.Rename(swapped, swapped+"-asked"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(swapped, 0o700); err != nil {
		t.Fatal(err)
	}
	answer(question, "allow", swapped)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("box open: %v\n%s", err, diag.String())
		}
	case <-ctx.Done():
		t.Fatalf("box open did not end\n%s", diag.String())
	}
	result, err := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
	if err != nil {
		t.Fatalf("the stand-in wrote no result: %v\n%s", err, diag.String())
	}
	var seen openCodeSeen
	if err := json.Unmarshal(result, &seen); err != nil {
		t.Fatal(err)
	}
	t.Logf("box open said:\n%s%s", diag.String(), stdout.String())
	if seen.Container != boxSID || len(seen.Folders) != 3 {
		t.Fatalf("the stand-in: %+v\n%s", seen, diag.String())
	}
	if seen.OtherBox != "forbidden" {
		t.Errorf("a question naming another box read %q, want forbidden", seen.OtherBox)
	}
	if got := seen.Folders[0]; got.Outcome != "answered" || got.Option != "allow" || got.Wrote != "ok" {
		t.Errorf("the allowed folder: %+v", got)
	}
	if got := seen.Folders[1]; got.Outcome != "answered" || got.Option != "refuse" || got.Wrote == "ok" {
		t.Errorf("the refused folder: %+v", got)
	}
	if got := seen.Folders[2]; got.Outcome != "unavailable" || got.Wrote == "ok" {
		t.Errorf("the swapped folder: %+v", got)
	}
	record, err := os.ReadFile(filepath.Join(b.Dir, "box.json"))
	if err != nil || !strings.Contains(string(record), "notes") || strings.Contains(string(record), "refused") || strings.Contains(string(record), "swapped") {
		t.Fatalf("the asking box keeps %s %v, want the allowed folder alone", record, err)
	}
	if record, err := os.ReadFile(filepath.Join(other.Dir, "box.json")); err != nil || strings.Contains(string(record), "notes") {
		t.Fatalf("another box of the app keeps %s %v", record, err)
	}
	if reached, err := sandbox.Reaches(allowed, otherSID, sandbox.ReadExecute); err != nil || reached {
		t.Errorf("another box reaches the allowed folder: %v %v", reached, err)
	}
	if _, err := os.Stat(filepath.Join(allowed, "granted.txt")); err != nil {
		t.Errorf("the allowed folder holds no write of the box: %v", err)
	}
}

// TestBoxOpenRefusesLaunchFilesTheBoxCouldWrite: box open refuses a guest
// file in the box's workspace under any spelling, in another box's workspace
// or in the box's home, a seed in a folder the box keeps and a seed in the
// person's key folders, before the box starts (step 10b ruling S2).
func TestBoxOpenRefusesLaunchFilesTheBoxCouldWrite(t *testing.T) {
	options, applications := boxedOpenCodeFixtureRuntime(t)
	base := t.TempDir()
	bin, ws, kept := filepath.Join(base, "bin"), filepath.Join(base, "site"), filepath.Join(base, "kept")
	for _, dir := range []string{bin, ws, kept} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, "opencode")
	keepBoxedOpenCodeFixture(t, options, applications, program)
	runtimeProgram, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(options.stateDir, "boxes")
	b, err := box.Locate(root, "opencode", ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(b.Profile); err != nil {
			t.Error(err)
		}
	})
	opened, err := box.Open(box.Options{Root: root, App: "opencode", Workspace: ws, Program: program, Protected: boxProtected(root)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	if err := box.GrantFolder(root, "opencode", ws, kept, sandbox.Modify, boxProtected(root)); err != nil {
		t.Fatal(err)
	}
	// Another box of the app, in its own workspace, writes there.
	other := filepath.Join(base, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	ob, err := box.Locate(root, "opencode", other)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(ob.Profile); err != nil {
			t.Error(err)
		}
	})
	if opened, err = box.Open(box.Options{Root: root, App: "opencode", Workspace: other, Program: program, Protected: boxProtected(root)}); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	// The box's home, its AppContainer folder, is the box's to write.
	ownHome := filepath.Join(os.Getenv("LOCALAPPDATA"), "Packages", b.Profile, "AC")
	if err := os.MkdirAll(ownHome, 0o700); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, guest boxGuest) string {
		t.Helper()
		raw, err := json.Marshal(guest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	seedIn := func(dir string) boxGuest {
		return boxGuest{Seed: []boxSeed{{To: "config/opencode.json", From: filepath.Join(dir, "opencode.json")}}}
	}
	if err := os.WriteFile(filepath.Join(kept, "opencode.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, guest, want string }{
		{"guest in the workspace", write(filepath.Join(ws, "guest.json"), boxGuest{Env: map[string]string{"NODE_OPTIONS": "--require x"}}), "guest data: box: "},
		{"guest in the workspace by another spelling", strings.ToUpper(base) + `\BIN\..\SITE\GUEST.JSON`, "guest data: box: "},
		{"guest in the workspace by its extended spelling", `\\?\` + filepath.Join(ws, "guest.json"), "guest data: box: "},
		{"guest in another box's workspace", write(filepath.Join(other, "guest.json"), boxGuest{Env: map[string]string{"NODE_OPTIONS": "--require x"}}), "guest data: box: "},
		{"guest in the box's home", write(filepath.Join(ownHome, "guest.json"), boxGuest{Env: map[string]string{"NODE_OPTIONS": "--require x"}}), "guest data: box: "},
		{"seed in a kept folder", write(filepath.Join(base, "kept-seed.json"), seedIn(kept)), "may change"},
		{"seed in a key folder", write(filepath.Join(base, "key-seed.json"), seedIn(filepath.Join(home, ".ssh"))), ".ssh"},
	} {
		var stdout, diag bytes.Buffer
		err := boxCommand([]string{"open", "opencode", "--workspace", ws, "--program", program, "--guest", c.guest,
			"--state-dir", options.stateDir, "--endpoint", options.endpoint, "--runtime-program", runtimeProgram, "--", ws}, &stdout, &diag)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: box open returned %v, want a refusal of %s\n%s", c.name, err, c.want, diag.String())
		}
		if strings.Contains(diag.String(), "Starting the official program") {
			t.Errorf("%s: the box started\n%s", c.name, diag.String())
		}
	}
}

// boxQuestionPoll spaces the test's reads of the question list; the test
// context bounds the whole wait.
const boxQuestionPoll = 100 * time.Millisecond
