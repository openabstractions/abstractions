package main

import (
	"context"
	"path/filepath"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestBoxedJobCredentialUseFollowsTheBoxThenItsApp: a boxed job's credential
// use decides on its bound subject as RIGHTS-B1 decides: no account default;
// a rule on the app's image or on another app's boxes decides nothing; a
// box:<app> permit lets it use the credential; the box's own deny overrides
// that permit. The legacy scope inversion never maps a scope to a box (box
// admission ruling §7).
func TestBoxedJobCredentialUseFollowsTheBoxThenItsApp(t *testing.T) {
	state := t.TempDir()
	r := testRights(t, state)
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "box-credentials"})
	if err != nil {
		t.Fatal(err)
	}
	c := &runtimeCredentials{runtimeRights: r, holder: holder, host: &credservice.Host{}}
	c.host.Authorization = credservice.AuthorizationConfig{Admit: c.admitScoped, Quiet: c.checkScoped, Legacy: c.checkLegacy}
	r.configure(&host.Options{Credentials: c.host, OnError: func(err error) { t.Error(err) }}, nil)
	if err := r.install(append(append([]string{}, firstUseActions...), cwire.ResourceActions...), nil); err != nil {
		t.Fatal(err)
	}
	operator := cwire.Subject{Account: r.owner, Program: r.operators[0]}
	if v := holder.Store(operator, "", cwire.Registration{Name: "hf", Kind: "bearer", Scope: cwire.Scope{Targets: []string{"huggingface.co"}, Consumers: []string{downloadserve.CredentialConsumer}}, Secret: []byte("BOX_FIXTURE_HF")}); v.Outcome != cwire.StoreOutcomeStored {
		t.Fatalf("store hf: %s", v.Outcome)
	}
	const box = "box:node-app/0123456789abcdef"
	image := filepath.Join(t.TempDir(), "node.exe")
	ctx := context.Background()
	use := func() bool {
		t.Helper()
		subject := acceptanceprovider.AuthenticatedSubject{AccountKind: "windows", Account: r.owner, Executable: box, Program: box}
		headers, err := c.ApplySubjectCredential(ctx, subject, "hf", "huggingface.co")
		return err == nil && headers["Authorization"] != ""
	}
	set := func(program string, permit bool) {
		t.Helper()
		if err := r.policy.Set(rwire.Subject{Account: r.owner, Program: program}, credentials.ActionApply, credentials.ResourceFor("hf"), permit); err != nil {
			t.Fatalf("rule for %s: %v", program, err)
		}
	}
	if use() {
		t.Fatal("a box used a credential with no rule")
	}
	set(image, true)
	set("box:other-app", true)
	if use() {
		t.Fatal("a rule on the app's image or another app's boxes let a box use the credential")
	}
	set("box:node-app", true)
	if !use() {
		t.Fatal("the app's box rule did not let its box use the credential")
	}
	// The legacy scope route maps no scope to a box, even one with its own
	// exact rule.
	set(box, true)
	scope, err := host.OwnerProgramScope("windows", r.owner, box)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ApplyCredential(ctx, scope, "hf", "huggingface.co"); err == nil {
		t.Fatal("a box's job scope decided a credential use")
	}
	set(box, false)
	if use() {
		t.Fatal("the box's own deny did not override its app's permit")
	}
}
