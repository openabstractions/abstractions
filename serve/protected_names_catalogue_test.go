package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// A PC that 0.9.0 or a preview left with its helpers' registrations, and with
// no integration package installed: each name the catalogue's entries
// register stays protected with no machine integration folder present, and
// the image that held it keeps it with no question.
// TestCatalogueNameRefusedWithoutItsPackage refuses another image.
func TestFormerRegistrationKeepsCatalogueName(t *testing.T) {
	savedRoot := oasetup.IntegrationMachineRoot
	empty := t.TempDir()
	oasetup.IntegrationMachineRoot = func() string { return empty }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot = savedRoot })
	former := filepath.Join(t.TempDir(), "former.exe")
	d := &applicationDirectory{imageTrust: func(_ context.Context, program string, _ *oasetup.HeldApplicationManifest) error {
		if program == former {
			return nil
		}
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("not the package's image"))
	}}
	entries := integrations.All()
	if len(entries) == 0 {
		t.Fatal("the compiled catalogue lists no entry")
	}
	for _, e := range entries {
		if e.Application == "" {
			t.Fatalf("catalogue entry %s registers no name", e.Name)
		}
		if !protectedName(e.Application) {
			t.Fatalf("%s is not protected on a PC without its package", e.Application)
		}
		if err := d.protectedNameAdmits(t.Context(), nil, former, e.Application); err != nil {
			t.Fatalf("the former holder of %s lost it: %v", e.Application, err)
		}
	}
}
