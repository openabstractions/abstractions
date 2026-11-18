package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// Only the held process identity can associate an announcement with a channel.
// A matching executable name, PID reused by a later process, or request field
// supplies no such association.
func (g *applicationV3Gateway) announcingSession(ctx context.Context, c applicationV3Caller, application string) (*ownedApplicationSession, *identity.Peer) {
	if c.peer == nil {
		return nil, nil
	}
	g.mu.Lock()
	sessions := make([]*ownedApplicationSession, 0, len(g.owned))
	for _, s := range g.owned {
		sessions = append(sessions, s)
	}
	g.mu.Unlock()
	for _, s := range sessions {
		peer, err := s.announcementPeer(ctx, c.peer, c.matcher)
		if err != nil || peer == nil {
			continue
		}
		p, err := peer.Process.AtLeast(identity.ProofBound)
		if err != nil {
			continue
		}
		desktop, ok := applicationSession(peer)
		if !ok {
			continue
		}
		b := s.bindingValue()
		if b.application == application && b.account == c.subject.Account && b.desktop == desktop && b.runtimeEpoch == g.epoch && s.matchesAnnouncementProcess(b, p) {
			select {
			case <-s.done:
				continue
			default:
				return s, peer
			}
		}
	}
	return nil, nil
}

func (g *applicationV3Gateway) announce(ctx context.Context, c applicationV3Caller, key string, presence legacy.ApplicationPresence) legacy.ApplicationChange {
	presence = fitApplicationPresence(presence)
	if !c.valid(g.directory.owner) || !validApplicationPresence(presence) {
		return appChange(legacy.ApplicationOutcomeForbidden, "caller")
	}
	// A shared interpreter is never an application's host (ID-I1, FAC-M18;
	// rulings 2026-11-24 generated-only-3, 11). Registration refuses it with
	// the same word; Announce says so before it names any application.
	if code, _ := c.peer.Code.Get(); identity.ScriptHostProgram(c.subject.Program, code) {
		return appChange(legacy.ApplicationOutcomeForbidden, "script_host")
	}
	k, err := g.load(ctx, c.peer, presence.Application)
	if err != nil {
		slog.Warn("applications: an announcement's kept manifest unreadable", "app", presence.Application, "program", c.subject.Program, "error", err)
		return appChange(legacy.ApplicationOutcomeUnavailable, "manifest")
	}
	defer k.close()
	if presence.Instance == "" && g.directory.startAttempt != nil && oasetup.SamePrograms(k.program, c.subject.Program) {
		// A first announcement is the program starting; a lease renewal names
		// its instance.
		g.directory.startAttempt(presence.Application, false)
	}
	quiet := func() error { return g.quiet(ctx, c, k, ActionApplicationAnnounce) }
	if !oasetup.SamePrograms(k.program, c.subject.Program) {
		slog.Info("presence: announce from another program than the registered one", "application", presence.Application, "registered", k.program, "caller", c.subject.Program)
		return appChange(legacy.ApplicationOutcomeForbidden, "rights")
	}
	if err := quiet(); errors.Is(err, errQuietUnavailable) {
		return appChange(legacy.ApplicationOutcomeUnavailable, "rights")
	} else if err != nil {
		slog.Info("presence: announce refused by rights", "application", presence.Application, "action", ActionApplicationAnnounce, "check", err.Error())
		return appChange(legacy.ApplicationOutcomeForbidden, "rights")
	}
	// A child can connect immediately after Start, before its native owner has
	// published the retained process handle. Wait on that finite start attempt;
	// do not classify it from its program spelling while the handle is pending.
	g.mu.Lock()
	starting := g.starting[presence.Application]
	g.mu.Unlock()
	if starting != nil {
		select {
		case <-starting:
		case <-ctx.Done():
			return appChange(legacy.ApplicationOutcomeUnavailable, "starting")
		}
	}
	s, announcementPeer := g.announcingSession(ctx, c, presence.Application)
	if announcementPeer == nil {
		announcementPeer = c.peer
	}
	desktop, ok := applicationSession(announcementPeer)
	if !ok {
		return appChange(legacy.ApplicationOutcomeForbidden, "session")
	}
	if s != nil {
		// Serialize the directory allocation and the one-time session bind.
		// Concurrent empty announcements cannot allocate competing Core handles.
		s.announceMu.Lock()
		defer s.announceMu.Unlock()
		b := s.bindingValue()
		if b.instance == "" && presence.Instance != "" {
			return appChange(legacy.ApplicationOutcomeStale, "instance")
		}
		if b.manifestRevision != k.revision || (b.instance != "" && presence.Instance != "" && presence.Instance != b.instance) {
			return appChange(legacy.ApplicationOutcomeStale, "instance")
		}
		if err := s.guard(ctx, b); err != nil {
			return appChange(legacy.ApplicationOutcomeUnavailable, "process")
		}
	}
	p, proof := c.peer.Process.Get()
	var announcer *identity.Process
	if proof >= identity.ProofKernel && p.PID > 0 && !p.Recycled {
		announcer = &p
	}
	canonical := legacy.EncodeApplicationPresence(&presence)
	occurrence := fmt.Sprintf("%s/%d/%d/%d", desktop, p.PID, p.StartTime.UnixNano(), p.Generation)
	if s != nil {
		b := s.bindingValue()
		occurrence = fmt.Sprintf("%s/%d/%d/%d", b.desktop, b.pid, b.started.UnixNano(), b.generation)
	}
	binding := applicationV3ReceiptBinding{Application: presence.Application, Manifest: k.digest, Revision: k.revision, RuntimeGeneration: g.epoch, Instance: presence.Instance, InstanceEpoch: occurrence}
	previous, token, err := g.receipts.admit(ctx, applicationV3ReceiptRequest{Scope: applicationV3ReceiptScope{Account: c.subject.Account, Program: c.subject.Program, Method: "Announce"}, Key: key, CanonicalBody: canonical, Binding: binding})
	if err != nil {
		if errors.Is(err, errApplicationV3ReceiptConflict) {
			return appChange(legacy.ApplicationOutcomeInvalid, "key")
		}
		return appChange(legacy.ApplicationOutcomeUnavailable, "receipt")
	}
	if token == nil {
		if previous.State != "complete" || quiet() != nil {
			return appChange(legacy.ApplicationOutcomeUnavailable, "unknown")
		}
		result, err := legacy.DecodeApplicationChange(previous.Reply)
		if err != nil {
			return appChange(legacy.ApplicationOutcomeUnavailable, "receipt")
		}
		// Replay supplies no new process binding. Only the original, still-live
		// session may observe its already-frozen handle as owned.
		if s != nil && result.Outcome == legacy.ApplicationOutcomeApplied {
			b := s.bindingValue()
			if b.instance != result.Instance || s.guard(ctx, b) != nil {
				return appChange(legacy.ApplicationOutcomeUnavailable, "unknown")
			}
		}
		return *result
	}
	if quiet() != nil {
		return appChange(legacy.ApplicationOutcomeUnavailable, "authority")
	}
	if s != nil && s.bindingValue().instance != "" && presence.Instance == "" {
		result := appChange(legacy.ApplicationOutcomeStale, "instance")
		if err := g.receipts.finish(ctx, *token, legacy.EncodeApplicationChange(&result)); err != nil {
			return appChange(legacy.ApplicationOutcomeUnavailable, "receipt")
		}
		return result
	}
	result := g.directory.announceFromCaller(ctx, c.subject, desktop, nil, announcer, presence)
	if s != nil && result.Outcome == legacy.ApplicationOutcomeApplied {
		if err := s.bindAnnouncedInstance(ctx, c.peer, presence.Application, result.Instance, c.recheck, c.matcher); err != nil {
			// The allocated lease remains an untrusted presence; a failed bind
			// cannot authorize a channel or be retried as a second effect.
			s.Close()
			result = appChange(legacy.ApplicationOutcomeUnavailable, "unknown")
		}
	}
	if err := g.receipts.finish(ctx, *token, legacy.EncodeApplicationChange(&result)); err != nil {
		return appChange(legacy.ApplicationOutcomeUnavailable, "receipt")
	}
	if quiet() != nil {
		return appChange(legacy.ApplicationOutcomeUnavailable, "authority")
	}
	return result
}
