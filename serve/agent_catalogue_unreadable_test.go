package main

import (
	"context"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An integration catalogue that does not decode vouches for no name: every
// self-registration is refused on both application paths, and the operator
// path keeps working.
func TestUnreadableCatalogueRefusesEverySelfRegistration(t *testing.T) {
	readable := catalogueReadable
	t.Cleanup(func() { catalogueReadable = readable })
	catalogueReadable = func() bool { return false }
	ctx := context.Background()
	state := t.TempDir()
	app := rights.Subject{Account: "account", Program: filepath.Join(state, "notes.exe")}
	panel := rights.Subject{Account: "account", Program: filepath.Join(state, "panel.exe")}
	d, err := openTestApplications(state, "account", func(_ context.Context, s rights.Subject, action, resource string) (bool, error) {
		return action == ActionApplicationRegisterSelf && s == app || action == ActionApplicationManage && s == panel, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v := wire.ApplicationDescriptor{Name: "notes", Program: app.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, app, v); r.Outcome != wire.ApplicationOutcomeInvalid || r.Reason != "name" {
		t.Fatalf("self-registration with an unreadable catalogue: %+v", r)
	}
	if r := d.register(ctx, panel, v); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("operator registration with an unreadable catalogue: %+v", r)
	}
	v3 := registration1459Directory(t, t.TempDir())
	m, f := registration1459File(t, "notes", registration1459Program("notes.exe"), "Notes")
	if out := v3.publishApplicationV3(ctx, m, f, "self", ""); out.Outcome != wire.ApplicationOutcomeInvalid || out.Reason != "name" {
		t.Fatalf("manifest self-registration with an unreadable catalogue: %+v", out)
	}
	registration1459Publish(t, v3, "notes", registration1459Program("notes.exe"), "Notes", "operator", "")
}
