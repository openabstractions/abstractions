package main

import (
	"strings"
	"sync"
	"testing"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// heldOffLog keeps the runtime's "providers:" diagnostics.
type heldOffLog struct {
	chat3CompositionSink
	mu    *sync.Mutex
	lines *[]string
}

func (l heldOffLog) AdmitAttributed(record logstore.Record, _ logstore.Emitter) error {
	if strings.HasPrefix(record.Msg, "providers:") {
		l.mu.Lock()
		*l.lines = append(*l.lines, record.Msg)
		l.mu.Unlock()
	}
	return nil
}

func (l heldOffLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(*l.lines, "\n")
}

// The held-off line is a runtime WARN diagnostic, written once per set.
func TestHeldOffLogLinesOnlyWhenTheSetChanges(t *testing.T) {
	out := heldOffLog{mu: &sync.Mutex{}, lines: &[]string{}}
	stop, err := useRuntimeDiagnostics(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	p := &runtimeProviders{}
	p.noteHeldOff([]string{"thenoise", "comfyui"})
	p.noteHeldOff([]string{"comfyui", "thenoise"})
	if got := strings.Count(out.text(), "holds off"); got != 1 {
		t.Fatalf("same set logged %d times: %s", got, out.text())
	}
	if !strings.Contains(out.text(), "[comfyui, thenoise]") {
		t.Fatalf("line does not name the sorted set: %s", out.text())
	}
	p.noteHeldOff([]string{"comfyui"})
	if got := strings.Count(out.text(), "holds off"); got != 2 {
		t.Fatalf("changed set logged %d lines: %s", got, out.text())
	}
}
