package main

import (
	"errors"
	"strings"
	"sync"
	"testing"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

type recordedLines struct {
	mu    sync.Mutex
	lines []logstore.Record
}

func (s *recordedLines) Write(r logstore.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, r)
	return nil
}

// An Allow whose image pin could not be saved writes one Activity line
// saying the yes did not apply and why; other errors write none here.
func TestAllowNotAppliedWritesActivity(t *testing.T) {
	sink := &recordedLines{}
	r := &runtimeRights{}
	r.useLogs(sink)
	r.noteAllowNotApplied(`C:\Apps\Chat\Chat.exe`, "q1", errors.New("unrelated"))
	r.noteAllowNotApplied(`C:\Apps\Chat\Chat.exe`, "q1", nil)
	r.noteAllowNotApplied(`C:\Apps\Chat\Chat.exe`, "q1", errors.Join(rights.ErrAllowPinUnsaved, errors.New("rights: image pins are full")))
	if len(sink.lines) != 1 {
		t.Fatalf("lines: %+v", sink.lines)
	}
	line := sink.lines[0]
	if line.Level != logstore.LevelWarn || line.Attrs["oa_event"] != "rights.allow.not_applied" || line.Attrs["question"] != "q1" ||
		!strings.Contains(line.Msg, "Chat") || !strings.Contains(line.Msg, "not applied") || !strings.Contains(line.Attrs["error"], "full") {
		t.Fatalf("the line: %+v", line)
	}
}
