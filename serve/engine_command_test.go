package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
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
			return oasetup.ExitDone
		}
		return exitStatus(err)
	}
	unreached := &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: errors.New("no runtime")}
	for _, c := range []struct {
		report  engineCheckOutput
		failure error
		want    int
	}{
		{report(enginePass, enginePass), nil, oasetup.ExitDone},
		{report(enginePass, engineIncomplete), nil, oasetup.ExitFailed},
		{report(engineIncomplete, engineFail), nil, oasetup.ExitRefused},
		{report(engineIncomplete), unreached, oasetup.ExitNotNow},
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

// A packed engine package folder without declaration.json is no package
// root: check names that and how to make one, starts no runtime and exits
// misuse. check takes no --endpoint, since it runs against a runtime of its
// own; a missing folder is misuse.
func TestEngineCheckOfAFolderWithoutADeclarationIsMisuse(t *testing.T) {
	template := enginePackageFixture(t, "kit-engine", "cpu")
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	t.Setenv("TMPDIR", temp)
	var out, diagnostics strings.Builder
	err := engineCommand([]string{"check", template, "--json"}, &out, &diagnostics)
	if code := exitStatus(err); code != oasetup.ExitUsage || !strings.Contains(diagnostics.String(), "is no package root: it holds no declaration.json. pack.py root makes one") {
		t.Fatalf("exit %v (%d)\n%s%s", err, code, out.String(), diagnostics.String())
	}
	//unchecked: a folder the walk cannot read holds no scratch folder this check made
	_ = filepath.WalkDir(temp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == engineCheckScratchName {
			t.Errorf("the check made a scratch folder %s", path)
		}
		return err
	})
	err = engineCommand(withRuntimeProgram(t, []string{"check", template, "--endpoint", testPipe("oa-engine-check", "nobody")}), &out, &diagnostics)
	if code := exitStatus(err); code != oasetup.ExitUsage {
		t.Fatalf("--endpoint exits %d, want misuse", code)
	}
	err = engineCommand([]string{"check", filepath.Join(t.TempDir(), "absent")}, &out, &diagnostics)
	if code := exitStatus(err); code != oasetup.ExitUsage {
		t.Fatalf("a missing package folder exits %d, want misuse", code)
	}
}
