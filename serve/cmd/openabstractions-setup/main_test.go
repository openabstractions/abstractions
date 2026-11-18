package main

import (
	"bytes"
	"strings"
	"testing"
)

// The setup program answers its own help and its commands' help, and refuses
// any command but service and host with a usage exit.
func TestSetupProgramRunsOnlyServiceAndHost(t *testing.T) {
	var out, diag bytes.Buffer
	if code := run([]string{"--help"}, &out, &diag); code != 0 || !strings.HasPrefix(out.String(), "Usage: openabstractions-setup") {
		t.Fatalf("help: code %d, output %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"start"}, &out, &diag); code == 0 || !strings.Contains(diag.String(), "only service and host") {
		t.Fatalf("start: code %d, diagnostics %q", code, diag.String())
	}
	diag.Reset()
	if code := run([]string{"service", "--help"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "service") {
		t.Fatalf("service help: code %d, output %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"host", "--help"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "host") {
		t.Fatalf("host help: code %d, output %q", code, out.String())
	}
}
