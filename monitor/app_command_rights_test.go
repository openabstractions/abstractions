package main

import (
	"context"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// oneCallerApplications is a directory with one local app that could be
// allowed to call another app's commands.
type oneCallerApplications struct{ setupApplications }

func (oneCallerApplications) Observe(context.Context, string, int64) (fwire.ApplicationPage, error) {
	return fwire.ApplicationPage{Outcome: fwire.ApplicationOutcomePage, Applications: []fwire.ApplicationEntry{
		{Descriptor: fwire.ApplicationDescriptor{Name: "viewer", Title: "Viewer"}, Scope: fwire.ScopeLocal}}}, nil
}

// TestCommandPermissionsLeaveOutTheConnectionCommands: an integration's
// connection.update and connection.remove, which only the runtime calls, get
// no row under Command permissions, and the heading goes when nothing else is
// left under it.
func TestCommandPermissionsLeaveOutTheConnectionCommands(t *testing.T) {
	p := &servicePanel{setupApps: oneCallerApplications{}}
	command := func(name string, class appmodel.CommandClass) appmodel.DeclaredCommand {
		return appmodel.DeclaredCommand{Name: name, Class: class}
	}
	native := func(commands ...appmodel.DeclaredCommand) *nativeApplications {
		m := &registration.Manifest{Name: "oa-example-integration", Title: "Example"}
		m.Offers.Commands = commands
		return &nativeApplications{manifest: m}
	}
	connection := []appmodel.DeclaredCommand{
		command("connection.update", appmodel.CommandClassEdit),
		command("connection.remove", appmodel.CommandClassDestroy),
	}
	page := p.appCommandRightsGroup(t.Context(), native(append(connection, command("note.write", appmodel.CommandClassEdit))...))
	if !strings.Contains(page, "Who can use note.write") {
		t.Fatalf("the app's own command has no row: %s", page)
	}
	if strings.Contains(page, "connection.") {
		t.Fatalf("a connection command has a row: %s", page)
	}
	if page := p.appCommandRightsGroup(t.Context(), native(connection...)); page != "" {
		t.Fatalf("Command permissions without a row: %s", page)
	}
}
