package main

import (
	"context"
	"log"
	"slices"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// sourceAddress is the address a saved permission names for a kept image.
func sourceAddress(s applicationV3Source) (string, bool) {
	return identity.ProgramAddress(identity.ProgramFacts{Path: s.Program, Code: s.Code, Proof: s.Proof})
}

// nameAgentHostsLocked sets host on the row of the helper whose declared host
// the runtime holds, to the registered app whose program has the held host's
// address and signer. A host record that does not read, or no registered app
// at that address, leaves every row as it is. The caller holds d.mu.
func (d *applicationDirectory) nameAgentHostsLocked(ctx context.Context, rows []applications.ApplicationConnection) {
	helper := catalogueAgentApplication
	if helper == "" || d.v3 == nil {
		return
	}
	if _, ok := d.v3.entries[helper]; !ok {
		return
	}
	marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		log.Printf("applications: the Apps page reads no host for %s: %v", helper, err)
		return
	}
	held, err := readCatalogueCompanion(ctx, d.dir, helper, marks[helper])
	if err != nil {
		log.Printf("applications: the Apps page reads no host for %s: %v", helper, err)
		return
	}
	if held.Reference == "" {
		return
	}
	want, ok := sourceAddress(held.Image)
	if !ok {
		return
	}
	names := make([]string, 0, len(d.v3.entries))
	for name := range d.v3.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		source := d.v3.files[name].Source
		if name == helper || source.Code.Subject != held.Image.Code.Subject {
			continue
		}
		if got, ok := sourceAddress(source); !ok || got != want {
			continue
		}
		for i := range rows {
			if rows[i].Application == helper {
				rows[i].Host = name
			}
		}
		return
	}
}
