package main

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// The generated clients own their envelopes. The wrapper counts complete
// exchanges and delegates negotiation and I/O to the retained native session.
type applicationsRosterTransport struct {
	session  *listen.FrameSession
	encoded  atomic.Int32
	received atomic.Int32
}

func (x *applicationsRosterTransport) ExchangeFrameContext(ctx context.Context, frame []byte) ([]byte, error) {
	return x.session.ExchangeFrameContext(ctx, frame)
}

func applicationsRosterPark(frame []byte) []byte {
	return append(append([]byte(nil), frame[:len(frame)-1]...), `,"park":true}`...)
}

func (x *applicationsRosterTransport) ExchangeFrameParkedContext(ctx context.Context, frame []byte, timed func(int64) ([]byte, error), encode func(*int64) ([]byte, error)) ([]byte, bool, error) {
	reply, expired, err := x.session.ExchangeFrameParkedContext(ctx, frame, timed, func(budget *int64) ([]byte, error) {
		if _, bounded := ctx.Deadline(); (budget != nil) != bounded {
			return nil, errors.New("generated park did not preserve the caller budget")
		}
		parked, err := encode(budget)
		if err == nil {
			x.encoded.Add(1)
		}
		return parked, err
	})
	if len(reply) != 0 {
		x.received.Add(1)
	}
	return reply, expired, err
}

type applicationsRosterResult[T any] struct {
	page T
	err  error
}

func startApplicationsRosterWait[T any](call func() (T, error)) <-chan applicationsRosterResult[T] {
	answered := make(chan applicationsRosterResult[T], 1)
	go func() {
		page, err := call()
		answered <- applicationsRosterResult[T]{page: page, err: err}
	}()
	return answered
}

func readApplicationsRosterWait[T any](t *testing.T, ctx context.Context, answered <-chan applicationsRosterResult[T]) T {
	t.Helper()
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.page
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

// awaitParkEvidence returns once this process's next native capture carries
// identity evidence for at least span. A parked observation ends at its
// caller's evidence expiry (AdmitParkedObservation), and every capture of one
// process image reuses a cached code verdict until shortly before that
// verdict expires. A capture of this process over a private endpoint reads
// the current verdict's expiry; when it falls inside span, the wait ends at
// that expiry, after which a capture verifies the image again.
func awaitParkEvidence(t *testing.T, ctx context.Context, span time.Duration) {
	t.Helper()
	id, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mustProviderEndpoint(t, "oa-test-park-evidence-"+id[:16])
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	captured := make(chan error, 1)
	var until time.Time
	go func() {
		c, err := l.Accept()
		if err != nil {
			captured <- err
			return
		}
		call, err := listen.ReceiveFramed(ctx, c, listen.Program, 4096)
		if err != nil {
			c.Close()
			captured <- err
			return
		}
		defer call.Close()
		pin, err := call.RetainProcess()
		if err == nil {
			until = pin.EvidenceValidUntil()
			pin.Close()
		}
		captured <- err
	}()
	c, err := listen.Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := listen.WriteFrameTo(c, []byte("{}"), 4096); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-captured:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if until.IsZero() || time.Until(until) >= span {
		return
	}
	expired := time.NewTimer(time.Until(until))
	defer expired.Stop()
	select {
	case <-expired.C:
	case <-ctx.Done():
		t.Fatalf("the native evidence expiring at %v outlived the test: %v", until, ctx.Err())
	}
}

func TestApplicationsNativeParkedObserverRoster(t *testing.T) {
	f := messagesObserveFixture(t)
	d, policy := f.run.d, f.reader.host.messageRights
	bound, stop := testWaitContext(t, f.run.ctx)
	defer stop()
	// The roster's sessions park through a quiet window of one and a half
	// observation waits. Their evidence must outlast that window and the
	// setup before it.
	awaitParkEvidence(t, bound, 3*watch.MaxWait)
	lifetime, cancel := context.WithCancel(t.Context())
	defer cancel()
	const ownName, v2Name, v3Name = "parked-roster-own", "native-agent", "parked-roster-read"
	gateway := &applicationV3Gateway{directory: d, epoch: d.epoch}
	if err := d.attachApplicationV3(bound, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	fixtureFile := func(name, program, title string) (legacy.ApplicationDescriptor, applicationV3ManifestFile) {
		t.Helper()
		_, file := registration1459File(t, name, program, title)
		manifest := registration.Manifest{Version: "applications@3", Name: name, Title: title,
			Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
			Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{{Name: "note.read", Class: appmodel.CommandClassRead}}},
		}
		file.Raw = registration.EncodeManifest(&manifest)
		descriptor, digest, err := gateway.decoder(file.Raw, program, nil)
		if err != nil {
			t.Fatal(err)
		}
		file.Digest = digest
		file.Accepted, file.Verified = registrationTime(d.now()), registrationTime(d.now())
		return descriptor, file
	}
	program := identity.NormalizeSubjectProgram(f.self.Program)
	descriptor, file := fixtureFile(ownName, program, "Parked roster owner")
	file.Source.FileKey = identity.ProgramKey(program)
	file.Source.Code = identity.Code{}
	file.Source.Proof = identity.ProofUnsigned
	file.Image, file.ImageSize = imagePin(t, program)
	registered := d.publishApplicationV3(bound, descriptor, file, "self", "")
	if registered.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(registered)
	}
	// As in the native Observe frame fixture, the canonical manifest enters
	// through the registry owner with inert captured publisher provenance.
	readable, projected := fixtureFile(v3Name, f.otherProgram, "Parked roster reader")
	published := d.publishApplicationV3(bound, readable, projected, "operator", "")
	if published.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(published)
	}
	rows, _, _, _, _, err := d.programRegistrationsFor(bound, true)
	if err != nil || !slices.ContainsFunc(rows, func(row registration.Registration) bool {
		return row.Revision == published.Revision && slices.ContainsFunc(row.Spec.Applications, func(facet registration.ApplicationFacet) bool {
			return facet.Name == v3Name
		})
	}) {
		t.Fatalf("native Observe seed lacks the canonical program facet for revision %q: %v", published.Revision, err)
	}
	if err := policy.policy.RegisterAction(ActionApplicationRead); err != nil {
		t.Fatal(err)
	}
	for _, application := range []string{v2Name, v3Name} {
		if err := policy.policy.Set(f.self, ActionApplicationRead, "app:"+application, true); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := fullEndpoint(t, "parked-roster-"+d.epoch[:12])
	report := make(chan error, 8)
	host, err := openApplicationsListener(endpoint, d, d.owner, func(err error) {
		if errors.Is(err, listen.ErrSessionProtocol) {
			select {
			case report <- err:
			default:
			}
		} else {
			t.Log(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	host.v3 = gateway
	host.registrationRights = policy
	host.messages = f.store
	host.messageRights = policy
	host.startApplicationSessions()
	host.stopMessageRecheck = host.followMessageChanges(host.ctx)
	served := make(chan error, 1)
	go func() { served <- host.Serve(bound) }()
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-served:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("parked roster host did not join")
		}
	})
	expected := runtimeExpectation(t)
	frame := listen.FrameClient{Endpoint: endpoint, Server: &expected, Timeout: listen.DefaultFrameTimeout}
	open := func() *applicationsRosterTransport {
		t.Helper()
		session, err := frame.OpenSession(bound)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return &applicationsRosterTransport{session: session}
	}
	seed := open()
	v2Client := core.NewApplicationsSessionClient(bound, seed)
	v3Client := applications.NewApplicationsSessionClient(bound, seed)
	v2, err := v2Client.Observe("", 0)
	if err != nil || v2.Outcome != core.ApplicationOutcomePage || v2.Cursor == "" {
		t.Fatalf("v2 seed: %+v %v", v2, err)
	}
	v3, err := v3Client.Observe(applications.Query{Application: v3Name, Limit: 1})
	if err != nil || v3.Outcome != applications.OutcomePage || v3.Cursor == "" || len(v3.Registrations) != 1 {
		t.Fatalf("v3 seed: %+v %v", v3, err)
	}
	v3Query := applications.Query{Application: v3Name, Limit: 1, Cursor: v3.Cursor}
	v3Terminal, err := v3Client.Observe(v3Query)
	if err != nil || v3Terminal.Outcome != applications.OutcomePage || v3Terminal.Cursor != v3.Cursor || len(v3Terminal.Registrations) != 0 {
		t.Fatalf("v3 terminal seed: %+v %v", v3Terminal, err)
	}
	own, err := v3Client.ObserveOwn("", 0)
	if err != nil || own.Outcome != applications.OutcomePage || own.Cursor == "" || !slices.ContainsFunc(own.Registrations, func(row applications.OwnRegistration) bool {
		return row.Name == ownName && row.State == applications.OwnRegistrationStateKept
	}) {
		t.Fatalf("own seed: %+v %v", own, err)
	}
	const headersName, bodyName = "parked-roster-headers", "parked-roster-body"
	messages := msg.NewMessagesSessionClient(bound, seed)
	headers, err := messages.Wait("", headersName, msg.ViewHeaders, "", "", 0)
	if err != nil || headers.Outcome != msg.OutcomePage || headers.Revision == "" || len(headers.Headers) != 0 {
		t.Fatalf("headers seed: %+v %v", headers, err)
	}
	// The reader's process holds its presence, as a parked announce does: a
	// timed lease is at most 2*watch.MaxWait, and under load it lapsed
	// before the withdrawal below.
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, _, desktop, process, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	presence := d.announceFromProcess(bound, f.self, desktop, &process, legacy.ApplicationPresence{
		Application: "native-agent", LeaseMs: (2 * watch.MaxWait).Milliseconds(), Contexts: []legacy.ApplicationContext{{Name: bodyName}},
	})
	if presence.Outcome != legacy.ApplicationOutcomeApplied || presence.Instance == "" {
		t.Fatal(presence)
	}
	d.mu.Lock()
	hold, held := d.installPresenceHoldLocked(f.self, desktop, "native-agent", presence.Instance, process)
	d.mu.Unlock()
	if hold == nil || held.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(held)
	}
	if inbox, err := messages.InboxOpen(presence.Instance, bodyName, "ready"); err != nil || inbox.Outcome != msg.OutcomeOpened {
		t.Fatalf("body inbox: %+v %v", inbox, err)
	}
	body, err := messages.Wait(presence.Instance, bodyName, msg.ViewBody, "", "", 0)
	if err != nil || body.Outcome != msg.OutcomePage || body.Cursor != "" || body.Revision != "" || len(body.Messages) != 0 || len(body.Headers) != 0 {
		t.Fatalf("empty body seed: %+v %v", body, err)
	}
	// Presence and inbox publication may affect the v2 directory cursor.
	v2, err = v2Client.Observe("", 0)
	if err != nil || v2.Outcome != core.ApplicationOutcomePage || v2.Cursor == "" || !slices.ContainsFunc(v2.Applications, func(row core.ApplicationEntry) bool {
		return row.Descriptor.Name == v2Name
	}) {
		t.Fatalf("v2 after inbox: %+v %v", v2, err)
	}

	v2Transport, v3Transport, ownTransport := open(), open(), open()
	headersTransport, bodyTransport := open(), open()
	wait := watch.MaxWait.Milliseconds()
	v3Watch := v3Query
	v3Watch.WaitMs = int32(wait)
	v2Reply := startApplicationsRosterWait(func() (core.ApplicationPage, error) {
		return core.NewApplicationsSessionClient(lifetime, v2Transport).ObserveWithPrevious(v2)
	})
	v3Reply := startApplicationsRosterWait(func() (applications.Page, error) {
		return applications.NewApplicationsSessionClient(lifetime, v3Transport).ObserveWithPrevious(v3Watch, v3Terminal)
	})
	ownReply := startApplicationsRosterWait(func() (applications.OwnRegistrationPage, error) {
		return applications.NewApplicationsSessionClient(lifetime, ownTransport).ObserveOwnWithPrevious(own)
	})
	headersReply := startApplicationsRosterWait(func() (msg.Page, error) {
		page, parked, err := msg.NewMessagesSessionClient(lifetime, headersTransport).WaitHeadersWithFallback(headersName, headers, 0)
		if err == nil && !parked {
			err = errors.New("generated Headers used ordinary fallback on verified test hello")
		}
		return page, err
	})
	bodyReply := startApplicationsRosterWait(func() (msg.Page, error) {
		return msg.NewMessagesSessionClient(lifetime, bodyTransport).WaitBody(presence.Instance, bodyName, body)
	})
	await := func(quiet <-chan time.Time) {
		t.Helper()
		select {
		case got := <-v2Reply:
			t.Fatalf("v2 Observe left the roster early: %+v %v", got.page, got.err)
		case got := <-v3Reply:
			t.Fatalf("v3 Observe left the roster early: %+v %v", got.page, got.err)
		case got := <-ownReply:
			t.Fatalf("ObserveOwn left the roster early: %+v %v", got.page, got.err)
		case got := <-headersReply:
			t.Fatalf("Headers Wait left the roster early: %+v %v", got.page, got.err)
		case got := <-bodyReply:
			t.Fatalf("body Wait left the roster early: %+v %v", got.page, got.err)
		case <-quiet:
		case <-bound.Done():
			t.Fatal(bound.Err())
		}
	}
	admitting := time.NewTicker(time.Millisecond)
	defer admitting.Stop()
	for d.gate.Waiting() != 3 || f.store.gate.Waiting() != 2 {
		await(admitting.C)
	}
	admitting.Stop()
	foreground, err := v2Client.Observe("", 0)
	if err != nil || foreground.Outcome != core.ApplicationOutcomePage || foreground.Cursor != v2.Cursor {
		t.Fatalf("ordinary observation while the roster was parked: %+v %v", foreground, err)
	}
	quiet := time.NewTimer(watch.MaxWait + watch.MaxWait/2)
	defer quiet.Stop()
	await(quiet.C)
	for _, stream := range []*applicationsRosterTransport{v2Transport, v3Transport, ownTransport, headersTransport, bodyTransport} {
		if stream.encoded.Load() != 1 || stream.received.Load() != 0 {
			t.Fatal("parked roster sent or received a further frame during quiet")
		}
	}
	if d.gate.Waiting() != 3 || f.store.gate.Waiting() != 2 {
		t.Fatal("parked roster lost admitted waiters")
	}

	// One rights edit changes both views. Two sequential edits could let
	// the second one land between the first edge's read and recheck.
	if !slices.ContainsFunc(v2.Applications, func(row core.ApplicationEntry) bool {
		return row.Descriptor.Name == v3Name
	}) {
		t.Fatal("the v2 seed did not include the row shared with v3")
	}
	if err := policy.policy.Set(f.self, ActionApplicationRead, "app:"+v3Name, false); err != nil {
		t.Fatal(err)
	}
	if next := readApplicationsRosterWait(t, bound, v2Reply); next.Outcome != core.ApplicationOutcomePage || next.Cursor == v2.Cursor {
		t.Fatalf("v2 read revocation did not invalidate the reading: %+v", next)
	} else {
		for _, row := range next.Applications {
			if row.Descriptor.Name == v3Name {
				t.Fatalf("v2 exposed revoked row: %+v", row)
			}
		}
	}
	v3Revoked := readApplicationsRosterWait(t, bound, v3Reply)
	ordinaryRevoked, err := applications.NewApplicationsSessionClient(bound, open()).Observe(v3Query)
	if err != nil || ordinaryRevoked.Outcome != v3Revoked.Outcome || v3Revoked.Outcome == applications.OutcomePage ||
		v3Revoked.Cursor != "" || len(v3Revoked.Registrations) != 0 {
		t.Fatalf("v3 parked revocation differed from its bounded read: parked=%+v ordinary=%+v err=%v", v3Revoked, ordinaryRevoked, err)
	}
	retitled, refile := fixtureFile(ownName, program, "Parked roster owner renamed")
	refile.Source, refile.Image, refile.ImageSize = file.Source, file.Image, file.ImageSize
	if republished := d.publishApplicationV3(bound, retitled, refile, "self", ""); republished.Outcome != legacy.ApplicationOutcomeApplied || republished.Revision == registered.Revision {
		t.Fatal("own registration did not change:", republished)
	}
	if next := readApplicationsRosterWait(t, bound, ownReply); next.Outcome != applications.OutcomeStale || len(next.Registrations) != 0 {
		t.Fatalf("ObserveOwn did not invalidate on its own registration change: %+v", next)
	}
	if sent := mailboxTestNote(f, headersName); sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	live := readApplicationsRosterWait(t, bound, headersReply)
	if live.Outcome != msg.OutcomePage || live.Revision == headers.Revision || len(live.Headers) != 1 || len(live.Messages) != 0 {
		t.Fatalf("Headers wait did not return the durable note: %+v", live)
	}
	if changed := d.withdrawInSession(bound, f.self, desktop, "native-agent", presence.Instance); changed.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(changed)
	}
	if next := readApplicationsRosterWait(t, bound, bodyReply); next.Outcome != msg.OutcomeForbidden || len(next.Messages) != 0 {
		t.Fatalf("body wait disclosed after exact inbox removal: %+v", next)
	}

	cutoff, closeCutoff := context.WithTimeout(bound, listen.DefaultFrameTimeout)
	defer closeCutoff()
	cutoffTransport := open()
	unchanged, parked, err := msg.NewMessagesSessionClient(cutoff, cutoffTransport).WaitHeadersWithFallback(headersName, live, 0)
	// The client ends the park when the clock reaches the deadline, which can be
	// a moment before the context's own timer marks it done.
	<-cutoff.Done()
	if err != nil || !parked || unchanged.Outcome != live.Outcome || unchanged.Revision != live.Revision || cutoff.Err() != context.DeadlineExceeded ||
		cutoffTransport.encoded.Load() != 1 || cutoffTransport.received.Load() != 0 {
		t.Fatalf("Headers cutoff did not retain the unchanged reading locally: %+v parked=%t err=%v", unchanged, parked, err)
	}

	// The same endpoint gets no negotiated hello on a one-shot connection.
	// Despite valid generated arguments, a forced park cannot reach the gate.
	legacyClient := core.NewApplicationsClient(parkedApplicationsFixtureTransport(func(request []byte) ([]byte, error) {
		return frame.ExchangeFrameContext(bound, applicationsRosterPark(request))
	}))
	if _, err := legacyClient.Observe("", wait); err == nil {
		t.Fatal("unnegotiated connection accepted a park")
	}
	select {
	case err := <-report:
		if !errors.Is(err, listen.ErrSessionProtocol) {
			t.Fatal(err)
		}
	case <-bound.Done():
		t.Fatal("missing unnegotiated park refusal")
	}
}
