package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// One native admission builder owns the catalogue-dependent provider pair.
// Persisted validation remains structural and never consults this catalogue.
func providerPermission(subject rwire.Subject, name string) (asks.PermissionRequest, bool) {
	binding, err := hostedcatalogue.Select(name)
	if err != nil || binding.Name != name || binding.Credential != name {
		return asks.PermissionRequest{}, false
	}
	p, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: subject.Account, Program: subject.Program, Action: credentials.ActionApply, Resource: credentials.ResourceFor(name)})
	if err != nil {
		return asks.PermissionRequest{}, false
	}
	companion := p.Targets[0]
	companion.Action = inference.ActionComplete
	companion.Resource = inference.ResourceHost(name)
	p.Targets = append(p.Targets, companion)
	return p, asks.ValidPermissionRequest(p)
}

func (a *runtimeAsks) providerCompletionPermission(subject rwire.Subject, resource string) (asks.PermissionRequest, bool) {
	if a.servers == nil {
		return asks.PermissionRequest{}, false
	}
	for _, h := range a.servers() {
		if h == nil || inference.ResourceHost(h.Name) != resource {
			continue
		}
		if permission, ok := providerCompletionPermissionForHost(subject, h); ok {
			return permission, true
		}
	}
	return asks.PermissionRequest{}, false
}

func providerCompletionPermissionForHost(subject rwire.Subject, host *router.Host) (asks.PermissionRequest, bool) {
	binding, err := hostedcatalogue.Select(host.Name)
	if err != nil || !host.Hosted || host.Base != binding.Base || host.Wire != binding.Kind || host.Credential != binding.Credential {
		return asks.PermissionRequest{}, false
	}
	return providerPermission(subject, host.Name)
}

func (a *runtimeAsks) admitSelectedHostFirstUse(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string, extension *asks.ExtensionDisplay) string {
	name, named := strings.CutPrefix(resource, "host:")
	binding, selected := enforce.ExpectedHostBinding(ctx, name)
	if !named || !selected || a.servers == nil || grants.FirstUseMode(inference.ActionComplete, resource) != rwire.PermissionFirstUseExact {
		return ""
	}
	for _, host := range a.servers() {
		if host == nil || host.Name != name || host.BindingID != binding || !host.Servable() {
			continue
		}
		target := firstUseSubject(subject)
		permission, paired := providerCompletionPermissionForHost(target, host)
		if !paired {
			var err error
			permission, err = asks.NewPermissionRequest(asks.PermissionTarget{Account: target.Account, Program: target.Program, Action: inference.ActionComplete, Resource: resource})
			if err != nil {
				return ""
			}
		}
		return a.admitPermissionWith(ctx, subject, publisher, permission, nil, extension)
	}
	return ""
}

func firstUsePermissionKey(p asks.PermissionRequest) string {
	if _, paired := asks.ProviderPermissionName(p); paired {
		raw, _ := json.Marshal(p.Targets)
		sum := sha256.Sum256(raw)
		return "first-use-pair:" + hex.EncodeToString(sum[:20])
	}
	// Existing single and uniquely determined content pairs keep their keys.
	t := p.Targets[0]
	return firstUseKey(t.Program, t.Action, t.Resource)
}
