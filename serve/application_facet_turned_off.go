package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// facetTurnOff is one program facet (a provider) the person turned off.
// Program, FileKey and Image are the keys a call's program is compared
// with; Registration names the program's registration and At is display
// data.
type facetTurnOff struct {
	Facet        string    `json:"facet"`
	Registration string    `json:"registration"`
	Program      string    `json:"program"`
	FileKey      string    `json:"file_key,omitempty"`
	Image        string    `json:"image,omitempty"`
	At           time.Time `json:"at"`
}

// followFacetTurnOff keeps the facet records in step with the person's
// Turn off and Turn on of a provider. SetEnabled changes every provider of
// the registration, so Turn off writes a record for each of them and Turn on
// removes each of them. Only a change the Panel's operator made counts. It
// returns an error when a Turn off could not be recorded; the caller then
// turns the provider on again.
func (d *applicationDirectory) followFacetTurnOff(ctx context.Context, caller inference.Subject, facet registration.FacetReference, enabled bool) error {
	if d == nil || d.v3 == nil || facet.Kind != registration.FacetKindProvider || d.operator == nil || !d.operator(caller.Program) {
		return nil
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil {
		slog.Warn("applications: a provider's Turn off or Turn on was not recorded", "facet", facet.Name, "error", err)
		if enabled {
			return nil
		}
		return err
	}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) })
	names := map[string]bool{facet.Name: true}
	key := ""
	if i >= 0 {
		key = rows[i].Key
		for _, provider := range rows[i].Spec.Providers {
			names[provider.Name] = true
		}
	}
	// A record matches by registration and provider name; by name alone
	// only once its registration is gone.
	matches := func(f facetTurnOff) bool { return names[f.Facet] && (key == "" || f.Registration == key) }
	if enabled {
		if err := d.v3.editRemovals(ctx, func(all *applicationRemovals) error {
			all.Facets = slices.DeleteFunc(all.Facets, matches)
			return nil
		}); err != nil {
			slog.Warn("applications: the Turn off record of a provider was not removed", "facet", facet.Name, "error", err)
		}
		return nil
	}
	if i < 0 {
		slog.Warn("applications: a provider's Turn off names no listed registration; it was not recorded", "facet", facet.Name)
		return errors.New("applications: the provider's registration is not listed")
	}
	template := facetTurnOff{Registration: rows[i].Key, Program: identity.NormalizeSubjectProgram(rows[i].Spec.Program), At: time.Now().UTC()}
	if d.lockRead(ctx) {
		source := d.v3.programSources[rows[i].Key]
		d.mu.RUnlock()
		template.FileKey, template.Image = source.FileKey, source.ImageSHA256
	}
	if err := d.v3.editRemovals(ctx, func(all *applicationRemovals) error {
		all.Facets = slices.DeleteFunc(all.Facets, matches)
		for _, provider := range rows[i].Spec.Providers {
			record := template
			record.Facet = provider.Name
			all.Facets = append(all.Facets, record)
		}
		if len(all.Facets) > applicationRemovalsBound {
			return errRemovalsBound
		}
		return nil
	}); err != nil {
		slog.Warn("applications: a provider's Turn off was not recorded", "facet", facet.Name, "error", err)
		return err
	}
	return nil
}

// dropWithdrawnFacetRecords removes the facet records of registrations that
// no longer exist, so a withdrawn registration takes its records with it.
func (d *applicationDirectory) dropWithdrawnFacetRecords(ctx context.Context) {
	if d == nil || d.v3 == nil {
		return
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil {
		slog.Warn("applications: the Turn off records of a withdrawn registration were kept", "error", err)
		return
	}
	live := map[string]bool{}
	for _, row := range rows {
		live[row.Key] = true
	}
	if err := d.v3.editRemovals(ctx, func(all *applicationRemovals) error {
		all.Facets = slices.DeleteFunc(all.Facets, func(f facetTurnOff) bool { return !live[f.Registration] })
		return nil
	}); err != nil {
		slog.Warn("applications: the Turn off records of a withdrawn registration were kept", "error", err)
	}
}

// liveProviderHolders reports, for the program file, the provider facets
// that are on and the provider facets the person turned off that are
// registered and off. The caller holds the directory's read lock.
func (d *applicationDirectory) liveProviderHoldersLocked(program, key string, off map[string]bool) (on bool) {
	for _, name := range d.v3.programKeys() {
		record, ok := d.v3.programRecord(name)
		source, has := d.v3.programSources[name]
		if !ok || !has || !applicationRegistrationPrograms(source.Program, program, source.FileKey, key) {
			continue
		}
		for _, facet := range record.Spec.Providers {
			condition := registrationConditionOf(d.v3, name, registration.FacetReference{Kind: registration.FacetKindProvider, Name: facet.Name})
			if !condition.Disabled || !off[facet.Name] {
				on = true
			}
		}
	}
	return on
}
