package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A box's app title is the app's registered title, else the name it
// registered with, for an app named after an assistant as for any other.
func TestBoxTitleComesFromTheAppsOwnRegistration(t *testing.T) {
	ctx := context.Background()
	d := &applicationDirectory{descriptors: map[string]wire.ApplicationDescriptor{
		"notes-helper": {Name: "notes-helper", Title: "Notes Helper", Program: `C:\Apps\notes.exe`},
	}}
	questions := &runtimeAsks{rights: &runtimeRights{applications: d}}
	for app, want := range map[string]string{"notes-helper": "Notes Helper", "codex": "codex", "claude": "claude"} {
		if got := questions.boxAppTitle(ctx, app); got != want {
			t.Errorf("box title of %s = %q, want %q", app, got, want)
		}
	}
}
