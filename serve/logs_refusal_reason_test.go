package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// A read that needs the person's answer is refused at once, and says so.
func TestLogsRefusalNamesThePersonsAnswer(t *testing.T) {
	const reason = "needs the person's answer in the Panel"
	if notice := logsViewNotice([]string{"/opt/app/app"}, nil); !strings.Contains(notice, "/opt/app/app") || !strings.Contains(notice, reason) {
		t.Fatalf("view notice %q", notice)
	}
	var out bytes.Buffer
	err := logsRefusal(wire.HistoryPageOutcomeNotPermitted, &out)
	if !errors.Is(err, errLogsNotPermitted) || !strings.Contains(out.String(), reason) {
		t.Fatalf("refusal %q, %v", out.String(), err)
	}
}
