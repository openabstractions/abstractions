//go:build oa_identitytest && windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An update puts a new unsigned build at the path of one of OA's own
// programs. The first start after it gives the new file the installed
// permits before its first check, so the Panel works in that session. An
// action the person blocked stays blocked, and another app's new image still
// loses its permits.
func TestUpdatedUnsignedOperatorKeepsItsInstalledPermits(t *testing.T) {
	state := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	tools := filepath.Join(t.TempDir(), "Tools")
	panel, chat := filepath.Join(tools, "Panel.exe"), filepath.Join(tools, "Chat.exe")
	installPublisherApp(t, panel, publisherAppBuild(t, self, "panel-1"))
	installPublisherApp(t, chat, publisherAppBuild(t, self, "chat-1"))

	const kept, blocked, resource = "abstraction.router/route", "abstraction.router/inventory.read", "operator-update"
	rules := []installationRule{{kept, resource}, {blocked, resource}}
	start := func() *runtimeRights {
		r := testRights(t, state)
		r.operators = []string{panel}
		if err := r.install([]string{kept, blocked}, rules); err != nil {
			t.Fatal(err)
		}
		return r
	}
	allowed := func(r *runtimeRights, program, action string) bool {
		t.Helper()
		peer, stop := connectPublisherApp(t, program)
		defer stop()
		return r.Require(context.Background(), peer, action, resource) == nil
	}

	r := start()
	subject := func(program string) rwire.Subject {
		return r.permissionRules(program, rules[:1])[0].Subject
	}
	if err := r.policy.Set(subject(chat), kept, resource, true); err != nil {
		t.Fatal(err)
	}
	if !allowed(r, panel, kept) || !allowed(r, panel, blocked) || !allowed(r, chat, kept) {
		t.Fatal("the first build's permits do not decide")
	}
	if err := r.policy.Set(subject(panel), blocked, resource, false); err != nil {
		t.Fatal(err)
	}
	r.close()

	installPublisherApp(t, panel, publisherAppBuild(t, self, "panel-2"))
	installPublisherApp(t, chat, publisherAppBuild(t, self, "chat-2"))
	r = start()
	defer r.close()
	if !allowed(r, panel, kept) {
		t.Fatal("the first check after the update refused OA's own program")
	}
	if !allowed(r, panel, kept) {
		t.Fatal("the second check after the update refused OA's own program")
	}
	if allowed(r, panel, blocked) {
		t.Fatal("the update lifted a block the person set")
	}
	if allowed(r, chat, kept) {
		t.Fatal("another app's new image kept the earlier image's permit")
	}
}
