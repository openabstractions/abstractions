//go:build oa_identitytest && windows

package main

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
	"unsafe"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// helperChat is the calls an agent helper makes for one host chat: its
// program's presence with a source context, the chat's allocation, and the
// chat's own presence that opens the chat context over that source.
type helperChat struct {
	t        *testing.T
	f        *messagesObserveRun
	app      string
	chat     string
	source   string
	program  string
	context  string
	chatInst string
	// process makes the presences name the caller's process, as the
	// native announce does, so the presence can be held.
	process bool
}

func (h *helperChat) announce(instance string, contexts ...string) wire.ApplicationChange {
	h.t.Helper()
	pin, err := h.f.other.call.RetainProcess()
	if err != nil {
		h.t.Fatal(err)
	}
	defer pin.Close()
	_, subject, session, proc, err := nativeInboxPeer(pin, time.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	list := []wire.ApplicationContext{}
	for _, c := range contexts {
		list = append(list, wire.ApplicationContext{Name: c})
	}
	presence := wire.ApplicationPresence{Application: h.app, Instance: instance, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: list}
	if h.process {
		return h.f.run.d.announceFromProcess(h.f.run.ctx, subject, session, &proc, presence)
	}
	return h.f.run.d.announceInSession(h.f.run.ctx, subject, session, presence)
}

// admitProgram announces the program and opens its source context.
func (h *helperChat) admitProgram() (wire.ApplicationChange, msg.ChatInboxChange) {
	h.t.Helper()
	p := h.announce("", h.source)
	if p.Outcome != wire.ApplicationOutcomeApplied {
		return p, msg.ChatInboxChange{}
	}
	h.program = p.Instance
	out, err := h.f.other.InboxOpenChat(p.Instance, h.source, "", msg.ChatBinding{})
	if err != nil {
		h.t.Fatal(err)
	}
	return p, out
}

// openChat allocates the chat over the program's source, then announces
// the chat's own presence and opens it.
func (h *helperChat) openChat() (msg.ChatInboxChange, wire.ApplicationChange, msg.ChatInboxChange) {
	h.t.Helper()
	claim := msg.ChatBinding{ChatID: h.chat, ChatTitle: "Kept", SourceInstance: h.program}
	allocated, err := h.f.other.InboxOpenChat(h.program, h.source, "", claim)
	if err != nil {
		h.t.Fatal(err)
	}
	if allocated.Outcome != msg.OutcomePage && allocated.Outcome != msg.OutcomeOpened {
		return allocated, wire.ApplicationChange{}, msg.ChatInboxChange{}
	}
	h.context = allocated.Context
	c := h.announce("", h.context)
	if c.Outcome != wire.ApplicationOutcomeApplied {
		return allocated, c, msg.ChatInboxChange{}
	}
	h.chatInst = c.Instance
	opened, err := h.f.other.InboxOpenChat(c.Instance, h.source, "ready", claim)
	if err != nil {
		h.t.Fatal(err)
	}
	return allocated, c, opened
}

// renew is the chat receiver's renewal of its open inbox.
func (h *helperChat) renew() msg.ChatInboxChange {
	h.t.Helper()
	out, err := h.f.other.InboxOpenChat(h.chatInst, h.source, "ready", msg.ChatBinding{ChatID: h.chat, SourceInstance: h.program})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

var (
	turnOffKernel32  = windows.NewLazySystemDLL("kernel32.dll")
	turnOffBeginRes  = turnOffKernel32.NewProc("BeginUpdateResourceW")
	turnOffUpdateRes = turnOffKernel32.NewProc("UpdateResourceW")
	turnOffEndRes    = turnOffKernel32.NewProc("EndUpdateResourceW")
)

// runnableAgentBuilds makes builds of the app that run as this test binary:
// the image carries the app's manifest resources, and bytes after the image
// tell the builds apart.
func runnableAgentBuilds(t *testing.T) func(tag string) []byte {
	t.Helper()
	exe := testProgram(t)
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(t.TempDir(), "agent-base.exe")
	if err := os.WriteFile(base, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	path, _ := windows.UTF16PtrFromString(base)
	h, _, callErr := turnOffBeginRes.Call(uintptr(unsafe.Pointer(path)), 0)
	if h == 0 {
		t.Fatalf("BeginUpdateResource: %v", callErr)
	}
	const rtRCData = 10
	names, payloads := personFolderResources()
	for i, name := range names {
		n, _ := windows.UTF16PtrFromString(name)
		if ok, _, callErr := turnOffUpdateRes.Call(h, rtRCData, uintptr(unsafe.Pointer(n)), 0, uintptr(unsafe.Pointer(&payloads[i][0])), uintptr(len(payloads[i]))); ok == 0 {
			turnOffEndRes.Call(h, 1)
			t.Fatalf("UpdateResource %s: %v", name, callErr)
		}
	}
	if ok, _, callErr := turnOffEndRes.Call(h, 0); ok == 0 {
		t.Fatalf("EndUpdateResource: %v", callErr)
	}
	image, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	resourceCodePageNeutral(t, image)
	return func(tag string) []byte {
		return append(slices.Clone(image), []byte("\x00oa-person-folder-build:"+tag)...)
	}
}

// resourceCodePageNeutral sets every resource data entry of the PE64 image
// to code page 0, as a resource compiler writes UTF-8 data.
func resourceCodePageNeutral(t *testing.T, image []byte) {
	t.Helper()
	u16 := func(o uint32) uint32 { return uint32(binary.LittleEndian.Uint16(image[o:])) }
	u32 := func(o uint32) uint32 { return binary.LittleEndian.Uint32(image[o:]) }
	pe := u32(60)
	count, opt := u16(pe+6), pe+24
	table := opt + u16(pe+20)
	rva := u32(opt + 112 + 16)
	at := uint32(0)
	for i := uint32(0); i < count; i++ {
		s := table + i*40
		if va, size := u32(s+12), u32(s+16); rva >= va && rva < va+size {
			at = u32(s+20) + rva - va
		}
	}
	if at == 0 {
		t.Fatal("the image has no resource section")
	}
	var walk func(off uint32, depth int)
	walk = func(off uint32, depth int) {
		n := u16(at+off+12) + u16(at+off+14)
		for i := uint32(0); i < n; i++ {
			child := u32(at + off + 16 + i*8 + 4)
			if depth < 2 {
				walk(child&0x7fffffff, depth+1)
				continue
			}
			binary.LittleEndian.PutUint32(image[at+child+8:], 0)
		}
	}
	walk(0, 0)
}

// turnOffChat is an agent app in the person's folder, registered under

// applications@3 and turned on by the Panel, whose running build holds a
// host chat through the native messages calls.
type turnOffChat struct {
	u    *personFolderUpdate
	f    *messagesObserveRun
	h    *helperChat
	stop func()
	host *applicationsHost
}

func newTurnOffChat(t *testing.T, signers map[string]identity.Code) *turnOffChat {
	t.Helper()
	u := newPersonFolderUpdateBuilt(t, signers, runnableAgentBuilds(t))
	d := u.run.d
	original := d.decide
	d.decide = func(ctx context.Context, s rights.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationAnnounce {
			return true, nil
		}
		return original(ctx, s, action, resource)
	}
	t.Cleanup(d.closeNativeInboxes)
	now := time.Now()
	store, err := openMessageStore(u.run.state, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	host := joinPressWork(t, &applicationsHost{directory: d, v3: u.host.v3, messages: store, messageRights: u.run.f.a.rights})
	c := &turnOffChat{u: u, host: host}
	c.start(t)
	c.h = &helperChat{t: t, f: c.f, app: fixturePanelApp, chat: "kept-chat", source: "native-source"}
	return c
}

// start runs a process of the build now at the app's path.
func (c *turnOffChat) start(t *testing.T) {
	t.Helper()
	call, stop := messages1608CallImage(t, c.u.program)
	calls, cancel := runtimeTestContext(t, c.u.run.ctx)
	t.Cleanup(cancel)
	c.stop = stop
	c.f = &messagesObserveRun{run: c.u.run, other: &messagesReceiver{host: c.host, call: call, ctx: calls}, otherProgram: c.u.program}
	if c.h != nil {
		c.h.f = c.f
	}
}

// turnOff is the person's Turn off on the Apps page.
func (c *turnOffChat) turnOff(t *testing.T) {
	t.Helper()
	entry, ok := c.entry()
	if !ok {
		t.Fatal("the app has no registration to turn off")
	}
	if out := c.u.run.d.changeApplicationV3(c.u.run.ctx, c.u.run.f.panel, fixturePanelApp, entry.Revision, "remove_person"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
}

func (c *turnOffChat) entry() (applicationV3Registration, bool) {
	d := c.u.run.d
	d.mu.RLock()
	defer d.mu.RUnlock()
	e, ok := d.v3.entries[fixturePanelApp]
	return e, ok
}

// turnOn is the person's Turn on of the turned-off app's row, the app's own
// registration when it starts again, and the Turn on of its registered row.
func (c *turnOffChat) turnOn(t *testing.T) {
	t.Helper()
	d := c.u.run.d
	all, err := d.v3.readRemovals(c.u.run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	revision := ""
	for _, r := range all.Removals {
		if r.Application == fixturePanelApp {
			revision = r.Revision
		}
	}
	if revision == "" {
		t.Fatal("the turned-off app has no Turn off record")
	}
	if got := c.u.host.turnOn(c.u.run.ctx, c.u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: revision}, func() error { return nil }); got.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("turn on of the removed row: %+v", got)
	}
	entry := c.u.register(t)
	if got := c.u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on of the registered row: %+v", got)
	}
	if !c.u.enrolled() {
		t.Fatal("Turn on did not enroll the app")
	}
}

// lapse is the helper's presence renewal while the app is off, which is
// refused, and the end of the presences' leases.
func (c *turnOffChat) lapse(t *testing.T) {
	t.Helper()
	if again := c.h.announce(c.h.chatInst, c.h.context); again.Outcome != wire.ApplicationOutcomeForbidden || again.Reason != appNotTurnedOn {
		t.Errorf("a turned-off app's chat renewed its presence with %+v, want forbidden %q", again, appNotTurnedOn)
	}
	// A helper that admits again starts with a fresh announcement.
	if fresh := c.h.announce("", c.h.source); fresh.Outcome != wire.ApplicationOutcomeForbidden || fresh.Reason != appNotTurnedOn {
		t.Errorf("a turned-off app announced itself with %+v, want forbidden %q", fresh, appNotTurnedOn)
	}
	d := c.u.run.d
	if !d.lock(c.u.run.ctx) {
		t.Fatal(c.u.run.ctx.Err())
	}
	d.expireLockedAt(d.now().Add(2 * time.Minute))
	_, live := d.instances[c.h.chatInst]
	d.unlock()
	if live {
		t.Fatal("the chat's presence outlived its lease")
	}
}

// place is the app's row in the places file at its program.
func (c *turnOffChat) place(t *testing.T) (enrollmentPlace, bool) {
	t.Helper()
	places, err := enrollmentPlacesForTests(c.u.run.d.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range places {
		if sameEnrollmentPlace(p, fixturePanelApp, c.u.run.d.owner, c.u.program) {
			return p, true
		}
	}
	return enrollmentPlace{}, false
}

// openBeforeTurnOff opens the app's program and its chat.
func (c *turnOffChat) openBeforeTurnOff(t *testing.T) {
	t.Helper()
	if p, out := c.h.admitProgram(); out.Outcome != msg.OutcomeOpened {
		t.Fatal("program before Turn off", p, out)
	}
	if a, p, o := c.h.openChat(); o.Outcome != msg.OutcomeOpened {
		t.Fatal("chat before Turn off", a, p, o)
	}
}

// Turn off and Turn on on the Apps page while a chat of the app is open:
// while off the chat's renewal names the app not turned on, and after Turn
// on the same chat of the same process opens again at the same context.
func TestChatOpensAgainAfterTurnOffAndTurnOn(t *testing.T) {
	c := newTurnOffChat(t, map[string]identity.Code{})
	c.openBeforeTurnOff(t)
	before := c.h.context
	kept, ok := c.place(t)
	if !ok {
		t.Fatal("the connected app has no place row")
	}
	c.turnOff(t)
	if held, ok := c.place(t); !ok || !held.held() || held.Identity != kept.Identity {
		t.Fatalf("Turn off did not hold the place: %+v %v", held, ok)
	}
	c.lapse(t)
	if off := c.h.renew(); off.Outcome != msg.OutcomeForbidden || off.Reason != appNotTurnedOn {
		t.Errorf("the chat while off answered %v %q, want forbidden %q", off.Outcome, off.Reason, appNotTurnedOn)
	}
	c.turnOn(t)
	if now, ok := c.place(t); !ok || now.held() || now.Identity != kept.Identity || now.KeptMs != kept.KeptMs {
		t.Fatalf("Turn on did not carry the identity: %+v %v, was %+v", now, ok, kept)
	}
	if p, out := c.h.admitProgram(); out.Outcome != msg.OutcomeOpened {
		t.Fatal("program after Turn on", p, out)
	}
	allocated, announced, opened := c.h.openChat()
	if opened.Outcome != msg.OutcomeOpened || c.h.context != before {
		t.Fatalf("the chat after Turn on: allocation %+v, presence %+v, open %+v at %q, before %q", allocated, announced, opened, c.h.context, before)
	}
}

// replace stops the running build and installs tag's build at the path, as
// an installer does while the app is off.
func (c *turnOffChat) replace(t *testing.T, tag string) {
	t.Helper()
	c.stop()
	if err := os.Rename(c.u.program, c.u.program+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, c.u.program, c.u.builds[tag])
}

// Another program placed at the app's path while it is off, in a folder the
// person can write, gets a new identity at Turn on: the old chat ends, and
// the place row holds the new identity. The first case is another unsigned
// image, the second another maker's signed image.
func TestOtherProgramAtThePathDoesNotInheritAfterTurnOn(t *testing.T) {
	stranger := personFolderMaker
	stranger.Organization, stranger.CommonName, stranger.Subject = "Other Publisher Inc", "Other Publisher Inc", "Other Publisher Inc"
	for _, tc := range []struct {
		name    string
		signers map[string]identity.Code
		tag     string
	}{
		{"unsigned", map[string]identity.Code{}, "n1"},
		{"other maker", map[string]identity.Code{"n": personFolderMaker, "other": stranger}, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTurnOffChat(t, tc.signers)
			c.openBeforeTurnOff(t)
			kept, ok := c.place(t)
			if !ok {
				t.Fatal("the connected app has no place row")
			}
			c.turnOff(t)
			c.replace(t, tc.tag)
			c.turnOn(t)
			now, ok := c.place(t)
			if !ok || now.held() || now.Identity == kept.Identity {
				t.Fatalf("the other program's place: %+v %v, was %+v", now, ok, kept)
			}
			c.start(t)
			if p, out := c.h.admitProgram(); out.Outcome != msg.OutcomeOpened {
				t.Fatal("the other program after Turn on", p, out)
			}
			allocated, announced, opened := c.h.openChat()
			if allocated.Outcome != msg.OutcomeEnded && opened.Outcome != msg.OutcomeEnded {
				t.Fatalf("the old chat under the other program: allocation %+v, presence %+v, open %+v", allocated, announced, opened)
			}
		})
	}
}

// While the app is off, an unknown instance of another program of the same
// account learns no reason, and its announcement answers the same word as
// one for an unregistered name; the turned-off program's own unknown instance
// learns it.
func TestUnknownInstanceOfAnotherProgramGetsNoReason(t *testing.T) {
	c := newTurnOffChat(t, map[string]identity.Code{})
	c.openBeforeTurnOff(t)
	c.turnOff(t)
	call, _ := messages1608CallImage(t, "")
	calls, cancel := runtimeTestContext(t, c.u.run.ctx)
	defer cancel()
	stranger := &messagesReceiver{host: c.host, call: call, ctx: calls}
	out, err := stranger.InboxOpenChat("not-an-instance", c.h.source, "ready", msg.ChatBinding{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Outcome != msg.OutcomeForbidden || out.Reason != "" {
		t.Fatalf("another program's unknown instance answered %v %q", out.Outcome, out.Reason)
	}
	other := rights.Subject{Account: c.u.run.d.owner, Program: c.u.program + ".other.exe"}
	claimed := c.u.run.d.announceInSession(c.u.run.ctx, other, "1", wire.ApplicationPresence{Application: fixturePanelApp, LeaseMs: 60000})
	if claimed.Outcome != wire.ApplicationOutcomeForbidden || claimed.Reason != announceNotOwned {
		t.Fatalf("another program announcing the turned-off app answered %+v", claimed)
	}
	unknown := c.u.run.d.announceInSession(c.u.run.ctx, other, "1", wire.ApplicationPresence{Application: "no-such-app", LeaseMs: 60000})
	if unknown != claimed {
		t.Fatalf("an unregistered name answered %+v, a name of another program %+v", unknown, claimed)
	}
	own, err := c.f.other.InboxOpenChat("not-an-instance", c.h.source, "ready", msg.ChatBinding{})
	if err != nil {
		t.Fatal(err)
	}
	if own.Outcome != msg.OutcomeForbidden || own.Reason != appNotTurnedOn {
		t.Fatalf("the turned-off program's unknown instance answered %v %q", own.Outcome, own.Reason)
	}
}

// A chat whose process ended before Turn off opens again after Turn on at
// its context, and the message waiting in it is still there.
func TestClosedChatReopensAfterTurnOffAndTurnOn(t *testing.T) {
	c := newTurnOffChat(t, map[string]identity.Code{})
	c.openBeforeTurnOff(t)
	before := c.h.context
	now := time.Now()
	actor := messageActor{Account: c.u.run.d.owner, Program: c.u.run.f.answerer.Program, Application: "sender-agent", Context: "source"}
	request := msg.SendRequest{To: "app:" + fixturePanelApp, Context: before, Kind: msg.KindNote, Body: "kept across Turn off", IdempotencyKey: "kept-across-turn-off", ExpiresUnixMs: now.Add(24 * time.Hour).UnixMilli()}
	if sent := c.host.messages.accept(c.u.run.ctx, actor, c.u.program, request, false, ""); sent.Outcome != msg.OutcomeSent {
		t.Fatalf("the message to the chat: %+v", sent)
	}
	queued := func() int {
		t.Helper()
		refs, err := c.host.messages.queueCandidates(c.u.run.ctx, c.u.run.d.owner, c.u.program, before)
		if err != nil {
			t.Fatal(err)
		}
		return len(refs)
	}
	if n := queued(); n != 1 {
		t.Fatalf("the chat holds %d messages before Turn off", n)
	}
	c.stop()
	c.turnOff(t)
	c.turnOn(t)
	c.start(t)
	if p, out := c.h.admitProgram(); out.Outcome != msg.OutcomeOpened {
		t.Fatal("program after Turn on", p, out)
	}
	allocated, announced, opened := c.h.openChat()
	if opened.Outcome != msg.OutcomeOpened || c.h.context != before {
		t.Fatalf("the closed chat after Turn on: allocation %+v, presence %+v, open %+v at %q, before %q", allocated, announced, opened, c.h.context, before)
	}
	if n := queued(); n != 1 {
		t.Fatalf("the closed chat holds %d messages after Turn on", n)
	}
}

// holdPresence is the helper's Hold on the chat's presence: the runtime
// keeps the lease while the hold lasts. It answers nil when the runtime
// refused the hold.
func (h *helperChat) holdPresence() *applicationPresenceHold {
	h.t.Helper()
	pin, err := h.f.other.call.RetainProcess()
	if err != nil {
		h.t.Fatal(err)
	}
	defer pin.Close()
	_, subject, session, proc, err := nativeInboxPeer(pin, time.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	d := h.f.run.d
	if !d.lock(h.f.run.ctx) {
		h.t.Fatal(h.f.run.ctx.Err())
	}
	defer d.unlock()
	hold, _ := d.installPresenceHoldLocked(subject, session, h.app, h.chatInst, proc)
	return hold
}

// renewHold is the end of one Hold's wait, answered as the Hold call
// answers it while Rights still permits the announcement, and the
// helper's next Hold. It reports false when the runtime ended the hold.
func (h *helperChat) renewHold(hold *applicationPresenceHold) (*applicationPresenceHold, bool) {
	h.t.Helper()
	d := h.f.run.d
	if !d.lock(h.f.run.ctx) {
		h.t.Fatal(h.f.run.ctx.Err())
	}
	result := d.settlePresenceHoldLocked(hold, wire.ApplicationOutcomeApplied)
	d.unlock()
	if result.Outcome != wire.ApplicationOutcomeApplied {
		return nil, false
	}
	next := h.holdPresence()
	return next, next != nil
}

// A chat that stays open and idle while its app is turned off and on again
// sends and receives once more after Turn on, without the person reopening
// it. The idle chat's helper only holds its presence: no renewal of the
// presence and no inbox open while the app is off.
func TestIdleChatSendsAndReceivesAfterTurnOffAndTurnOn(t *testing.T) {
	c := newTurnOffChat(t, map[string]identity.Code{})
	c.h.process = true
	c.openBeforeTurnOff(t)
	before := c.h.context
	hold := c.h.holdPresence()
	if hold == nil {
		t.Fatal("the open chat could not hold its presence")
	}
	c.turnOff(t)
	// The helper's holds end and start again while the app is off, for
	// longer than the presence lease.
	d := c.u.run.d
	live := true
	for range 3 {
		if hold, live = c.h.renewHold(hold); !live {
			break
		}
		if !d.lock(c.u.run.ctx) {
			t.Fatal(c.u.run.ctx.Err())
		}
		d.expireLockedAt(d.now().Add(2 * time.Minute))
		d.unlock()
	}
	if live {
		t.Error("a turned-off app's idle chat kept its presence")
	}
	c.turnOn(t)
	if live {
		// The helper believes its chat is still open.
		if out := c.h.renew(); out.Outcome != msg.OutcomeOpened {
			t.Fatalf("the idle chat's open after Turn on answered %v %q", out.Outcome, out.Reason)
		}
	} else {
		// The ended hold makes the helper admit again.
		if p, out := c.h.admitProgram(); out.Outcome != msg.OutcomeOpened {
			t.Fatal("program after Turn on", p, out)
		}
		allocated, announced, opened := c.h.openChat()
		if opened.Outcome != msg.OutcomeOpened || c.h.context != before {
			t.Fatalf("the idle chat after Turn on: allocation %+v, presence %+v, open %+v at %q, before %q", allocated, announced, opened, c.h.context, before)
		}
	}
	owner, _, _, ok := c.f.other.owner(c.h.chatInst, c.h.context)
	if !ok {
		t.Fatal("the idle chat owns no sender place after Turn on")
	}
	prepared, err := c.f.other.Prepare(c.h.chatInst, c.h.context, msg.PrepareRequest{Receiver: "app:sender-agent"})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Outcome == msg.OutcomeForbidden && prepared.Reason == "sender_not_connected" {
		t.Fatalf("a send from the idle chat after Turn on answered %v %q", prepared.Outcome, prepared.Reason)
	}
	now := time.Now()
	actor := messageActor{Account: d.owner, Program: c.u.run.f.answerer.Program, Application: "sender-agent", Context: "source"}
	request := msg.SendRequest{To: "app:" + fixturePanelApp, Context: before, Kind: msg.KindNote, Body: "after Turn on", IdempotencyKey: "idle-after-turn-on", ExpiresUnixMs: now.Add(24 * time.Hour).UnixMilli()}
	if sent := c.host.messages.accept(c.u.run.ctx, actor, c.u.program, request, false, ""); sent.Outcome != msg.OutcomeSent {
		t.Fatalf("the message to the idle chat: %+v", sent)
	}
	// The chat's owner reads its incoming queue; the sender's message
	// right is outside this test.
	refs, err := c.host.messages.queueCandidates(c.u.run.ctx, owner.Account, owner.Program, c.h.context)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 {
		t.Fatalf("the idle chat's queue holds %d messages after Turn on, want 1", len(refs))
	}
}
