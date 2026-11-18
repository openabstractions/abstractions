package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The start output records which launch path ran: a delegation through the
// desktop shell writes one line, a breakaway launch writes none
// (INSTALLED-FIXTURES-LOOPBACK, CI run 46052630284).
func TestLaunchOutsideCallerJobLogsShellDelegation(t *testing.T) {
	denied := func(string, []string, uint32) error { return windows.ERROR_ACCESS_DENIED }
	started := func(string, []string, uint32) error { return nil }
	shellOK := func(string, string, ...string) error { return nil }
	shellFails := func(string, string, ...string) error { return errors.New("no shell") }
	for _, c := range []struct {
		name  string
		start func(string, []string, uint32) error
		shell func(string, string, ...string) error
		want  string
	}{
		{"breakaway", started, shellOK, ""},
		{"shell", denied, shellOK, "start: the caller's job forbids breakaway; the desktop shell started the runtime\n"},
	} {
		var log bytes.Buffer
		if err := launchOutsideCallerJob(`C:\oa\openabstractionsw.exe`, []string{"host"}, c.start, c.shell, &log); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if log.String() != c.want {
			t.Fatalf("%s: log %q, want %q", c.name, log.String(), c.want)
		}
	}
	var log bytes.Buffer
	calls := 0
	fallback := func(string, []string, uint32) error {
		calls++
		if calls == 1 {
			return windows.ERROR_ACCESS_DENIED
		}
		return nil
	}
	if err := launchOutsideCallerJob(`C:\oa\openabstractionsw.exe`, nil, fallback, shellFails, &log); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(log.String(), "\n"); lines != 1 || !strings.Contains(log.String(), "shares the caller's job") {
		t.Fatalf("shell failure log %q", log.String())
	}
}
