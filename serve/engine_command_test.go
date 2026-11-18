package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	router "github.com/openabstractions/abstraction-router/go"
)

// An oa-ipc engine package's declaration serves profile chat on chat@3
// alone, beside speech on speech@1 (facade FAC-R3; provider kit KIT-PK4); a
// chat profile with neither chat contract serves nothing.
func TestAChat3OnlyDeclarationServesTheChatProfile(t *testing.T) {
	d := providerDeclaration{Name: "engine-check-engine-template", Program: `C:\oa\modelhostd.exe`, Endpoint: "engine-check-engine-template",
		Transport: transportNative, Contracts: []string{inference.ChatV3Contract, inference.SpeechContract},
		Resources: []string{"profile:chat", "profile:speech"}, Models: []string{"engine-template"}}
	if got := d.mediatedInferenceProfiles(); !slices.Equal(got, []string{router.ProfileChat, router.ProfileSpeech}) {
		t.Fatalf("mediated profiles %v", got)
	}
	d.Contracts = []string{inference.SpeechContract}
	if got := d.mediatedInferenceProfiles(); !slices.Equal(got, []string{router.ProfileSpeech}) {
		t.Fatalf("mediated profiles without a chat contract %v", got)
	}
}

// The exit of engine check follows its cases: done only when every case
// passed, refused for a failed case, failed for an incomplete one, and the
// runtime's own failure ahead of both.
func TestEngineCheckExitFollowsItsCases(t *testing.T) {
	report := func(results ...string) engineCheckOutput {
		out := engineCheckOutput{Package: "package"}
		for _, r := range results {
			out.Cases = append(out.Cases, engineCase{Case: "c", Rules: []string{"KIT-PK1"}, Result: r, Reason: "why"})
		}
		return out
	}
	code := func(err error) int {
		if err == nil {
			return exitDone
		}
		return exitStatus(err)
	}
	unreached := &exitError{exitNotResolved, errors.New("no runtime")}
	for _, c := range []struct {
		report  engineCheckOutput
		failure error
		want    int
	}{
		{report(enginePass, enginePass), nil, exitDone},
		{report(enginePass, engineIncomplete), nil, exitFailed},
		{report(engineIncomplete, engineFail), nil, exitRefused},
		{report(engineIncomplete), unreached, exitNotNow},
	} {
		var out strings.Builder
		if got := code(finishEngineCheck("engine check", c.report, &out, false, c.failure)); got != c.want {
			t.Errorf("%+v: exit %d, want %d", c.report.Cases, got, c.want)
		}
		if lines := strings.Count(out.String(), "\n"); lines != len(c.report.Cases) {
			t.Errorf("%d lines for %d cases:\n%s", lines, len(c.report.Cases), out.String())
		}
	}
}

// A package whose build does not open fails the install case before any
// runtime starts, by modelhostd's check-package: every later case is incomplete with the reason, no scratch
// folder is made, and the check exits refused. engine check takes no
// --endpoint, since it runs against a runtime of its own; a missing folder is
// misuse.
func TestEngineCheckOfAnUnpackedPackageStartsNoRuntime(t *testing.T) {
	template := enginePackageFixture(t, "kit-engine", "cpu")
	manifest := filepath.Join(template, "oa-engine.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	// A kit binding whose OA IPC receiver OA does not build is one the model
	// host refuses to open.
	data = []byte(strings.Replace(string(data), `"kind": "oa-ipc"`, `"kind": "oa-ipc", "kit": "whispercpp"`, 1))
	trustedpathtest.WriteFile(t, manifest, data, 0o600)
	modelhostd := buildModelhostd(t)
	previous := engineCheckModelhost
	engineCheckModelhost = func() string { return modelhostd }
	t.Cleanup(func() { engineCheckModelhost = previous })
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	t.Setenv("TMPDIR", temp)
	var out, diagnostics strings.Builder
	err = engineCommand([]string{"check", template, "--json", "--timeout", "20s"}, &out, &diagnostics)
	if code := exitStatus(err); err == nil || code != exitRefused {
		t.Fatalf("exit %v (%d), want refused\n%s%s", err, code, out.String(), diagnostics.String())
	}
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(report.Cases) != 8 || report.Cases[0].Result != enginePass || report.Engine != "kit-engine" {
		t.Fatalf("report %+v", report)
	}
	if c := report.Cases[1]; c.Case != caseInstall || c.Result != engineFail {
		t.Fatalf("install: %s %s %s", c.Case, c.Result, c.Reason)
	}
	for _, c := range report.Cases[2:] {
		if c.Case == caseLoans {
			if c.Result != enginePass || c.Reason != "no part declares loans" {
				t.Errorf("loans: %s %s", c.Result, c.Reason)
			}
			continue
		}
		if c.Result != engineIncomplete || !strings.Contains(c.Reason, "the package was not declared") {
			t.Errorf("%s: %s %s", c.Case, c.Result, c.Reason)
		}
	}
	//unchecked: a folder the walk cannot read holds no scratch folder this check made
	_ = filepath.WalkDir(temp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == engineCheckScratchName {
			t.Errorf("the check made a scratch folder %s", path)
		}
		return err
	})
	err = engineCommand(withRuntimeProgram(t, []string{"check", template, "--endpoint", testPipe("oa-engine-check", "nobody")}), &out, &diagnostics)
	if code := exitStatus(err); code != exitUsage {
		t.Fatalf("--endpoint exits %d, want misuse", code)
	}
	err = engineCommand([]string{"check", filepath.Join(t.TempDir(), "absent")}, &out, &diagnostics)
	if code := exitStatus(err); code != exitUsage {
		t.Fatalf("a missing package folder exits %d, want misuse", code)
	}
}

// A check whose own time ends while modelhostd opens the package reports
// the install case incomplete, never failed.
func TestEngineCheckWhoseTimeEndsWhileOpeningThePackageIsIncomplete(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previous := engineCheckModelhost
	engineCheckModelhost = func() string { return self }
	t.Cleanup(func() { engineCheckModelhost = previous })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := &engineCheck{dir: t.TempDir(), diagnostics: io.Discard, cases: map[string]*engineCase{}, w: &waiting{ctx: ctx}}
	c.add(caseInstall)
	if c.prepare() {
		t.Fatal("prepare went on after the check's time ended")
	}
	if k := c.cases[caseInstall]; k.Result != engineIncomplete || !strings.Contains(k.Reason, "time ended") {
		t.Fatalf("install: %s %s", k.Result, k.Reason)
	}
}

// A provider whose logging did not reach the runtime writes log/slog text
// lines on standard error, which the runtime keeps as its records; check
// reads them back into the message and attributes, and passes a structured
// record through.
func TestEngineCheckReadsAProvidersTextLines(t *testing.T) {
	line := logwire.Record{Msg: `time=2026-11-25T22:46:51.440+02:00 level=INFO msg="engine exit" engine=engine-template pid=52052 end="stopped by modelhost" folder="C:\\Users\\a b\\x"`}
	msg, attrs := recordFields(line)
	if msg != "engine exit" || attrs["engine"] != "engine-template" || attrs["pid"] != "52052" || attrs["end"] != "stopped by modelhost" || attrs["folder"] != `C:\Users\a b\x` {
		t.Fatalf("%q %q", msg, attrs)
	}
	structured := logwire.Record{Msg: "engine exit", Attrs: map[string]string{"pid": "7"}}
	if msg, attrs := recordFields(structured); msg != "engine exit" || attrs["pid"] != "7" {
		t.Fatalf("%q %q", msg, attrs)
	}
}

// Architect ruling 48a.3: the yield runs unless --yield=false; it asks only
// check's own runtime for the engine's resource.
func TestEngineCheckYieldIsOnByDefault(t *testing.T) {
	pkg := t.TempDir()
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{pkg}, true},
		{[]string{pkg, "--yield"}, true},
		{[]string{"--yield=false", pkg}, false},
	} {
		var diagnostics strings.Builder
		r, err := parseEngineCheck("engine check", c.args, &diagnostics)
		if err != nil || r.dir != pkg || r.yield != c.want {
			t.Errorf("%v: %q yield %v %v, want yield %v\n%s", c.args, r.dir, r.yield, err, c.want, diagnostics.String())
		}
	}
	var out strings.Builder
	if err := engineCommand([]string{"check", "--help"}, &out, &strings.Builder{}); err != nil || !strings.Contains(out.String(), "--yield=false") {
		t.Fatalf("the help names no --yield=false: %v\n%s", err, out.String())
	}
}
