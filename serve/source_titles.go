package main

import (
	"context"
	"log/slog"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// sourceTitleOn is sourceTitle reading on ctx.
func (r *runtimeRights) sourceTitleOn(ctx context.Context) func(string) string {
	return func(name string) string { return r.sourceTitle(ctx, name) }
}

// sourceTitle is the name a person reads for a model source in permission
// words (product.SourceTitle). r may be nil. A registration or app title that
// could not be read on ctx leaves the registrations unreadable.
func (r *runtimeRights) sourceTitle(ctx context.Context, name string) string {
	registered := product.SourceRegistrations{Unreadable: true}
	if r != nil && r.sourceRegistrations != nil {
		var unread error
		var apps product.AppTitles
		if r.sourceAppTitles != nil {
			apps = r.sourceAppTitles(ctx, func(err error) { unread = err })
		}
		sources, ok := r.sourceRegistrations(ctx)
		if ok {
			registered = product.RegisteredSources(sources, apps)
		}
		if unread != nil {
			slog.Warn("runtime: an app that registered a model source could not be read", "source", name, "error", unread)
			registered = product.SourceRegistrations{Unreadable: true}
		} else if ok {
			r.sourceTitleMemory.Remember(product.ProvenSourceTitles(sources, apps))
		}
	}
	return product.SourceTitle(name, registered)
}

// sourceRegistrations is every declaration that is not turned off as a
// source registration: its product standing, and for a hosted service its
// declarer word and whether it binds its preset exactly. A declarer that
// could not be read on ctx reports false.
func (p *runtimeProviders) sourceRegistrations(ctx context.Context) ([]product.SourceRegistration, bool) {
	p.mu.Lock()
	files, _, err := p.readCached()
	p.mu.Unlock()
	if err != nil {
		return nil, false
	}
	out := make([]product.SourceRegistration, 0, len(files))
	for _, f := range files {
		if f.Disabled {
			continue
		}
		source := product.SourceRegistration{Name: f.Declaration.Name, Program: f.Declaration.Program, DeclaredBy: f.DeclaredBy, Shipped: p.shippedProvider(f)}
		if h := f.Declaration.Host; h != nil && h.Hosted {
			declarer, err := p.hostDeclarer(ctx, f)
			if err != nil {
				slog.Warn("runtime: a hosted service's declarer could not be read", "source", f.Declaration.Name, "error", err)
				return nil, false
			}
			source.Hosted, source.Declarer = true, declarer
			source.Exact = product.HostedService(f.Declaration.Name, true, h.Base, h.Kind, h.Credential)
		}
		out = append(out, source)
	}
	return out, true
}
