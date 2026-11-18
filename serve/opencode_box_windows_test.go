//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

// The OpenCode stand-in is this test binary copied as opencode.exe and
// started by OA's OpenCode launcher in its box. The box passes it only its
// own environment, so it reads what to do from openCodeStandInOrders in the
// workspace and writes what it saw to openCodeStandInResult there.
const (
	openCodeStandInOrders = "oc-standin-orders.json"
	openCodeStandInResult = "oc-standin-result.json"
)

func init() {
	if os.Getenv("OPENCODE_CONFIG") != "" && strings.EqualFold(filepath.Base(os.Args[0]), "opencode.exe") {
		os.Exit(openCodeStandIn())
	}
}

// openCodeStandInOrders is what the test asks the stand-in to do.
type openCodeOrders struct {
	// Read names files outside the box's grants the stand-in reads.
	Read []string
	// Second is the folder the stand-in asks the launcher for, through the
	// plugin's SessionProject leaf, and then writes in. Empty asks nothing.
	Second string
	// WriteSecond writes in Second without asking for it.
	WriteSecond bool
	// Messages, when set, has the stand-in message Claude through the
	// launcher's SessionMessages leaf as the plugin does and wait for an
	// answer (openCodeStandInMessages).
	Messages *openCodeMessageOrders
	// AskFolders are folders the stand-in asks for itself, one after the
	// other, with the Asks question box.folder.change, writing in each the
	// answer allows.
	AskFolders []string
	// AskOtherBox is another box's subject the stand-in names in one
	// box.folder.change question.
	AskOtherBox string
}

// openCodeFolderSeen is what the stand-in read of one folder it asked for.
type openCodeFolderSeen struct {
	Outcome, Option, Wrote string
}

// openCodeSeen is what the stand-in saw inside its box.
type openCodeSeen struct {
	Container, Box     string
	AskID, Ask         string
	WroteWorkspace     string
	Reads              map[string]string
	Receipt            string
	ReceiptMessage     string
	WroteSecond        string
	SecondBeforeAnswer string
	ProjectCalls       int
	Messages           openCodeMessagesSeen
	Folders            []openCodeFolderSeen
	OtherBox           string
	Errors             []string
}

func openCodeStandIn() int {
	var seen openCodeSeen
	fail := func(what string, err error) { seen.Errors = append(seen.Errors, what+": "+err.Error()) }
	outcome := func(err error) string {
		if err == nil {
			return "ok"
		}
		return "refused: " + err.Error()
	}
	defer func() {
		data, _ := json.Marshal(seen)
		//unchecked: the test reads no result and fails
		os.WriteFile(openCodeStandInResult, data, 0o600)
	}()
	var orders openCodeOrders
	if raw, err := os.ReadFile(openCodeStandInOrders); err != nil || json.Unmarshal(raw, &orders) != nil {
		fail("orders", errors.Join(errors.New("unreadable"), err))
		return 0
	}
	// Its identity as the kernel proves it.
	if self, err := identity.Self(); err != nil {
		fail("self", err)
	} else {
		seen.Container, seen.Box = self.Container.ID, self.Container.Box
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Its identity as the runtime sees it: the asker of one question, which
	// the test reads back through the operator. The runtime endpoint is the
	// one the launcher wrote into the generated config.
	var config struct {
		Provider map[string]struct {
			Options struct {
				RuntimeEndpoint string `json:"runtimeEndpoint"`
			} `json:"options"`
		} `json:"provider"`
	}
	if raw, err := os.ReadFile(os.Getenv("OPENCODE_CONFIG")); err != nil || json.Unmarshal(raw, &config) != nil {
		fail("config", errors.Join(errors.New("unreadable"), err))
	} else if app, err := client.New(config.Provider["oa"].Options.RuntimeEndpoint).ResolveAsksApplication(ctx, local); err != nil {
		fail("resolve asks", err)
	} else if asked, err := app.AskContext(ctx, askclient.ApplicationQuestion{RequestKey: "oc-standin", Key: "download.reach", Slots: map[string]string{"host": "example.com"}}); err != nil {
		fail("ask", err)
	} else {
		seen.Ask = asked.Outcome.String()
		if asked.Answer != nil {
			seen.AskID = asked.Answer.ID
		}
		openCodeStandInFolders(ctx, app, orders, &seen)
	}
	if orders.Messages != nil {
		openCodeStandInMessages(ctx, &seen, *orders.Messages)
	}
	seen.WroteWorkspace = outcome(os.WriteFile("written-in-box.txt", []byte("boxed"), 0o600))
	seen.Reads = map[string]string{}
	for _, path := range orders.Read {
		_, err := os.ReadFile(path)
		seen.Reads[path] = outcome(err)
	}
	if orders.WriteSecond {
		seen.WroteSecond = outcome(os.WriteFile(filepath.Join(orders.Second, "after-remove.txt"), []byte("boxed"), 0o600))
	}
	if orders.Second == "" || orders.WriteSecond {
		return 0
	}
	seen.SecondBeforeAnswer = outcome(os.WriteFile(filepath.Join(orders.Second, "before.txt"), []byte("boxed"), 0o600))
	// The plugin's call: the generated client over the launcher's pipe,
	// checking the launcher's identity as the plugin does.
	server := &listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: os.Getenv("OA_OPENCODE_SESSION_ACCOUNT")},
		Program: os.Getenv("OA_OPENCODE_SESSION_PROGRAM")}
	leaf := projectwire.NewSessionProjectClient(listen.FrameClient{Endpoint: os.Getenv("OA_OPENCODE_SESSION_ENDPOINT"), Timeout: time.Minute, Server: server})
	request := projectwire.ProjectRequest{RequestKey: "second-folder", Folder: orders.Second, SessionID: "ses_standin", MessageID: "msg_standin"}
	for ctx.Err() == nil {
		receipt, err := leaf.RequestProject(request)
		if err != nil {
			fail("request project", err)
			return 0
		}
		seen.Receipt, seen.ReceiptMessage = receipt.Outcome.String(), receipt.Message
		seen.ProjectCalls++
		// The launcher holds a pending request on its question's Observe;
		// a call that returns pending is followed by the next at once.
		if receipt.Outcome != projectwire.ProjectOutcomePending {
			break
		}
	}
	if seen.Receipt == "granted" {
		seen.WroteSecond = outcome(os.WriteFile(filepath.Join(orders.Second, "granted.txt"), []byte("boxed"), 0o600))
	}
	return 0
}

// openCodeStandInFolders asks for each ordered folder as the plugin does:
// box.folder.change with the folder alone, held on Observe until answered.
func openCodeStandInFolders(ctx context.Context, app *askclient.Client, orders openCodeOrders, seen *openCodeSeen) {
	if orders.AskOtherBox != "" {
		asked, err := app.AskContext(ctx, askclient.ApplicationQuestion{RequestKey: "other-box", Key: asks.BoxFolderChangeKey,
			Slots: map[string]string{"box": orders.AskOtherBox, "folder": orders.AskFolders[0]}})
		seen.OtherBox = asked.Outcome.String()
		if err != nil {
			seen.OtherBox = "error: " + err.Error()
		}
	}
	for i, folder := range orders.AskFolders {
		var got openCodeFolderSeen
		key := fmt.Sprintf("folder-%d", i)
		observed, err := app.AskContext(ctx, askclient.ApplicationQuestion{RequestKey: key, Key: asks.BoxFolderChangeKey, Slots: map[string]string{"folder": folder}})
		for err == nil && observed.Outcome == askclient.ObservationOutcomePending && ctx.Err() == nil {
			observed, err = app.ObserveContext(ctx, key, 25000)
		}
		if err != nil {
			got.Outcome = "error: " + err.Error()
		} else {
			got.Outcome = observed.Outcome.String()
			if observed.Answer != nil {
				got.Option = observed.Answer.Option
			}
		}
		if got.Outcome == "answered" && got.Option == "allow" {
			err := os.WriteFile(filepath.Join(folder, "granted.txt"), []byte("boxed"), 0o600)
			got.Wrote = "ok"
			if err != nil {
				got.Wrote = "refused: " + err.Error()
			}
		} else if err := os.WriteFile(filepath.Join(folder, "not-granted.txt"), []byte("boxed"), 0o600); err == nil {
			got.Wrote = "ok"
		}
		seen.Folders = append(seen.Folders, got)
	}
}

// TestOpenCodeRunsInItsWorkspaceBoxAndGetsASecondFolderLive is stage 2's
// acceptance on the real runtime start, registry and schema: OA's OpenCode
// launch retires the fixed profile of earlier releases and restores the
// access list it set; OpenCode runs in box:opencode/<workspace>, which the
// kernel and the runtime report; it changes the workspace with no question
// and reads neither another project nor a key folder; the plugin's request
// for a second folder raises one box.folder.change question, and after the
// person's Allow the same process writes there with no restart. At exit
// every access list is restored, the folder stays kept, and after 'box
// remove' the next launch cannot write there (box admission ruling §1,
// acceptance 1, 3, 4 and 5).
func TestOpenCodeRunsInItsWorkspaceBoxAndGetsASecondFolderLive(t *testing.T) {
	fixed, err := sandbox.ApplicationProfileName("opencode", "")
	if err != nil {
		t.Fatal(err)
	}
	fixedSID, err := sandbox.ProfileSID(fixed)
	if err != nil {
		t.Fatal(err)
	}
	if sandbox.ProfileExists(fixedSID) {
		t.Skip("this account holds a fixed OpenCode profile of an earlier release; the test leaves it to its own launch")
	}
	options, applications := boxedOpenCodeFixtureRuntime(t)
	base := t.TempDir()
	bin, plugin, ws, second, other, keys, held := filepath.Join(base, "bin"), filepath.Join(base, "plugin"), filepath.Join(base, "site"),
		filepath.Join(base, "notes"), filepath.Join(base, "other-project"), filepath.Join(base, "home", ".ssh"), filepath.Join(base, "held")
	for _, dir := range []string{bin, plugin, ws, second, other, keys, held} {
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
	boxSID, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, profile := range []string{b.Profile, fixed} {
			if err := sandbox.DeleteProfile(profile); err != nil {
				t.Error(err)
			}
		}
	})

	// The fixed profile of an earlier release, holding one folder.
	manifest := filepath.Join(openCodeAuthorityDir(options.stateDir), "sandbox.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o700); err != nil {
		t.Fatal(err)
	}
	setup, err := sandbox.Begin(manifest, fixed)
	if err != nil {
		t.Fatal(err)
	}
	heldID, err := identity.FileKey(held)
	if err != nil {
		setup.Close()
		t.Fatal(err)
	}
	if err := setup.GrantBound(sandbox.Grant{Path: held, Access: sandbox.Modify}, heldID); err != nil {
		setup.Close()
		t.Fatal(err)
	}
	if err := setup.Commit(); err != nil {
		setup.Close()
		t.Fatal(err)
	}
	setup.Close()
	if holders, err := sandbox.Holders(held, fixedSID); err != nil || len(holders) == 0 {
		t.Fatalf("the fixed profile's grant is not on %s: %v %v", held, holders, err)
	}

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
				t.Fatalf("opencode open: %v\n%s", err, diag())
			}
		case <-ctx.Done():
			t.Fatalf("opencode open did not end\n%s", diag())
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

	// 1. The first launch: the person answers the folder question as the
	// operator while OpenCode waits.
	var stdout, diag bytes.Buffer
	orders := openCodeOrders{Read: []string{filepath.Join(other, "secret.txt"), filepath.Join(keys, "id_ed25519")}, Second: second}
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
		done := make(chan error, 1)
		go func() {
			done <- openCodeSessionCommand([]string{"--project", ws, "--program", program, "--plugin", plugin, "--config", config,
				"--state-dir", options.stateDir, "--endpoint", options.endpoint, "--runtime-program", runtimeProgram}, &stdout, &diag)
		}()
		return done
	}
	done := run(orders)
	var question askclient.RecordMetadata
	for question.ID == "" {
		select {
		case err := <-done:
			t.Fatalf("opencode open ended before its folder question: %v\n%s", err, diag.String())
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
		content.Content.Slots["folder"] != identity.CanonicalProgramPath(second) || !samePrograms(content.Question.Program, runtimeProgram) {
		t.Fatalf("the folder question %+v names the wrong box, folder or asker", content)
	}
	if decision, err := operator.AnswerQuestionContext(ctx, question.ID, "allow"); err != nil || decision.Outcome.String() != "answered" {
		t.Fatalf("the person's Allow %+v %v", decision, err)
	}
	seen := finish(done, diag.String)
	t.Logf("the first launch said:\n%s%s", diag.String(), stdout.String())
	if !strings.Contains(diag.String(), "Removed the earlier OpenCode sandbox") {
		t.Errorf("the launch did not say it retired the fixed profile:\n%s", diag.String())
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) || sandbox.ProfileExists(fixedSID) {
		t.Errorf("the fixed profile or its manifest remain: %v exists=%v", err, sandbox.ProfileExists(fixedSID))
	}
	if holders, err := sandbox.Holders(held, fixedSID); err != nil || len(holders) != 0 {
		t.Errorf("the fixed profile's grant on %s was not restored: %v %v", held, holders, err)
	}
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
	if seen.SecondBeforeAnswer == "ok" {
		t.Error("the box wrote the second folder before the person's Allow")
	}
	if seen.Receipt != "granted" || seen.ReceiptMessage != "You can use "+identity.CanonicalProgramPath(second)+" now." || seen.WroteSecond != "ok" {
		t.Fatalf("the second folder: %+v", seen)
	}
	// The one request call was held on the question and ended on the
	// person's answer (sweep 2026-11-26: the plugin re-sent every 250 ms).
	if seen.ProjectCalls != 1 {
		t.Errorf("the folder request took %d calls, want the one held call", seen.ProjectCalls)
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
