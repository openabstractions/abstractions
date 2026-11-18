package wake

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// ConfirmOwned has the runtime confirm that this process is the exact owned
// child it started for application. recipe checks the registered activation
// arguments against the integration's own start profile and returns the
// fingerprint of program under that profile. Neither registration, the
// inherited environment nor the framed payload grants this authority.
func ConfirmOwned(ctx context.Context, machine *client.Machine, application string, recipe func(arguments []string, program string) (string, error)) error {
	directory, err := machine.ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	page, err := directory.WithContext(ctx).Observe("", 0)
	if err != nil || page.Outcome != wire.ApplicationOutcomePage {
		return errors.New("registration_unavailable")
	}
	var descriptor *wire.ApplicationDescriptor
	for i := range page.Applications {
		entry := &page.Applications[i]
		if entry.Descriptor.Name == application {
			descriptor = &entry.Descriptor
			break
		}
	}
	if descriptor == nil || descriptor.Activation == nil {
		return errors.New("registration_unavailable")
	}
	fingerprint, err := recipe(descriptor.Activation.Arguments, descriptor.Program)
	if err != nil {
		return err
	}
	service, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	change, err := applications.NewApplicationsClient(service.Transport().WithContext(ctx)).ConfirmReceiverStart(fingerprint)
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied || change.Instance != "" {
		return errors.New("runtime_start_admission_unavailable")
	}
	return nil
}
