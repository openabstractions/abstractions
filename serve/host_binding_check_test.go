package main

import "context"

// currentHostBinding reports whether exactly one enabled local declaration
// carries this binding, kind and base.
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
