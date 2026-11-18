package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// A typed permission popup without words of its own for the request reads
// the OpenAbstractions title, never the record's stored text.
func TestTypedPermissionFallbackReadsTheFullName(t *testing.T) {
	record := askclient.RecordMetadata{ID: "question", Asker: "app", Key: asks.TypedPermissionKey, About: `C:\Apps\app.exe`,
		Text: "OA permission request", Options: []string{"allow", "refuse"}}
	view := trayQuestionViewForContent(record, trayPublisher{}, nil, "", nil)
	if view.Instruction != "OpenAbstractions permission request" {
		t.Fatalf("fallback title %q", view.Instruction)
	}
}
