package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// keptCommandFixture is the native gateway fixture behind the production
// single-application loader over a kept @3 declaration: the manifest
// declares note.read and note.write, and the application serves note.read
// and the undeclared note.secret. The CLI's applications@3 client is the
// fixture's own authenticated client.
func keptCommandFixture(t *testing.T) *applicationV3GatewayFixture {
	t.Helper()
	f := newApplicationV3GatewayFixture(t)
	ctx := t.Context()
	f.manifest.Offers.Commands = []appmodel.DeclaredCommand{
		{Name: "note.read", Class: appmodel.CommandClassRead},
		{Name: "note.write", Class: appmodel.CommandClassEdit},
	}
	f.description.Commands = append(f.description.Commands, appmodel.CommandSpec{Name: "note.secret", Class: appmodel.CommandClassRead, Title: "Secret", InputSchema: `{}`, OutputSchema: `{}`, Targets: []string{}})
	d := f.g.directory
	d.mu.Lock()
	lease, found := d.instances[f.instance]
	d.mu.Unlock()
	if !found {
		t.Fatal("the fixture's announced lease is missing")
	}
	if out := d.remove(ctx, f.subject, "fixture"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	if err := d.attachApplicationV3(ctx, f.g.decoder); err != nil {
		t.Fatal(err)
	}
	display, file := registration1459File(t, "fixture", f.subject.Program, f.manifest.Title)
	file.Raw = registrationwire.EncodeManifest(f.manifest)
	file.Digest = applicationV3Hash(file.Raw)
	file.Accepted, file.Verified = registrationTime(d.now()), registrationTime(d.now())
	if out := d.publishApplicationV3(ctx, display, file, "operator", ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	revision := d.v3.entries["fixture"].Revision
	f.s.bindMu.Lock()
	f.s.binding.manifestRevision = revision
	f.s.bindMu.Unlock()
	d.mu.Lock()
	d.instances[f.instance] = lease
	d.mu.Unlock()
	f.g.load = func(ctx context.Context, peer *identity.Peer, name string) (*applicationV3Kept, error) {
		k, err := f.g.loadDeclaration(ctx, peer, name)
		if err == nil {
			k.recheck = func(context.Context) error { return nil }
		}
		return k, err
	}
	previous := applicationsV3Client
	applicationsV3Client = func(context.Context, *client.Machine) (*applications.ApplicationsClient, error) {
		return f.client(10 * time.Second), nil
	}
	t.Cleanup(func() { applicationsV3Client = previous })
	return f
}

func runAppsCLI(t *testing.T, run func([]string, io.Writer, io.Writer) error, args ...string) (string, string, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := run(append(args, "--endpoint", unreachableEndpoint(t), "--timeout", "20s"), &out, &diagnostics)
	return out.String(), diagnostics.String(), err
}

// The development loop of ruling 2026-11-24 item 28 through the native
// applications@3 gateway: commands lists what the kept manifest declares
// and the instance serves, call runs one, an undeclared served command
// refuses without reaching the application. The runtime record app check
// reads for that command is tested on the runtime (app_check_runtime_record_windows_test.go).
func TestApplicationsCommandsAndCallAgainstTheGateway(t *testing.T) {
	f := keptCommandFixture(t)

	out, _, err := runAppsCLI(t, applicationsCommand, "commands", "fixture", "--json")
	if err != nil {
		t.Fatalf("commands: %v %s", err, out)
	}
	var listed applicationCommandsOutput
	if err := json.Unmarshal([]byte(out), &listed); err != nil || listed.Outcome != "page" || listed.Instance != f.instance || len(listed.Commands) != 1 || listed.Commands[0].Name != "note.read" || listed.Commands[0].Class != "read" {
		t.Fatalf("commands lists the declared, served command alone: %v %s", err, out)
	}
	out, _, err = runAppsCLI(t, applicationsCommand, "commands", "fixture")
	if err != nil || !strings.HasPrefix(out, "COMMAND") || !strings.Contains(out, "note.read") || strings.Contains(out, "note.secret") {
		t.Fatalf("commands table: %v %q", err, out)
	}
	t.Logf("applications commands fixture:\n%s", out)

	out, _, err = runAppsCLI(t, applicationsCommand, "call", "fixture", "note.read", "{}", "--idempotency-key", "k1")
	if err != nil || !strings.HasPrefix(out, "applied note.read; revision r1") || f.effects.Load() != 1 {
		t.Fatalf("call note.read: %v %q effects=%d", err, out, f.effects.Load())
	}
	t.Logf("applications call fixture note.read {}: %s", out)
	args := filepath.Join(t.TempDir(), "args.json")
	if err := os.WriteFile(args, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err = runAppsCLI(t, applicationsCommand, "call", "fixture", "note.read", "--args-file", args, "--instance", f.instance, "--json")
	var called applicationCallOutput
	if err != nil || json.Unmarshal([]byte(out), &called) != nil || called.Outcome != "applied" || called.Command != "note.read" || len(called.Answer) == 0 {
		t.Fatalf("call with --args-file: %v %s", err, out)
	}
	t.Logf("applications call --json: %s", out)
	_, _, err = runAppsCLI(t, applicationsCommand, "call", "fixture", "note.secret")
	exit := assertExit(t, err, oasetup.ExitRefusedCall, "call of a served command the manifest does not declare")
	if !strings.Contains(exit.Error(), "manifest:note.secret") {
		t.Fatalf("undeclared call refusal names the manifest: %v", exit)
	}
	t.Logf("applications call fixture note.secret: exit %d: %v", exit.Code, exit)
	if f.effects.Load() != 2 {
		t.Fatalf("the undeclared call reached the application: effects=%d", f.effects.Load())
	}
}

// Without --instance, a withdrawn application has no live instance to use.
func TestApplicationsCommandsNeedALiveInstance(t *testing.T) {
	f := keptCommandFixture(t)
	d := f.g.directory
	d.mu.Lock()
	delete(d.instances, f.instance)
	d.mu.Unlock()
	_, _, err := runAppsCLI(t, applicationsCommand, "commands", "fixture")
	exit := assertExit(t, err, oasetup.ExitUnavailable, "commands without a live instance")
	if !strings.Contains(exit.Error(), "no live instance") {
		t.Fatalf("sentence: %v", exit)
	}
}
