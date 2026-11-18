package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

const checkManifestHead = `{"version":"applications@3","name":"fixture",`

// checkManifest is a complete manifest the generated codec accepts.
func checkManifest(name string, commands ...appmodel.DeclaredCommand) []byte {
	return registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: name, Title: "Fixture",
		Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: commands}})
}

// app check prints every declaration defect in the declaration's order,
// with CONTRACT.md's own wording for a missing class.
func TestAppCheckPrintsEveryDeclarationDefect(t *testing.T) {
	raw := checkManifestHead + `"offers":{"version":"appmodel@1","commands":[
		{"name":"workflow.delete"},
		{"name":"workflow.list","class":"read"},
		{"name":"workflow.list","class":"read"},
		{"name":"Workflow","class":"read"},
		{"name":"workflow.run","class":"launch"}]}}`
	name, declared, defects := manifestDeclarationDefects([]byte(raw))
	want := []string{"workflow.delete: class missing", "workflow.list: name repeated", "Workflow: name malformed", `workflow.run: class "launch" unrecognised`}
	if name != "fixture" || !reflect.DeepEqual(defects, want) || len(declared) != 1 || declared[0] != (declaredCommand{"workflow.list", "read"}) {
		t.Fatalf("defects %q declared %v name %q", defects, declared, name)
	}
	_, _, defects = manifestDeclarationDefects([]byte(strings.Replace(checkManifestHead, "applications@3", "applications@2", 1) + `"offers":{"version":"appmodel@9","commands":[]}}`))
	if len(defects) != 2 || !strings.HasPrefix(defects[0], "version ") || !strings.HasPrefix(defects[1], "offers.version ") {
		t.Fatalf("version defects: %q", defects)
	}
	_, _, defects = manifestDeclarationDefects(checkManifest("fixture", appmodel.DeclaredCommand{Name: "note.read", Class: appmodel.CommandClassRead}))
	if len(defects) != 0 {
		t.Fatalf("a valid declaration: %q", defects)
	}

	// The file alone answers declaration defects; no runtime is needed.
	path := filepath.Join(t.TempDir(), "application-manifest.json")
	if err := os.WriteFile(path, []byte(`{"version":"applications@3","offers":{"version":"appmodel@1","commands":[{"name":"workflow.delete"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := appCommand(withRuntimeProgram(t, []string{"check", path, "--endpoint", unreachableEndpoint(t), "--timeout", "2s"}), &out, io.Discard)
	assertExit(t, err, oasetup.ExitRefusedCall, "app check of a manifest without a name")
	if out.String() != "manifest: workflow.delete: class missing\n" {
		t.Fatalf("report: %q", out.String())
	}
}

// app check names a title that begins with OpenAbstractions as a defect, as
// the runtime refuses it at registration; the app's own title passes.
func TestAppCheckRefusesATitleThatReadsAsOpenAbstractions(t *testing.T) {
	for title, refused := range map[string]bool{"OpenAbstractions for Fixture": true, "Fixture integration": false} {
		raw := registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: "fixture", Title: title,
			Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
		_, _, defects := manifestDeclarationDefects(raw)
		if got := len(defects) == 1 && strings.HasPrefix(defects[0], "title "); got != refused || !refused && len(defects) != 0 {
			t.Fatalf("title %q: defects %q", title, defects)
		}
	}
}

func TestAppCheckUsage(t *testing.T) {
	for _, args := range [][]string{{"check"}, {"check", "a.json", "b.json"}, {"check", "a.json", "--timeout", "-1s"}, {"check", filepath.Join(t.TempDir(), "absent.json")}} {
		err := appCommand(withRuntimeProgram(t, args), io.Discard, io.Discard)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
	}
	for _, args := range [][]string{{}, {"preview"}} {
		err := appCommand(withRuntimeProgram(t, args), io.Discard, io.Discard)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
	}
	var help bytes.Buffer
	if err := appCommand([]string{"--help"}, &help, io.Discard); err != nil || !strings.Contains(help.String(), "check <manifest>") || !strings.Contains(help.String(), "Exit codes:") {
		t.Fatalf("help: %v %s", err, help.String())
	}
}

func TestApplicationsCommandsAndCallUsage(t *testing.T) {
	file := filepath.Join(t.TempDir(), "args.json")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"commands"}, {"commands", "a", "b"}, {"call"}, {"call", "fixture"},
		{"call", "fixture", "note.read", "{}", "extra"}, {"call", "fixture", "note.read", "[1]"},
		{"call", "fixture", "note.read", "not json"}, {"call", "fixture", "note.read", "{}", "--args-file", file},
		{"call", "fixture", "note.read", "--args-file", filepath.Join(t.TempDir(), "absent.json")},
		{"commands", "fixture", "--propose"}, {"call", "fixture", "note.read", "--timeout", "-1s"},
	} {
		err := applicationsCommand(withRuntimeProgram(t, args), io.Discard, io.Discard)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
	}
	var help bytes.Buffer
	if err := applicationsCommand([]string{"call", "--help"}, &help, io.Discard); err != nil || !strings.Contains(help.String(), "--expected-revision") || !strings.Contains(help.String(), "commands <name>") {
		t.Fatalf("help: %v %s", err, help.String())
	}
	err := applicationsCommand(withRuntimeProgram(t, []string{"commands", "fixture", "--endpoint", unreachableEndpoint(t), "--timeout", "2s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitNotResolved, "applications commands without runtime")
}

// app check prints the runtime's WARN records for a served, undeclared
// command of the checked application, once per command at its latest record.
func TestAppCheckKeepsTheRuntimeRecordsOfTheCheckedApp(t *testing.T) {
	records := []logwire.Record{
		{Time: "2026-11-24T10:00:00Z", Level: 4, Msg: undeclaredCommandMessage, Attrs: map[string]string{"command": "note.secret", "application": "fixture"}},
		{Time: "2026-11-24T11:00:00Z", Level: 4, Msg: undeclaredCommandMessage, Attrs: map[string]string{"command": "note.secret", "application": "fixture"}},
		{Time: "2026-11-24T10:30:00Z", Level: 4, Msg: undeclaredCommandMessage, Attrs: map[string]string{"command": "a.b", "application": "fixture"}},
		{Time: "2026-11-24T10:30:00Z", Level: 0, Msg: undeclaredCommandMessage, Attrs: map[string]string{"command": "info.only", "application": "fixture"}},
		{Time: "2026-11-24T12:00:00Z", Level: 4, Msg: undeclaredCommandMessage, Attrs: map[string]string{"command": "other.cmd", "application": "another"}},
		{Time: "2026-11-24T10:30:00Z", Level: 4, Msg: "other", Attrs: map[string]string{"command": "x.y", "application": "fixture"}},
	}
	got := undeclaredCommands(records, "fixture")
	want := []appCheckUndeclared{{"a.b", "2026-11-24T10:30:00Z"}, {"note.secret", "2026-11-24T11:00:00Z"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("undeclared: %+v", got)
	}

	// The memory ring answers first; a runtime without it serves history.
	pages := &fakeRecordPages{records: records}
	read, err := readApplicationRecords(pages, pages, logwire.ApplicationLogTarget{})
	if err != nil || len(read) != len(records) || pages.history != 0 {
		t.Fatalf("memory read: %d %v history=%d", len(read), err, pages.history)
	}
	pages = &fakeRecordPages{records: records, noMemory: true}
	read, err = readApplicationRecords(pages, pages, logwire.ApplicationLogTarget{})
	if err != nil || len(read) != len(records) || pages.history != 1 {
		t.Fatalf("history read: %d %v history=%d", len(read), err, pages.history)
	}
}

type fakeRecordPages struct {
	records  []logwire.Record
	noMemory bool
	history  int
}

func (p *fakeRecordPages) Read(logwire.ApplicationLogTarget, string, int64, int64) (logwire.ApplicationLogPage, error) {
	p.history++
	return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Records: p.records, AtEnd: true}, nil
}

func (p *fakeRecordPages) ReadMemory(logwire.ApplicationLogTarget, string, int64, int64, bool, int64) (logwire.ApplicationMemoryPage, error) {
	if p.noMemory {
		return logwire.ApplicationMemoryPage{Outcome: logwire.HistoryPageOutcomeUnsupported}, nil
	}
	return logwire.ApplicationMemoryPage{Outcome: logwire.HistoryPageOutcomePage, Records: p.records, AtEnd: true}, nil
}

// Against a test-home runtime, commands and app check resolve applications@3
// and read the gateway's own answer for an application nobody registered.
func TestApplicationsCommandsResolveTheRuntimeGateway(t *testing.T) {
	options := gatedRuntime(t)
	var diagnostics bytes.Buffer
	err := applicationsCommand(withRuntimeProgram(t, []string{"commands", "never-registered", "--endpoint", options.endpoint, "--timeout", "20s"}), io.Discard, &diagnostics)
	exit := assertExit(t, err, oasetup.ExitRefusedCall, "commands of an unregistered application")
	if !strings.Contains(exit.Error(), "not_found") {
		t.Fatalf("gateway answer: %v", exit)
	}
	path := filepath.Join(t.TempDir(), "application-manifest.json")
	if err := os.WriteFile(path, checkManifest("never-registered", appmodel.DeclaredCommand{Name: "note.read", Class: appmodel.CommandClassRead}), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = appCommand(withRuntimeProgram(t, []string{"check", path, "--endpoint", options.endpoint, "--timeout", "20s"}), &out, io.Discard)
	exit = assertExit(t, err, oasetup.ExitRefusedCall, "app check of an unregistered application")
	if !strings.Contains(exit.Error(), "not_found") || out.String() != "" {
		t.Fatalf("check: %v %q", exit, out.String())
	}
}
