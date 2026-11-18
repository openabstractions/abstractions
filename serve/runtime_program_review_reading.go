package main

import (
	"context"
	"errors"
	"maps"
	"reflect"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

type programReviewReading struct {
	record     registration.Registration
	source     applicationV3Source
	approval   registrationProgramApproval
	declaredBy string
	conditions map[registration.FacetReference]registrationFacetCondition
	sources    map[registration.FacetReference]registration.Source
	digests    map[registration.FacetReference]string
}

func (d *applicationDirectory) programReviewReading(ctx context.Context, key string) (reading programReviewReading, ok bool) {
	if d == nil || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	if d.v3 == nil {
		return
	}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		reading, ok = programReviewReadingLocked(d.v3, key)
		if !ok {
			return nil
		}
		raw, err := registrationEncoded(registration.EncodeRegistration, &reading.record)
		if err != nil {
			return err
		}
		copy, err := registration.DecodeRegistration(raw)
		if err != nil {
			return err
		}
		reading.record = *copy
		reading.conditions = maps.Clone(reading.conditions)
		reading.sources = maps.Clone(reading.sources)
		reading.digests = maps.Clone(reading.digests)
		return nil
	})
	return reading, ok && err == nil
}

// programReviewReadingLocked borrows registry values for comparison under the
// directory owner. A caller that keeps the result uses programReviewReading.
func programReviewReadingLocked(s *applicationV3Registrations, key string) (programReviewReading, bool) {
	record, ok := s.programRecord(key)
	return programReviewReading{
		record: record, source: s.programSources[key], approval: s.programApprovals[key],
		declaredBy: s.programDeclarers[key], conditions: s.programFacetConditions[key],
		sources: s.programFacetSources[key], digests: s.programFacetDigests[key],
	}, ok
}

func (reading programReviewReading) matches(s *applicationV3Registrations, key string) bool {
	current, ok := programReviewReadingLocked(s, key)
	return ok && reflect.DeepEqual(reading, current)
}

type programReviewIntent struct {
	off      map[string]bool
	retiring map[string]bool
}

// lockProgramReviewIntent orders the older off list and retirements with the
// commit without entering either the directory or the Book.
func (p *runtimeProviders) lockProgramReviewIntent(ctx context.Context) (programReviewIntent, func(), error) {
	p.mu.Lock()
	refuse := func(err error) (programReviewIntent, func(), error) {
		p.mu.Unlock()
		return programReviewIntent{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return refuse(err)
	}
	if p.closed {
		return refuse(errors.New("program review: provider owner closed"))
	}
	off, _, err := p.disabledDeclarations()
	if err != nil {
		return refuse(err)
	}
	if len(off) > 0 {
		files, _, err := p.readCachedContext(ctx)
		if err != nil {
			return refuse(err)
		}
		for _, file := range files {
			if file.explicitOperator && !file.offListHeld {
				delete(off, file.Declaration.Name)
			}
		}
	}
	retiring := make(map[string]bool, len(p.retiring))
	for name := range p.retiring {
		retiring[name] = true
	}
	if p.hostBindings != nil {
		for name := range p.hostBindings.removals {
			retiring[name] = true
		}
	}
	return programReviewIntent{off: off, retiring: retiring}, p.mu.Unlock, nil
}

func (intent programReviewIntent) permits(reading programReviewReading) bool {
	if reading.record.State == registration.StateDisabled || reading.approval.Removing {
		return false
	}
	for _, facet := range registrationReferences(reading.record.Spec) {
		if reading.conditions[facet].Disabled || intent.retiring[facet.Name] ||
			facet.Kind != registration.FacetKindApplication && intent.off[facet.Name] {
			return false
		}
	}
	return true
}
