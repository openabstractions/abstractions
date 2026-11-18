package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// After the helper's Connect the runtime holds its declared host, and the
// Apps page's one read names the registered app at that host's address and
// signer on the helper's row. A host held at another place, or under another
// signer, names none.
func TestConnectionNamesItsRegisteredHost(t *testing.T) {
	if catalogueAgentApplication == "" {
		t.Skip("this build carries no self-registering integration")
	}
	run := newRemovalRun(t)
	ctx := t.Context()
	publish := func(name, program, title string) applicationV3ManifestFile {
		t.Helper()
		v, f := registration1459File(t, name, program, title)
		if out := run.d.publishApplicationV3(ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("register %s: %+v", name, out)
		}
		return f
	}
	helper := publish(catalogueAgentApplication, registration1459Program("helper.exe"), "Helper")
	host := publish("fixture-host", registration1459Program("host.exe"), "Fixture Host")
	revision := "0123456789abcdef0123456789abcdef0123456789abcdef"
	mark := selfMark{Kind: "agent", RegistrationRevision: revision, Question: "q", ProgramKey: helper.Source.FileKey,
		Program: helper.Source.Program, Agent: &applicationAgentMark{State: "enrolled", AnsweredBy: asks.AnsweredByOperator, AnsweredMs: 1,
			Binding: revision[:32] + revision[:32], Account: run.d.owner}}
	if !run.d.lock(ctx) {
		t.Fatal("lock")
	}
	marks, base, err := run.d.readSelfMarksAtDescriptorLocked(ctx)
	if err == nil {
		if marks == nil {
			marks = map[string]selfMark{}
		}
		marks[catalogueAgentApplication] = mark
		_, err = run.d.writeMarksLocked(ctx, base.Data, marks, nil)
	}
	run.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	hostOf := func(image applicationV3Source) string {
		t.Helper()
		record := catalogueHostRecord{Reference: ref, Source: catalogueHostSource, Image: image}
		value := catalogueEnrollmentCompanion{Version: 1, App: catalogueAgentApplication, Revision: revision,
			Question: mark.Question, Image: mark.ProgramKey, Host: record}
		if err := writeCatalogueCompanion(ctx, run.d.dir, value, selfMark{}); err != nil {
			t.Fatal(err)
		}
		run.d.connectionsShown.keep(nil, 0)
		run.d.connectionsShown.ok = false
		page := run.d.observeConnections(ctx, run.panel, "", 0, func() error { return nil })
		if page.Outcome != applications.OutcomePage {
			t.Fatalf("read: %+v", page)
		}
		for _, row := range page.Applications {
			if row.Application == catalogueAgentApplication {
				return row.Host
			}
		}
		t.Fatalf("no helper row: %+v", page)
		return ""
	}
	if got := hostOf(host.Source); got != "fixture-host" {
		t.Fatalf("held host at the registered place: host %q", got)
	}
	elsewhere := host.Source
	elsewhere.Program = registration1459Program("other-host.exe")
	if got := hostOf(elsewhere); got != "" {
		t.Fatalf("held host at another place: host %q", got)
	}
	signer := host.Source
	signer.Code.Subject = "another signer"
	if got := hostOf(signer); got != "" {
		t.Fatalf("held host under another signer: host %q", got)
	}
}
