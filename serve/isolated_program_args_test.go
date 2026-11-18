package main

import (
	"slices"
	"testing"
)

// isolatedProgramArgs are the arguments of a runtime program a test starts.
// An isolated runtime on a named state reads its installed integrations
// from an empty folder of the test, so no test reads or verifies what is
// installed on the computer it runs on. A published 0.9.0 runtime has no
// --integrations-folder and runs with args as given.
func isolatedProgramArgs(t *testing.T, bin string, args ...string) []string {
	t.Helper()
	if !slices.Contains(args, "--isolated") || !slices.Contains(args, "--state-dir") || slices.Contains(args, "--supervised") || slices.Contains(args, "--integrations-folder") {
		return args
	}
	if version, _ := pairedBinaryVersion.Load(bin); version == "0.9.0" {
		return args
	}
	return append(slices.Clone(args), "--integrations-folder", t.TempDir())
}

// Every isolated runtime program a test starts reads an empty integrations
// folder of its own; 0.9.0 and the installed shapes keep their arguments.
func TestIsolatedProgramArgsReadNoInstalledIntegrations(t *testing.T) {
	isolated := []string{"serve", "runtime", "--isolated", "n", "--state-dir", t.TempDir()}
	got := isolatedProgramArgs(t, "current.exe", isolated...)
	if i := slices.Index(got, "--integrations-folder"); i < 0 || i+1 >= len(got) || got[i+1] == "" {
		t.Fatalf("an isolated runtime reads the computer's integrations: %q", got)
	}
	options, err := parseTestRuntime(t, got[2:], nil)
	if err != nil || options.integrationsFolder == "" {
		t.Fatalf("the runtime refuses the arguments a test hands it: %+v %v", options.integrationsFolder, err)
	}
	pairedBinaryVersion.Store("published-0.9.0.exe", "0.9.0")
	t.Cleanup(func() { pairedBinaryVersion.Delete("published-0.9.0.exe") })
	for name, c := range map[string]struct {
		bin  string
		args []string
	}{
		"0.9.0":      {"published-0.9.0.exe", isolated},
		"supervised": {"current.exe", []string{"serve", "runtime", "--supervised", "--state-dir", "s"}},
		"no state":   {"current.exe", []string{"serve", "runtime", "--isolated", "n"}},
	} {
		if got := isolatedProgramArgs(t, c.bin, c.args...); !slices.Equal(got, c.args) {
			t.Errorf("%s: arguments changed to %q", name, got)
		}
	}
}
