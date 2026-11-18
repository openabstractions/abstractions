package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"sync"
	"sync/atomic"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pendingNameRegistration is an applications@3 registration, the program's
// own or an operator's, refused while the person has not answered the
// question for its name. It
// holds what the refused request proved of the program's image, so the
// registration applied after Allow names the same image, manifest and name.
type pendingNameRegistration struct {
	// subject is the caller that registered; asked is the subject the name
	// question names; via is "self" or "operator".
	subject  rights.Subject
	asked    rights.Subject
	via      string
	program  string
	expected string
	name     string
	digest   string
	// title is the guarded title the app's connect question shows.
	title  string
	source applicationV3Source
	image  string
	size   int64
	stop   context.CancelFunc
	// superseded is set once a fresh registration of the same program and
	// name applied; the held request then applies nothing.
	superseded atomic.Bool
	// done closes when the request's wait and any apply have ended.
	done chan struct{}
}

// sameImage reports whether held, read again, is the image and manifest the
// refused request proved.
func (p *pendingNameRegistration) sameImage(held *oasetup.HeldApplicationManifest, name, digest string) bool {
	if name != p.name || digest != p.digest || applicationV3HeldKey(held) != p.source.FileKey ||
		!fileid.SameName(applicationV3HeldProgram(held), p.source.Program) {
		return false
	}
	if p.source.signed() {
		return oasetup.HeldSigned(held) && held.Code == p.source.Code && held.Proof == p.source.Proof
	}
	return !oasetup.HeldSigned(held) && held.ImageSHA256 == p.image && held.ImageSize == p.size
}

// pendingNames holds, in memory only, one refused registration per program
// and name. The newest replaces an older one; a restart starts empty.
type pendingNames struct {
	mu   sync.Mutex
	held map[string]*pendingNameRegistration
	// applying holds each request taken after Allow until its apply ends,
	// so a fresh registration can still supersede it.
	applying map[string]*pendingNameRegistration
	// dropped counts, per program, the held requests a Deny, an expiry or a
	// withdrawn question dropped. ObserveOwn's cursor carries it, so a
	// program waiting on its own registration wakes with the answer.
	dropped map[string]uint64
}

func pendingNameKey(program, name string) string {
	return identity.NormalizeSubjectProgram(program) + "\x00" + name
}

// maxHeldPerCaller bounds the requests one registering program holds at
// once.
const maxHeldPerCaller = 16

// put records p and returns the context its wait runs in, or nil when p's
// caller already holds maxHeldPerCaller other requests. It replaces and ends
// the wait of an older request for the same program and name.
func (s *pendingNames) put(life context.Context, p *pendingNameRegistration) context.Context {
	key := pendingNameKey(p.source.Program, p.name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[string]*pendingNameRegistration{}
	}
	caller := identity.NormalizeSubjectProgram(p.subject.Program)
	others := 0
	for k, held := range s.held {
		if k != key && identity.NormalizeSubjectProgram(held.subject.Program) == caller {
			others++
		}
	}
	if others >= maxHeldPerCaller {
		return nil
	}
	ctx, stop := context.WithCancel(life)
	p.stop = stop
	if old := s.held[key]; old != nil {
		old.stop()
	}
	s.held[key] = p
	return ctx
}

// take removes p if it is still the request held for its program and name,
// and reports whether it was.
func (s *pendingNames) take(p *pendingNameRegistration) bool {
	key := pendingNameKey(p.source.Program, p.name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[key] != p {
		return false
	}
	delete(s.held, key)
	if s.applying == nil {
		s.applying = map[string]*pendingNameRegistration{}
	}
	s.applying[key] = p
	p.stop()
	return true
}

// applied forgets p once its apply has ended.
func (s *pendingNames) applied(p *pendingNameRegistration) {
	key := pendingNameKey(p.source.Program, p.name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applying[key] == p {
		delete(s.applying, key)
	}
}

// withdraw ends the request held for program and name, if any, because a
// fresh registration of them applied. It counts no drop.
func (s *pendingNames) withdraw(program, name string) {
	key := pendingNameKey(program, name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.held[key]; p != nil {
		p.superseded.Store(true)
		delete(s.held, key)
		p.stop()
	}
	if p := s.applying[key]; p != nil {
		p.superseded.Store(true)
	}
}

// get returns the request held for program and name, or nil.
func (s *pendingNames) get(program, name string) *pendingNameRegistration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[pendingNameKey(program, name)]
}

// drop records that a held request of program ended without Allow.
func (s *pendingNames) drop(program string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dropped == nil {
		s.dropped = map[string]uint64{}
	}
	s.dropped[identity.NormalizeSubjectProgram(program)]++
}

// drops is how many held requests of program ended without Allow.
func (s *pendingNames) drops(program string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped[identity.NormalizeSubjectProgram(program)]
}

// registered forgets program's dropped count once the program registers.
func (s *pendingNames) registered(program string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.dropped, identity.NormalizeSubjectProgram(program))
}

// count is the number of held requests.
func (s *pendingNames) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

// holdNamePending keeps a refused applications@3 registration beside its
// open name question, question, and applies it after the person's Allow as
// the same caller, subject, through the same source checks.
func (d *applicationDirectory) holdNamePending(subject, asked rights.Subject, via, question, program, expected, name, digest string, source applicationV3Source, image string, size int64) {
	p := &pendingNameRegistration{subject: subject, asked: asked, via: via, program: program, expected: expected, name: name, digest: digest, source: source, image: image, size: size}
	d.holdPending(p, question, func(ctx context.Context) (wire.ApplicationOutcome, string) {
		out := d.applyNamePending(ctx, p)
		return out.Outcome, out.Reason
	})
}

// holdLegacyNamePending keeps a refused applications@2 registration of v by
// subject beside its open name question and registers v again after the
// person's Allow, as subject, through the same checks a fresh call meets.
// panel reports that the caller was the person's Panel when the request was
// held; an entry the apply creates then gets the Panel's read and activate
// rows, as a fresh Panel registration does.
func (d *applicationDirectory) holdLegacyNamePending(subject, asked rights.Subject, via, question string, publisher asks.Publisher, v wire.ApplicationDescriptor, pin *applicationLegacyPin, panel bool) {
	p := &pendingNameRegistration{subject: subject, asked: asked, via: via, program: v.Program, name: v.Name, source: applicationV3Source{Program: v.Program}}
	d.holdPending(p, question, func(ctx context.Context) (wire.ApplicationOutcome, string) {
		out, created := d.registerWithCreationHeld(ctx, subject, publisher, v, nil, func() bool { return !p.superseded.Load() }, pin)
		if panel && created && out.Outcome == wire.ApplicationOutcomeApplied && d.heldPanelRegistered != nil {
			d.heldPanelRegistered(ctx, subject, v.Name)
		}
		return out.Outcome, out.Reason
	})
}

type heldPanelCallerKey struct{}

// withHeldPanelCaller binds proof to ctx; a registration held for its name
// evaluates it while the registering call is still live.
func withHeldPanelCaller(ctx context.Context, proof func() bool) context.Context {
	return context.WithValue(ctx, heldPanelCallerKey{}, proof)
}

// heldPanelCaller reports whether ctx's registering call is the person's Panel.
func heldPanelCaller(ctx context.Context) bool {
	proof, _ := ctx.Value(heldPanelCallerKey{}).(func() bool)
	return proof != nil && proof()
}

// holdPending keeps p beside its open name question and runs apply after the
// person's Allow. A Deny, an expiry, a newer request or the runtime's end
// drops it, and so does an apply that does not register. Each drop moves
// the program's own-registration cursor. Without a lifetime, a wait or a
// question it keeps nothing.
func (d *applicationDirectory) holdPending(p *pendingNameRegistration, question string, apply func(context.Context) (wire.ApplicationOutcome, string)) {
	if d.pendingLife == nil || d.receiveAwait == nil || question == "" {
		return
	}
	p.done = make(chan struct{})
	ctx := d.pending.put(d.pendingLife, p)
	if ctx == nil {
		close(p.done)
		slog.Info("applications: the registration was not held: its caller holds the most registrations waiting for a name", "app", p.name, "caller", p.subject.Program)
		return
	}
	// The Apps page lists the held registration as Not turned on yet.
	d.connections.wake()
	go func() {
		defer close(p.done)
		defer d.connections.wake()
		allowed := d.receiveAwait(ctx, p.asked, question)
		if !d.pending.take(p) {
			return
		}
		defer d.pending.applied(p)
		dropped := func() {
			if d.pendingLife.Err() == nil {
				d.pending.drop(p.source.Program)
				d.gate.Advance()
			}
		}
		if !allowed {
			dropped()
			slog.Info("applications: the held registration was dropped: the name was not allowed", "app", p.name, "program", p.program)
			return
		}
		if p.superseded.Load() {
			return
		}
		outcome, reason := apply(d.pendingLife)
		if outcome != wire.ApplicationOutcomeApplied {
			dropped()
		}
		slog.Info("applications: the held registration was applied after Allow", "app", p.name, "program", p.program, "outcome", outcome.String(), "reason", reason)
	}()
}

// applyNamePending registers p through the registration path a fresh call
// takes, reading the program's image again as the runtime. The image
// standing, manifest digest and name must match the refused request.
func (d *applicationDirectory) applyNamePending(ctx context.Context, p *pendingNameRegistration) applicationV3RegistrationChange {
	out, connect := d.registerApplicationV3Checked(ctx, p.subject, fileid.Self, p.program, p.expected, p)
	if connect != nil {
		connect()
	}
	if out.Outcome == wire.ApplicationOutcomeApplied && d.registeredV3 != nil {
		d.registeredV3(ctx)
	}
	return out
}
