package main

import (
	"errors"
	"testing"
)

// The runtime's credentials (wrap@1) reach a model host only when its
// program is an installed package's program that declares the name and
// carries the runtime's own signer or stands in a folder only an
// administrator can write. A package of another publisher with general
// standing under the name modelhost gets no credentials and borrows like
// every engine the runtime starts (ruling 2026-12-29, borrow §1).
func TestRuntimeCredentialsGoOnlyToTheRuntimesKin(t *testing.T) {
	p, _, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	program := placePackage(t, tools, "llamacpp", self, packageDeclaration(modelHostName, "llamacpp-provider.exe"))
	*signed = append(*signed, program)
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	savedSigner, savedMachine := standingSameSigner, integrationMachineCheck
	t.Cleanup(func() { standingSameSigner, integrationMachineCheck = savedSigner, savedMachine })
	borrow := &runtimeBorrow{providers: p}
	for _, c := range []struct {
		name            string
		signer, machine bool
		want            bool
	}{
		{"another publisher's package", false, false, false},
		{"the runtime's signer", true, false, true},
		{"an unsigned program in an administrator-only folder", false, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			standingSameSigner = func(string) bool { return c.signer }
			integrationMachineCheck = func(string) error {
				if c.machine {
					return nil
				}
				return errors.New("a person can write this folder")
			}
			if !p.packageStanding(program, modelHostName) {
				t.Fatal("the package lost its general standing")
			}
			if got := len(keyWrapHosts(p)) == 1; got != c.want {
				t.Fatalf("wrap@1 host = %v, want %v", got, c.want)
			}
			if programs, _ := borrow.shippedPrograms(); len(programs) != 1 {
				t.Fatalf("borrow names = %v, want the package's program", programs)
			}
		})
	}
}
