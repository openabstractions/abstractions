package main

import (
	"context"
	watchcursor "github.com/openabstractions/abstraction-watch/go/cursor"
	"strconv"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (r *applicationV3Receiver) ObserveLocalHost(application, cursor string, waitMs int64) (applications.LocalHostObservation, error) {
	if r.call == nil || r.host == nil || r.host.directory == nil {
		return applications.LocalHostObservation{Outcome: applications.OutcomeForbidden, Reason: "caller"}, nil
	}
	return r.host.directory.observeApplicationLocalHost(r.ctx, r.caller(), application, cursor, waitMs), nil
}

// localHostReader decides whether program reads application's server
// without a rule: it is the program the app's kept registration names, or a
// program that program registered and that no other app's program claims.
func (d *applicationDirectory) localHostReader(ctx context.Context, program, application string) (own, known bool, err error) {
	if !d.lock(ctx) {
		return false, false, ctx.Err()
	}
	defer d.unlock()
	if d.v3 == nil {
		return false, false, nil
	}
	err = d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		entry, ok := d.v3.entries[application]
		file := d.v3.files[application]
		if !ok || entry.State != "enabled" || !file.valid() {
			return nil
		}
		known = true
		own = localHostStanding(d.v3, application, program)
		return nil
	})
	return own, known, err
}

// localHostStanding reports whether program is application's kept program,
// or a program registered by that kept program and claimed by no other app.
func localHostStanding(v3 *applicationV3Registrations, application, program string) bool {
	kept := v3.files[application].Source.Program
	if identity.SameSubjectProgram(kept, program) {
		return true
	}
	for _, key := range v3.programKeys() {
		if !identity.SameSubjectProgram(key, program) {
			continue
		}
		registrant := v3.programDeclarers[key]
		if registrant == "" || !identity.SameSubjectProgram(registrant, kept) {
			return false
		}
		claims := 0
		for name, other := range v3.files {
			if e, ok := v3.entries[name]; ok && e.State == "enabled" && other.valid() && identity.SameSubjectProgram(other.Source.Program, registrant) {
				claims++
			}
		}
		return claims == 1
	}
	return false
}

func (d *applicationDirectory) observeApplicationLocalHost(ctx context.Context, caller applicationV3Caller, application, cursor string, waitMs int64) applications.LocalHostObservation {
	answer := func(outcome applications.Outcome, reason string) applications.LocalHostObservation {
		return applications.LocalHostObservation{Outcome: outcome, Reason: reason}
	}
	if !caller.valid(d.owner) {
		return answer(applications.OutcomeForbidden, "caller")
	}
	if application == "" || len(application) > 64 || waitMs < 0 || waitMs > watch.MaxWait.Milliseconds() {
		return answer(applications.OutcomeInvalid, "argument")
	}
	program, err := caller.peer.Path.AtLeast(identity.ProofBound)
	if err != nil {
		return answer(applications.OutcomeForbidden, "caller")
	}
	authorize := func() (applications.Outcome, string) {
		own, known, err := d.localHostReader(ctx, program, application)
		if err != nil {
			return applications.OutcomeUnavailable, "registration"
		}
		if !own {
			switch permission, _ := d.permitted(ctx, caller.subject, ActionApplicationRead, "app:"+application); permission {
			case legacy.ApplicationOutcomeApplied:
			case legacy.ApplicationOutcomeUnavailable:
				return applications.OutcomeUnavailable, "rights"
			default:
				return applications.OutcomeForbidden, "rights"
			}
		}
		if !known {
			return applications.OutcomeUnknown, "application"
		}
		return applications.OutcomeApplied, ""
	}
	if out, why := authorize(); out != applications.OutcomeApplied {
		return answer(out, why)
	}
	hosts := &d.localEngineHosts
	epoch, gate := hosts.observation()
	var after uint64
	if cursor != "" {
		at, ok := localHostCursor.Parse(cursor)
		value, err := strconv.ParseUint(at.Payload, 10, 64)
		if !ok || !at.Bound(epoch, "") || err != nil {
			return answer(applications.OutcomeStale, "cursor")
		}
		after = value
	}
	var result applications.LocalHostObservation
	outcome, err := gate.Wait(ctx, time.Duration(waitMs)*time.Millisecond, watch.Probe{
		Read: func() (bool, error) {
			seq, host := hosts.read(application)
			result = applications.LocalHostObservation{Outcome: applications.OutcomePage, Cursor: localHostCursor.Encode(watchcursor.Envelope{Epoch: epoch, Payload: strconv.FormatUint(seq, 10)})}
			if host != nil {
				result.Host = d.provenLocalHost(ctx, host)
			}
			return cursor == "" || seq != after, nil
		},
		Recheck: func() error {
			if err := caller.recheck(); err != nil {
				return err
			}
			if out, _ := authorize(); out != applications.OutcomeApplied {
				return identity.ErrNotProven
			}
			return nil
		},
	})
	switch {
	case err != nil && ctx.Err() == nil:
		if out, why := authorize(); out != applications.OutcomeApplied {
			return answer(out, why)
		}
		return answer(applications.OutcomeUnavailable, "host")
	case err != nil:
		return answer(applications.OutcomeUnavailable, "host")
	case outcome == watch.Busy || outcome == watch.Failed:
		return answer(applications.OutcomeUnavailable, "host")
	}
	return result
}

// provenLocalHost proves the declared listener again and checks the
// declaring program still holds announce. It answers nil when either fails.
func (d *applicationDirectory) provenLocalHost(ctx context.Context, h *applicationLocalHost) *applications.LocalHost {
	if !h.live() {
		return nil
	}
	if d.authorized(ctx, h.declarer, ActionApplicationAnnounce, "app:"+h.owner.name) != legacy.ApplicationOutcomeApplied {
		return nil
	}
	base := h.file.Declaration.Host.Base
	peer, err := enginehttp.InspectListener(ctx, base)
	if err != nil {
		return nil
	}
	process, err := peer.Process.AtLeast(identity.ProofPID)
	if err != nil || process.PID <= 0 {
		return nil
	}
	check, release, err := h.prepareProof(ctx, peer, h.live)
	if err != nil {
		return nil
	}
	defer release()
	if check() != nil {
		return nil
	}
	host := &applications.LocalHost{Base: base, Profiles: h.file.Declaration.resources("profile"), PID: int64(process.PID)}
	if kind := h.file.Declaration.Host.Kind; kind != h.owner.name {
		host.Wire = kind
	}
	return host
}

// localHostCursor is a local host observation's cursor: the observation
// epoch and the sequence last read.
var localHostCursor = watchcursor.Codec{Separator: "."}
