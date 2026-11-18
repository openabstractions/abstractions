package main

import (
	"context"
	"slices"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// setupDeclaredNeeds is the titles of the enabled registered apps whose kept
// manifest declares a ModelNeed of modality, sorted. It reads the same
// permission-filtered applications@3 snapshot the Apps page reads
// (selectionRegistrationRows). The Catalog ticks a recommended picture model
// on arrival because an installed app declared that use; Setup names no app.
// Tests replace it.
var setupDeclaredNeeds = func(ctx context.Context, modality string) ([]string, error) {
	transport, err := appStopTransport(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := selectionRegistrationRows(applications.NewApplicationsClient(transport).Observe)
	if err != nil {
		return nil, err
	}
	return declaredNeedTitles(rows, modality), nil
}

// declaredNeedTitles is the titles of rows' application facets whose
// manifest declares a ModelNeed of modality. A pending, disabled or shadowed
// registration declares nothing here.
func declaredNeedTitles(rows []registrationwire.Registration, modality string) []string {
	titles := []string{}
	for i := range rows {
		row := &rows[i]
		if row.State != registrationwire.StateEnabled || row.ShadowedBy != nil {
			continue
		}
		for _, facet := range row.Spec.Applications {
			manifest, _, ok := nativeApplicationFacet(row, facet.Name)
			if !ok || !slices.ContainsFunc(manifest.Needs.Models, func(n registrationwire.ModelNeed) bool { return n.Modality == modality }) {
				continue
			}
			title := shownAppTitle(facet.Name, manifest.Title, row.Spec.Program)
			if title == "" {
				title = facet.Name
			}
			if !slices.Contains(titles, title) {
				titles = append(titles, title)
			}
		}
	}
	slices.Sort(titles)
	return titles
}
