package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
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

// declaredByStanding is the declarer 0.9.0 recorded on the model host
// declaration the runtime wrote itself, a word no caller can be bound to.
const declaredByStanding = "standing"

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
func (f providerFile) routerHost() (*router.Host, error) {
	d := f.Declaration
	h := d.Host
	if h == nil {
		return nil, fmt.Errorf("providers: %s declares role host without an engine", d.Name)
	}
	var out *router.Host
	if h.Hosted {
		out = router.NewHosted(d.Name, h.Base, h.Kind, h.Credential)
	} else {
		var err error
		out, err = router.NewLocal(h.Kind, h.Base)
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
		evidence.markIncomplete()
		p.failedHostRead(err)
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
	for _, f := range p.hostFilesObserved(ctx, evidence) {
		if f.Disabled {
			continue
		}
		h, err := f.routerHost()
		if h := p.outdatedIntegrationHost(ctx, f, err); h != nil {
			out = append(out, h)
			continue
		}
		if errors.Is(err, router.ErrUnknownLocalKind) {
			// A kind an earlier release routed stays declared and builds no
			// route; the rest of the read stays complete.
			if _, logged := p.unbuilt.LoadOrStore(f.Declaration.Name, true); !logged {
				p.report(fmt.Errorf("host %s builds no route: %w", f.Declaration.Name, err))
			}
			continue
		}
		if err != nil {
			p.report(err)
			continue
		}
		out = append(out, h)
	}
	return out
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

// hostDeclarer is who set up a host, from its published declared_by
// (product.HostDeclarer): the runtime itself and the Panel and Presenter
// images it admits
// are OpenAbstractions' own programs.
//
// The app lookup reads on ctx; one that could not be read returns its error.
func (p *runtimeProviders) hostDeclarer(ctx context.Context, f providerFile) (string, error) {
	own := func(path string) bool {
		if self, err := os.Executable(); err == nil && identity.SameSubjectProgram(self, path) {
			return true
		}
		component := ""
		if p != nil {
			component = p.declarerComponent(providerFile{DeclaredBy: path, Source: f.Source})
		}
		return product.OwnHostWriter(component)
	}
	var app func(string) string
	var unread error
	if p != nil && p.applicationForProgram != nil {
		app = func(program string) string {
			name, err := p.applicationForProgram(ctx, program)
			if err != nil {
				unread = err
			}
			return name
		}
	}
	declarer := product.HostDeclarer(f.DeclaredBy, own, app)
	if unread != nil {
		return "", unread
	}
	return declarer, nil
}

// outdatedIntegrationTitle is the name a person reads for app's integration.
func (p *runtimeProviders) outdatedIntegrationTitle(app string) string {
	title := ""
	if d := p.hostDirectory(); d != nil {
		title = d.applicationTitle(app)
	}
	if title == "" {
		title = app
	}
	return title
}

// outdatedIntegrationReason is what a request hears when only an integration
// too old for this runtime could have served it. Only a declaring program
// proven to be OpenAbstractions' own carries the OpenAbstractions name.
func outdatedIntegrationReason(ours bool, title string) string {
	if !ours {
		return "The connection between " + title + " and OpenAbstractions was made for an older version of OpenAbstractions. Install its current version, then try again."
	}
	if !strings.HasPrefix(title, "OpenAbstractions for ") {
		title = "OpenAbstractions for " + title
	}
	return title + " is too old for this version of OpenAbstractions. Install its current version, then try again."
}

// outdatedDeclarerOurs reports whether the registered program of app passes
// the trust check the protected names use: OpenAbstractions' release
// signature, a package catalogue's vouch, or a developer machine's own
// build. An unregistered app or an image whose signer cannot be read is not
// ours. The answer is kept per declaration and program image, its path,
// size and modification time; a new declaration or a replaced image is read
// again.
func (p *runtimeProviders) outdatedDeclarerOurs(ctx context.Context, declaration, app string) bool {
	program := ""
	if d := p.hostDirectory(); d != nil {
		program = d.applicationProgram(app)
	}
	if program == "" {
		return false
	}
	key := declaration + "\x00" + program
	if info, err := os.Stat(program); err == nil {
		key += fmt.Sprintf("\x00%d\x00%d", info.Size(), info.ModTime().UnixNano())
	}
	if v, ok := p.outdatedOurs.Load(key); ok {
		return v.(bool)
	}
	trust := p.outdatedTrust
	if trust == nil {
		trust = programImageTrust
	}
	err := trust(ctx, program)
	if ctx.Err() != nil {
		// A caller that ended during the read leaves no answer behind.
		return false
	}
	if err != nil && !errors.Is(err, oasetup.ErrImageUntrusted) {
		slog.Info("the signer of a too-old integration's program could not be read", "app", app, "error", err.Error())
	}
	p.outdatedOurs.Store(key, err == nil)
	return err == nil
}

// outdatedIntegrationHost is the reason-only router host for a declared
// local host of a kind this runtime no longer builds, from any source: an
// app's own declaration, or a host record an earlier release wrote. It is
// nil for any other declaration or error. It serves nothing and gives its
// reason when nothing else serves.
func (p *runtimeProviders) outdatedIntegrationHost(ctx context.Context, f providerFile, err error) *router.Host {
	h := f.Declaration.Host
	if !errors.Is(err, router.ErrUnknownLocalKind) || h == nil || h.Hosted {
		return nil
	}
	app, unregistered := p.outdatedDeclarer(ctx, f)
	if _, logged := p.unbuilt.LoadOrStore(f.Declaration.Name, true); !logged {
		slog.Warn("a declared host's kind is gone from this runtime and no provider is registered for it",
			"app", app, "kind", h.Kind, "source", f.Source, "missing", "provider registration")
	}
	var why string
	if unregistered {
		// A program that holds no registration borrows no app's title or
		// signer proof, even when its file name equals an app's name.
		why = outdatedIntegrationReason(false, app)
	} else {
		why = outdatedIntegrationReason(p.outdatedDeclarerOurs(ctx, f.Declaration.Name, app), p.outdatedIntegrationTitle(app))
	}
	return &router.Host{Name: f.Declaration.Name, Profiles: f.Declaration.resources("profile"), ReasonOnly: true,
		Unavailable: func() string { return why }}
}

// outdatedDeclarer is the registered app a too-old host declaration belongs
// to: its declared_by when that names an app or that app's program, a
// program's own file name when it holds no registration, and the host's own
// kind only for a row the runtime or an earlier release wrote. unregistered
// reports a program path that maps to no app.
func (p *runtimeProviders) outdatedDeclarer(ctx context.Context, f providerFile) (name string, unregistered bool) {
	by := f.DeclaredBy
	if d := p.hostDirectory(); d != nil && by != "" {
		if filepath.IsAbs(by) {
			name, err := d.applicationNameForProgram(ctx, by, true)
			if err != nil {
				slog.Warn("runtime: the app of a too-old host's program could not be read", "source", f.Declaration.Name, "error", err)
			}
			if name != "" {
				return name, false
			}
		} else if d.applicationTitle(by) != "" {
			return by, false
		}
	}
	if filepath.IsAbs(by) {
		// A program that holds no registration reads under its own file
		// name, never under the app of the kind it wrote.
		return filepath.Base(by), true
	}
	if by != "" && by != declaredByOperator && by != declaredByStanding {
		return by, false
	}
	return f.Declaration.Host.Kind, false
}
