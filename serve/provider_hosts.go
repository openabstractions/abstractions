package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// A host declaration is a foreign HTTP engine in the runtime's one directory
// of programs: the fields abstraction.inference/operator@1 HostEntry carries,
// under the facade registry's role host (facade CONTRACT.md FAC-R6). The
// operator adds one through AddHost, a product declares one from its own
// record (INF-H1), and the installation declares OA providers it actually ships.

// providerHost is a host declaration's engine, as kept on disk.
type providerHost struct {
	Base       string             `json:"base"`
	Kind       string             `json:"kind"`
	Hosted     bool               `json:"hosted"`
	Credential string             `json:"credential,omitempty"`
	Ceiling    *inference.Ceiling `json:"ceiling,omitempty"`
}

func hostOf(h *wire.DeclarationHost) *providerHost {
	if h == nil {
		return nil
	}
	out := &providerHost{Base: h.Base, Kind: h.Kind, Hosted: h.Hosted, Credential: h.Credential}
	if c := h.Ceiling; c != nil {
		out.Ceiling = &inference.Ceiling{TokensPerDay: c.TokensPerDay, MicrosPerDay: c.MicrosPerDay, RequestsPerDay: c.RequestsPerDay,
			ImagesPerDay: c.ImagesPerDay, AudioSecondsPerDay: c.AudioSecondsPerDay, CharactersPerDay: c.CharactersPerDay}
	}
	return out
}

func (h *providerHost) wire() *wire.DeclarationHost {
	if h == nil {
		return nil
	}
	out := &wire.DeclarationHost{Base: h.Base, Kind: h.Kind, Hosted: h.Hosted, Credential: h.Credential}
	if c := h.Ceiling; c != nil {
		out.Ceiling = &wire.DeclarationCeiling{TokensPerDay: c.TokensPerDay, MicrosPerDay: c.MicrosPerDay, RequestsPerDay: c.RequestsPerDay,
			ImagesPerDay: c.ImagesPerDay, AudioSecondsPerDay: c.AudioSecondsPerDay, CharactersPerDay: c.CharactersPerDay}
	}
	return out
}

// hostDeclaration is the declaration a host entry is kept as. profiles are
// its profile:<name> resources, the form a remote declaration already uses.
func hostDeclaration(entry iwire.HostEntry) providerDeclaration {
	d := providerDeclaration{Name: entry.Name, Arguments: []string{}, Contracts: []string{}, Transport: transportHTTP,
		Activation: wire.ActivationAttach.String(), Role: wire.DeclarationRoleHost.String(),
		Host: &providerHost{Base: entry.Base, Kind: entry.Kind, Hosted: entry.Hosted, Credential: entry.Credential}}
	if c := entry.Ceiling; c != nil {
		limit := ceilingOf(c)
		d.Host.Ceiling = &limit
	}
	for _, profile := range entry.Profiles {
		d.Resources = append(d.Resources, "profile:"+profile)
	}
	return d
}

// hostEntry is the HostEntry a host declaration reports, with the profiles
// its wire defaults to when it names none.
func (f providerFile) hostEntry() iwire.HostEntry {
	d := f.Declaration
	h := d.Host
	entry := iwire.HostEntry{Name: d.Name, Hosted: h.Hosted, Kind: h.Kind, Base: h.Base, Credential: h.Credential, DeclaredBy: f.DeclaredBy}
	entry.Profiles = entryProfiles(h.Hosted, h.Kind, h.Base, d.resources("profile"))
	if c := h.Ceiling; c != nil {
		entry.Ceiling = ceilingLimit(*c)
	}
	return entry
}

// routerHost is the router host of a host declaration.
func (f providerFile) routerHost(aliases ...func(context.Context, string, string, string) ([]string, error)) (*router.Host, error) {
	d := f.Declaration
	h := d.Host
	if h == nil {
		return nil, fmt.Errorf("providers: %s declares role host without an engine", d.Name)
	}
	var out *router.Host
	if h.Hosted {
		out = router.NewHosted(d.Name, h.Base, h.Kind, h.Credential)
	} else {
		var lookup func(context.Context) ([]string, error)
		if len(aliases) > 0 && aliases[0] != nil {
			bindingID, kind, base, eligible := f.bindingID(), h.Kind, h.Base, aliases[0]
			lookup = func(ctx context.Context) ([]string, error) { return eligible(ctx, bindingID, kind, base) }
		}
		var err error
		out, err = router.NewLocal(h.Kind, h.Base, lookup)
		if err != nil {
			return nil, err
		}
	}
	// A declaration that names no profile keeps the ones its wire serves.
	if profiles := d.resources("profile"); len(profiles) > 0 {
		out.Profiles = profiles
	}
	if h.Hosted {
		out.Profiles = entryProfiles(true, h.Kind, h.Base, out.Profiles)
	}
	out.DeclaredBy = f.DeclaredBy
	out.BindingID = f.bindingID()
	return out, nil
}

// productHostFiles promotes live servers from the products' recorded endpoint
// candidates (INF-H1). Read-only probes and the shared bounded router survey
// supply the snapshot; no discovered declaration is written to disk.
func productHostFiles(ctx context.Context, report func(error), snapshot func() ([]router.HostState, time.Time), own func(string) bool) ([]providerFile, time.Time) {
	var out []providerFile
	readings, observed := declaredLocalHosts(ctx, report, snapshot, own)
	for _, reading := range readings {
		h := reading.Host
		entry := iwire.HostEntry{Name: h.Name, Kind: h.Name, Base: h.Base, Profiles: h.Profiles}
		out = append(out, providerFile{Version: providerFileVersion, Declaration: hostDeclaration(entry),
			DeclaredBy: h.DeclaredBy, Source: declarationSourceProduct, ProductPresence: reading.Presence, ProductProgram: reading.Program})
	}
	return out, observed
}

// Canonical records retain registration intent and receiver epochs. Native
// product evidence remains an ephemeral observation of the complete producer
// declaration and owner, revalidated by the engine transport on each request.
func (p *runtimeProviders) withCurrentProductObservations(canonical []providerFile) []providerFile {
	p.productsMu.Lock()
	var current []providerFile
	if age := time.Since(p.productAt); p.productHas && age >= 0 && age < productDeclarationAge {
		current = slices.Clone(p.product)
	}
	p.productsMu.Unlock()
	out := slices.Clone(canonical)
	for i := range out {
		out[i].ProductPresence, out[i].ProductProgram = "", ""
		if out[i].Source != declarationSourceProduct {
			continue
		}
		for _, observed := range current {
			if observed.Source != declarationSourceProduct || observed.Generation != "" || observed.ProductPresence != "verified" || observed.ProductProgram == "" {
				continue
			}
			// Only the receiver-owned epoch differs from this product's empty
			// producer generation. bindingID compares every static declaration
			// field, Version, DeclaredBy and DeclaredAt together.
			descriptor := out[i]
			descriptor.Generation = ""
			if descriptor.bindingID() == observed.bindingID() {
				out[i].ProductPresence, out[i].ProductProgram = observed.ProductPresence, observed.ProductProgram
				break
			}
		}
	}
	return out
}

// hostFiles is every host declaration in name order, disabled ones included.
func (p *runtimeProviders) hostFiles() []providerFile {
	return p.hostFilesObserved(context.Background(), nil)
}

func (p *runtimeProviders) hostFilesObserved(ctx context.Context, evidence *providerReadEvidence) []providerFile {
	if ctx.Err() != nil {
		return nil
	}
	p.productDeclarationsContext(ctx)
	files, _, _, err := p.readWithDisabledObservedContext(ctx, true, evidence, evidence != nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		p.invalidateHostBindings()
		evidence.markIncomplete()
		p.report(err)
		return nil
	}
	var out []providerFile
	for _, f := range files {
		if f.Declaration.role() == wire.DeclarationRoleHost {
			out = append(out, f)
		}
	}
	return out
}

// hostRouterHosts is the router hosts of every enabled host declaration.
func (p *runtimeProviders) hostRouterHosts() []*router.Host {
	return p.hostRouterHostsObserved(context.Background(), nil)
}

func (p *runtimeProviders) hostRouterHostsObserved(ctx context.Context, evidence *providerReadEvidence) []*router.Host {
	var out []*router.Host
	aliases := p.hostAliases
	if survey := startupHostSurveyFrom(ctx); survey != nil && aliases != nil {
		readAliases := aliases
		aliases = func(call context.Context, bindingID, kind, base string) ([]string, error) {
			call, release := survey.bind(call)
			defer release()
			return readAliases(call, bindingID, kind, base)
		}
	}
	for _, f := range p.hostFilesObserved(ctx, evidence) {
		if f.Disabled {
			continue
		}
		h, err := f.routerHost(aliases)
		if err != nil {
			evidence.markIncomplete()
			p.report(err)
			continue
		}
		out = append(out, h)
	}
	return out
}

// currentHostBinding reads operator generations and explicit disabled state at
// every adapter boundary. Product declarations retain the shared discovery
// snapshot, bounded by productDeclarationAge or invalidated by forgetProducts.
// A refreshed Host pointer alone cannot preserve a withdrawn operator generation.
func (p *runtimeProviders) currentHostBinding(ctx context.Context, bindingID, kind, base string) bool {
	if p == nil || ctx.Err() != nil || bindingID == "" || kind == "" || base == "" {
		return false
	}
	matches := 0
	for _, file := range p.hostFilesObserved(hostSurveyRegistryContext(ctx), nil) {
		host := file.Declaration.Host
		if !file.Disabled && host != nil && !host.Hosted && host.Kind == kind && host.Base == base && file.bindingID() == bindingID {
			matches++
		}
	}
	return matches == 1
}

// hostStates is the registry reading of every host declaration: the router's
// last survey of the engine, or disabled for one an operator withdrew.
func (p *runtimeProviders) hostStates(files []providerFile) []wire.DeclarationState {
	reading := p.hostReadings()
	out := []wire.DeclarationState{}
	for _, f := range files {
		if f.Declaration.role() != wire.DeclarationRoleHost {
			continue
		}
		state := wire.DeclarationState{Declaration: f.Declaration.wire(), DeclaredBy: f.DeclaredBy, DeclaredUnixMs: f.DeclaredAt,
			Role: wire.DeclarationRoleHost, Described: []wire.ServiceState{}}
		switch s, surveyed := reading[f.Declaration.Name]; {
		case f.Disabled:
			state.Readiness, state.Why = wire.DeclarationReadinessDisabled, f.disabledReason()
		case !surveyed:
			state.Readiness, state.Why = wire.DeclarationReadinessUnreachable, "host:not surveyed yet"
			state.Host = &wire.HostReading{Why: "not surveyed yet"}
		case s.Up:
			state.Readiness = wire.DeclarationReadinessReady
			state.Host = &wire.HostReading{Up: true, Why: s.Why}
			if f.Source == declarationSourceProduct && (f.ProductPresence == "verified" || f.ProductPresence == "unverified") {
				state.Why = "host:presence_" + f.ProductPresence
				if state.Host.Why != "" {
					state.Host.Why += "; "
				}
				state.Host.Why += "program presence " + f.ProductPresence
			}
		default:
			state.Readiness, state.Why = wire.DeclarationReadinessUnreachable, "host:"+s.Why
			state.Host = &wire.HostReading{Why: s.Why}
		}
		out = append(out, state)
	}
	return out
}

// hostReadings is the router's latest state of each host it holds.
func (p *runtimeProviders) hostReadings() map[string]router.HostState {
	out := map[string]router.HostState{}
	if p.routerHostStates == nil {
		return out
	}
	for _, s := range p.routerHostStates() {
		out[s.Host] = s
	}
	return out
}

// newHostFile is a host declaration a caller's entry becomes.
func newHostFile(entry iwire.HostEntry, declaredBy string) providerFile {
	entry.Profiles = entryProfiles(entry.Hosted, entry.Kind, entry.Base, entry.Profiles)
	return providerFile{Version: providerFileVersion, Declaration: hostDeclaration(entry), DeclaredBy: declaredBy,
		DeclaredAt: time.Now().UnixMilli(), Source: declarationSourceOperator}
}
