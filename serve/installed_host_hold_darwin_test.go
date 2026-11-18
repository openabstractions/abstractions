//go:build darwin && cgo

package main

import (
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The Claude bundle this Mac registers is held through Launch Services and
// its subject; a wrong signing identifier leaves the host absent.
func TestBundleHostConnectsThroughLaunchServices(t *testing.T) {
	host := &registrationwire.AgentHost{BundleID: "com.anthropic.claudefordesktop", Program: "Contents/MacOS/Claude", Signer: "publisher:Q6L2SF6YDW/com.anthropic.claudefordesktop"}
	held, source, err := holdManifestConnectHost(t.Context(), host)
	if err != nil {
		t.Skipf("no Claude bundle held on this Mac: %v", err)
	}
	if !source.signed() || source.Code.TeamID != "Q6L2SF6YDW" || source.Program != held.Program {
		t.Fatalf("source %+v", source)
	}
	if err := held.Recheck(t.Context()); err != nil {
		t.Fatalf("Recheck: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := held.Recheck(t.Context()); err == nil {
		t.Fatal("Recheck after Close passed")
	}
	wrong := *host
	wrong.Signer = "publisher:Q6L2SF6YDW/com.example.other"
	if got, _, err := holdManifestConnectHost(t.Context(), &wrong); err == nil || got != nil {
		t.Fatalf("wrong identifier held %v", got)
	}
	windows := *host
	windows.Signer = "authenticode-dn-sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"
	if got, _, err := holdManifestConnectHost(t.Context(), &windows); err == nil || got != nil {
		t.Fatalf("Windows key held %v", got)
	}
}
