package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"strings"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	watch "github.com/openabstractions/abstraction-watch/go"
)

type ownRegistrationKeep struct {
	Question          string `json:"question"`
	RequestedRevision string `json:"requested_revision"`
	CommittedRevision string `json:"committed_revision"`
}

func (k ownRegistrationKeep) forRevision(revision string) *applications.OwnRegistrationKeep {
	if k.Question == "" || k.RequestedRevision == "" || k.CommittedRevision != revision {
		return nil
	}
	return &applications.OwnRegistrationKeep{
		Question: k.Question, RequestedRevision: k.RequestedRevision, CommittedRevision: k.CommittedRevision,
	}
}

func (g *applicationV3Gateway) observeOwn(ctx context.Context, c applicationV3Caller, cursor string, waitMs int64) applications.OwnRegistrationPage {
	refuse := func(outcome applications.Outcome, reason string) applications.OwnRegistrationPage {
		return applications.OwnRegistrationPage{Outcome: outcome, Reason: reason, Registrations: []applications.OwnRegistration{}}
	}
	if waitMs < 0 || waitMs > 30000 || len(cursor) > 256 {
		return refuse(applications.OutcomeInvalid, "bounds")
	}
	if !c.valid(g.directory.owner) {
		return refuse(applications.OutcomeForbidden, "caller")
	}
	path, err := c.peer.Path.AtLeast(identity.ProofBound)
	if err != nil || !identity.SameSubjectProgram(path, c.subject.Program) {
		return refuse(applications.OutcomeForbidden, "caller")
	}
	held, err := openOwnRegistrationImage(ctx, c.peer, path)
	if err != nil {
		return refuse(applications.OutcomeUnavailable, "caller_image")
	}
	defer held.Close()
	program, key := identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)), applicationV3HeldKey(held)
	if key == "" {
		return refuse(applications.OutcomeUnavailable, "caller_image")
	}
	current := func() (applications.OwnRegistrationPage, error) {
		if !c.valid(g.directory.owner) || held.Recheck(ctx) != nil {
			return refuse(applications.OutcomeForbidden, "caller_image"), nil
		}
		rows, err := g.directory.ownRegistrationRows(ctx, held)
		if err != nil {
			return refuse(applications.OutcomeUnavailable, "directory"), err
		}
		raw, err := json.Marshal(struct {
			Epoch, Account, Program, Key string
			Rows                         []applications.OwnRegistration
			Dropped                      uint64 `json:",omitzero"`
		}{g.epoch, c.subject.Account, program, key, rows, g.directory.pending.drops(program)})
		if err != nil {
			return refuse(applications.OutcomeUnavailable, "directory"), err
		}
		return applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Cursor: applicationV3BodyDigest(raw), Registrations: rows}, nil
	}
	var page applications.OwnRegistrationPage
	read := func() (bool, error) {
		var err error
		page, err = current()
		if err != nil || page.Outcome != applications.OutcomePage {
			return true, err
		}
		if cursor != "" && cursor != page.Cursor {
			page = refuse(applications.OutcomeStale, "")
			return true, nil
		}
		return cursor == "", nil
	}
	outcome, err := g.directory.gate.Wait(ctx, time.Duration(waitMs)*time.Millisecond, watch.Probe{Read: read, Recheck: func() error {
		after, err := current()
		if err != nil {
			return err
		}
		if page.Outcome == applications.OutcomePage && (after.Outcome != page.Outcome || after.Cursor != page.Cursor) {
			return errors.New("own registration changed")
		}
		return nil
	}})
	if err != nil || outcome == watch.Busy || outcome == watch.Failed {
		return refuse(applications.OutcomeUnavailable, "directory")
	}
	return page
}

// ownRegistrationPageBound is the encoded bound of one own-registration
// page, less room for its outcome, cursor and reason.
const ownRegistrationPageBound = 1<<20 - 8<<10

var errOwnRegistrationBound = errors.New("own registration page exceeds one frame")

// ownRegistrationPageSize is the encoded size of a page of rows.
func ownRegistrationPageSize(rows []applications.OwnRegistration) int {
	page := applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Registrations: rows}
	raw, err := registrationEncoded(applications.EncodeOwnRegistrationPage, &page)
	if err != nil {
		return ownRegistrationPageBound + 1
	}
	return len(raw)
}

// ownsProgramRecord reports that held is the image a program record's
// source names: the same program path and file key.
func ownsProgramRecord(held *oasetup.HeldApplicationManifest, source applicationV3Source) bool {
	key := applicationV3HeldKey(held)
	return key != "" && key == source.FileKey && identity.SamePathName(applicationV3HeldProgram(held), source.Program)
}

func ownsRegistrationImage(held *oasetup.HeldApplicationManifest, file applicationV3ManifestFile) bool {
	if applicationV3HeldKey(held) == "" || applicationV3HeldKey(held) != file.Source.FileKey ||
		!identity.SamePathName(applicationV3HeldProgram(held), file.Source.Program) {
		return false
	}
	if file.Source.signed() {
		return oasetup.HeldSigned(held) && held.Code == file.Source.Code && held.Proof == file.Source.Proof &&
			bytes.Equal(held.Bytes, file.Raw) && bytes.Equal(held.Panel, file.Panel)
	}
	return oasetup.ApplicationImageUnsigned(held.Code, held.Proof) && applicationImageDigest(file.Image) &&
		held.ImageSHA256 == file.Image && held.ImageSize == file.ImageSize
}

func (d *applicationDirectory) ownRegistrationRows(ctx context.Context, held *oasetup.HeldApplicationManifest) ([]applications.OwnRegistration, error) {
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	defer d.unlock()
	rows := []applications.OwnRegistration{}
	if d.v3 == nil {
		return rows, nil
	}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		s := d.v3
		covered := map[string]bool{}
		disclosed := map[string]bool{}
		add := func(name, revision string, state applications.OwnRegistrationState, keep ownRegistrationKeep) {
			row := applications.OwnRegistration{Name: name, Revision: revision, State: state}
			if state == applications.OwnRegistrationStateKept {
				row.Keep = keep.forRevision(revision)
			}
			rows = append(rows, row)
			disclosed[name] = true
		}
		for _, programKey := range s.programKeys() {
			record, ok := s.programRecord(programKey)
			if !ok {
				continue
			}
			approval := s.programApprovals[programKey]
			source := s.programSources[programKey]
			for _, app := range record.Spec.Applications {
				if s.entries[app.Name].LegacyJoin.Predecessor != "" {
					continue
				}
				covered[app.Name] = true
				file := s.files[app.Name]
				if !file.Source.sameProgram(source) || !ownsRegistrationImage(held, file) {
					continue
				}
				condition := registrationConditionOf(s, programKey, registration.FacetReference{Kind: registration.FacetKindApplication, Name: app.Name})
				state := applications.OwnRegistrationStateDisabled
				if !condition.Disabled && !approval.Removing && record.Verification != registration.VerificationMissing && record.Verification != registration.VerificationChanged {
					switch {
					case condition.Pending || s.programPending(programKey, record):
						state = applications.OwnRegistrationStatePending
					case record.State == registration.StateEnabled:
						state = applications.OwnRegistrationStateKept
					}
				}
				keep := approval.OwnKeep
				if entry := s.entries[app.Name]; keep.CommittedRevision != record.Revision &&
					entry.Revision == record.Revision && entry.State == "enabled" {
					keep = entry.OwnKeep
				}
				add(app.Name, record.Revision, state, keep)
			}
			if len(record.Spec.Providers) > 0 && len(record.Spec.Applications) == 0 && ownsProgramRecord(held, source) {
				// A provider program reads its own facets with the models
				// and recipes the person hosts with it.
				first := registration.FacetReference{Kind: registration.FacetKindProvider, Name: record.Spec.Providers[0].Name}
				condition := registrationConditionOf(s, programKey, first)
				state := applications.OwnRegistrationStateDisabled
				if !condition.Disabled && !approval.Removing && record.Verification != registration.VerificationMissing && record.Verification != registration.VerificationChanged {
					switch {
					case condition.Pending || s.programPending(programKey, record):
						state = applications.OwnRegistrationStatePending
					case record.State == registration.StateEnabled:
						state = applications.OwnRegistrationStateKept
					}
				}
				rows = append(rows, applications.OwnRegistration{Name: first.Name, Revision: record.Revision, State: state, Providers: record.Spec.Providers})
				disclosed[first.Name] = true
			}
		}
		for name, entry := range s.entries {
			if covered[name] || !ownsRegistrationImage(held, s.files[name]) {
				continue
			}
			state := applications.OwnRegistrationStateDisabled
			switch entry.State {
			case "pending":
				state = applications.OwnRegistrationStatePending
			case "enabled":
				state = applications.OwnRegistrationStateKept
			}
			add(name, entry.Revision, state, entry.OwnKeep)
		}
		if len(rows) > 64 {
			return errors.New("own registration page exceeds bound")
		}
		if size := ownRegistrationPageSize(rows); size > ownRegistrationPageBound {
			runtimeWarning(fmt.Sprintf("applications: the own registrations of %s encode to %d bytes, above one frame; the call answers unavailable", applicationV3HeldProgram(held), size))
			return errOwnRegistrationBound
		}
		return nil
	})
	slices.SortFunc(rows, func(a, b applications.OwnRegistration) int { return strings.Compare(a.Name, b.Name) })
	return rows, err
}
