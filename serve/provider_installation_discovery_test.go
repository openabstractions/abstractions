package main

import (
	"context"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// A shipped engine's declaration that the installation places while the
// runtime runs registers when it appears, enabled and without the Keep
// (RULING-2026-12-05-shipped-engine-discovery).
func TestShippedInstallationDeclarationRegistersWhenItAppears(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	stage := t.TempDir()
	if err := os.Mkdir(filepath.Join(stage, oasetup.InstallationDeclarationsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	name := shippedFixtureProgram("lemonaded.exe")
	copyProgram(t, self, filepath.Join(stage, name))
	machine := installedPerMachineAt(t, trustedpathtest.PlaceTree(t, stage))
	p.installation = filepath.Join(machine, oasetup.InstallationDeclarationsDir)
	program := filepath.Join(machine, name)
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The wait ends with its own sentence before the test's own deadline.
	ctx, cancel := context.WithCancel(t.Context())
	if deadline, ok := t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(time.Until(deadline)*19/20))
	}
	defer cancel()
	p.followInstallationDiscovery(ctx)
	defer func() {
		(*p.installationWatch.Load())()
		p.installationDiscovery.Load().Stop()
	}()
	passes := make(chan struct{}, 1)
	p.installationDiscovery.Load().After = func() {
		select {
		case passes <- struct{}{}:
		default:
		}
	}
	declarations := t.TempDir()
	registry3WriteLegacy(t, declarations, registry3LegacyFile("lemonade-image", program))
	trustedpathtest.PlaceInto(t, p.installation, declarations)
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "lemonade-image"}
	for pass := 0; ; pass++ {
		rows, _, _, _, _, err := d.programRegistrations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) }); i >= 0 {
			if rows[i].State != registration.StateEnabled || rows[i].Source != registration.SourceInstallation {
				t.Fatal("the shipped engine registered waiting or off", rows[i])
			}
			return
		}
		select {
		case <-passes:
		case <-ctx.Done():
			t.Fatalf("the shipped engine never registered: %d discovery passes after its declaration appeared "+
				"left no %s registration; the lines above say why its image was refused", pass, "lemonade-image")
		}
	}
}

// copyProgram places a disposable image of from at to. A link to a running
// image cannot be removed on Windows.
func copyProgram(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
