package main

import (
	"context"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// registryV2Editor and registryV3Editor give the generated registry clients
// the context-per-call shape of modelHostRegistryEditor and
// providerRegistrationEditor, which the --plan recorders also implement.
type registryV2Editor struct{ client *wire.RegistryV2Client }

func (r registryV2Editor) DeclarePinned(ctx context.Context, expected string, d wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	return r.client.WithContext(ctx).DeclarePinned(expected, d)
}

func (r registryV2Editor) ReplacePinned(ctx context.Context, expected string, d wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	return r.client.WithContext(ctx).ReplacePinned(expected, d)
}

func (r registryV2Editor) Withdraw(ctx context.Context, expected, name string) (wire.DeclarationChange, error) {
	return r.client.WithContext(ctx).Withdraw(expected, name)
}

type registryV3Editor struct {
	client *registration.RegistryV3Client
}

func (r registryV3Editor) Registrations(ctx context.Context, cursor string, limit int64) (registration.Page, error) {
	return r.client.WithContext(ctx).Registrations(cursor, limit)
}

func (r registryV3Editor) Register(ctx context.Context, spec registration.RegistrationSpec) (registration.Change, error) {
	return r.client.WithContext(ctx).Register(spec)
}

func (r registryV3Editor) Replace(ctx context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error) {
	return r.client.WithContext(ctx).Replace(expected, spec)
}
