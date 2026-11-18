package main

import (
	"bytes"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// box app --json writes the generated ApplicationBox codec's line, naming the
// app asked about, and a refusal names that app too.
func TestBoxAppJSONIsTheGeneratedApplicationBox(t *testing.T) {
	for name, state := range map[string]applications.ApplicationBox{
		"page":      {Outcome: applications.OutcomePage, Application: "opencode", Boxed: true, Source: applications.BoxSourceDeclaration},
		"forbidden": {Outcome: applications.OutcomeForbidden, Source: applications.BoxSourceNone, Reason: "only the person sets this"},
	} {
		var out bytes.Buffer
		if err := writeBoxAppJSON(&out, "opencode", state); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		line := out.Bytes()
		if len(line) == 0 || line[len(line)-1] != '\n' || bytes.Count(line, []byte("\n")) != 1 {
			t.Fatalf("%s: not one line: %q", name, line)
		}
		var back applications.ApplicationBox
		if err := applications.FromJSON(line[:len(line)-1], &back); err != nil {
			t.Fatalf("%s: the generated codec refuses %q: %v", name, line, err)
		}
		want := state
		want.Application = "opencode"
		if back != want {
			t.Fatalf("%s: read back %+v, want %+v", name, back, want)
		}
	}
}
