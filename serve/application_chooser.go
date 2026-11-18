package main

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// errChoosersUnread is the answer while the runtime cannot read the
// registrations: transcription@1 and speech@1 StartByPolicy refuse it as
// unavailable.
var errChoosersUnread = errors.New("applications: choosers unread")

// declaredChooser reports whether a registered app that subject's program
// runs declares a chooser called name of modality in its kept
// applications@3 declaration (architect ruling 2026-11-28,
// adopters-declared-only, ruling 3). An app pending ownership or being
// removed declares none.
func (d *applicationDirectory) declaredChooser(ctx context.Context, subject inference.Subject, name, modality string) (bool, error) {
	if subject.Account != d.owner || subject.Program == "" {
		return false, nil
	}
	if !d.lock(ctx) {
		return false, errChoosersUnread
	}
	defer d.unlock()
	if d.v3 == nil {
		return false, nil
	}
	marks := d.unconfirmed
	if d.dir != "" {
		if err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			var err error
			marks, _, err = d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			return d.projectRegistrationsLocked(legacy)
		}); err != nil {
			return false, err
		}
	}
	for app, descriptor := range d.descriptors {
		if !identity.SameSubjectProgram(descriptor.Program, subject.Program) {
			continue
		}
		if mark, marked := marks[app]; marked && (mark.pendingOwnership() || mark.Removing) {
			continue
		}
		if d.v3.chooserLocked(app, subject.Program, name, modality) {
			return true, nil
		}
	}
	return false, nil
}

// declaredChooser answers inference's Config.DeclaredChooser from the
// registration directory once the runtime has one.
func (p *runtimeProviders) declaredChooser(ctx context.Context, subject inference.Subject, name, modality string) (bool, error) {
	if p == nil || p.registrationDirectory == nil {
		return false, errChoosersUnread
	}
	d := p.registrationDirectory()
	if d == nil {
		return false, errChoosersUnread
	}
	return d.declaredChooser(ctx, subject, name, modality)
}
