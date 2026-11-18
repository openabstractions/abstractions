package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// A shipped engine's declaration that the installation places while the
// runtime runs registers when it appears, enabled and without the Keep
// (RULING-2026-12-05-shipped-engine-discovery).
func TestShippedInstallationDeclarationRegistersWhenItAppears(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	machine := installedPerMachine(t)
	p.installation = filepath.Join(machine, installationDeclarationsDir)
	if err := os.Mkdir(p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(machine, shippedFixtureProgram("lemonaded.exe"))
	copyProgram(t, self, program)
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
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
	registry3WriteLegacy(t, p.installation, registry3LegacyFile(product.Lemonade, program))
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: product.Lemonade}
	for {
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
			t.Fatal("the shipped engine never registered")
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
