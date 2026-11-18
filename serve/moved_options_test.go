package main

import (
	"bytes"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"
)

// An option `models host` gave up answers exit 2 with one sentence naming
// the package that took it over and its command; with the package absent the
// sentence adds where to get it. The registry is never reached.
func TestMovedOptionNamesItsPackage(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		installed bool
		want      string
	}{
		{[]string{"--torch-python", `C:\py\python.exe`}, true, "`--torch-python` moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`.\n"},
		{[]string{"--video-kind=torch", "--video-model", "hummingbird-xt-i2v"}, false, "`--video-kind torch` moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`. Get it from https://github.com/openabstractions/abstraction-provider-pytorch/releases/latest.\n"},
	} {
		saved := movedPackageInstalled
		movedPackageInstalled = func(string) bool { return tc.installed }
		var output, diagnostics bytes.Buffer
		err := modelsHostCommandOn("windows", "models host", append(tc.args, "--endpoint", "unreachable-endpoint"), &output, &diagnostics)
		movedPackageInstalled = saved
		var exit *oasetup.ExitError
		if !errors.As(err, &exit) || exit.Code != oasetup.ExitUsage {
			t.Fatalf("%v: %v, want exit 2", tc.args, err)
		}
		if got := diagnostics.String(); got != "openabstractions models host: "+tc.want || strings.Count(got, "\n") != 1 {
			t.Fatalf("%v said %q", tc.args, got)
		}
	}
	if err := modelsHostCommandOn("windows", "models host", []string{"--video-kind", "sdcpp", "--help"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("--video-kind sdcpp is still the model host's: %v", err)
	}
}
