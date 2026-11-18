//go:build windows

package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"errors"
	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A person on 0.9.0 connected the per-account Claude helper and let another
// app message it, with full tools. The 0.9.1 integration MSI installs the
// helper in the administrator's folder; the discovery scan takes over the
// legacy entry through registerIntegration. The connection, the other app's
// permission to message Claude and its full-tools rule stay, and nobody is
// asked.
func TestLegacyHelperTakeoverKeepsWhatThePersonAllowed(t *testing.T) {
	legacyHelperTakeover(t, "", "")
}

// A takeover stopped after any one of its writes is finished by the next
// start, with the same result. Only the disk survives the stop: the next
// start opens a new directory on the same folder, and 0.9.0's strict reader
// accepts self-registered.json at every stop.
func TestLegacyHelperTakeoverStoppedAfterEachWriteFinishes(t *testing.T) {
	for _, step := range []string{"moved", "noted", "removed", "registered", "restored"} {
		t.Run(step, func(t *testing.T) { legacyHelperTakeover(t, step, "") })
	}
}

// A person who turns Claude off after a takeover stopped between the carry
// and the note's removal keeps Claude off: the next start finishes the
// takeover without the old Connect.
func TestTurnOffAfterAStoppedTakeoverStays(t *testing.T) {
	legacyHelperTakeover(t, "restored", "turn off")
}

// A takeover stopped after the removal or the registration, whose next start
// cannot read the person's answers, waits with its note and finishes at the
// start after: Claude stays connected and nobody is asked.
func TestStoppedTakeoverWaitsForUnreadableAnswers(t *testing.T) {
	for _, step := range []string{"removed", "registered"} {
		t.Run(step, func(t *testing.T) { legacyHelperTakeover(t, step, "answers unreadable") })
	}
}

// A takeover stopped after the registration whose next start reads an
// installed image other than the one discovery admitted keeps its note and
// finishes at the start after, as a failed read does.
func TestStoppedTakeoverWaitsForTheAdmittedImage(t *testing.T) {
	legacyHelperTakeover(t, "registered", "image replaced")
}

// While takeovers.json cannot be read, a freshly installed helper still
// registers; at the next start the stopped takeover finishes and Claude is
// connected as before, with nobody asked.
func TestUnreadableTakeoverNotesHoldNoRegistration(t *testing.T) {
	legacyHelperTakeover(t, "removed", "notes unreadable")
}

// A takeover stopped after the removal whose notes were set aside as
// damaged loses the person's Connect, which the note held, and keeps every
// other app's permission to message Claude.
func TestSetAsideTakeoverNotesKeepTheSendersPermits(t *testing.T) {
	legacyHelperTakeover(t, "removed", "notes set aside")
}

// A takeover stopped after the legacy entry went, then a factory reset by
// 0.9.0, which leaves the takeover note: the update connects nobody through
// the note, because the person's answer is gone.
func TestFactoryResetBy090DropsAStoppedTakeover(t *testing.T) {
	legacyHelperTakeover(t, "removed", "reset")
}

// A note whose mark is invalid is dropped and leaves self-registered.json
// readable and unchanged.
func TestInvalidTakeoverNoteChangesNothing(t *testing.T) {
	legacyHelperTakeover(t, "removed", "invalid note")
}

func legacyHelperTakeover(t *testing.T, stopAt, between string) {
	t.Setenv("APPDATA", t.TempDir())
	const claude = "oa-claude-integration"
	sender := rwire.Subject{Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "sender.exe"))}
	host := rwire.Subject{Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "claude.exe"))}
	var once sync.Once
	// The message store of the runtime: a note from the sender waits for
	// Claude while the update runs.
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var waiting msg.SendRequest
	var from messageActor
	stopped := false
	stop := func(*unsignedRun) {
		if stopAt == "" {
			return
		}
		previous := takeoverStep
		takeoverStep = func(step string) error {
			if step == stopAt && !stopped {
				stopped = true
				return errors.New("the takeover stopped at " + step)
			}
			return previous(step)
		}
		t.Cleanup(func() { takeoverStep = previous })
	}
	run, root := discoverClaudeHelper(t, func(run *unsignedRun, helper string) {
		once.Do(func() {
			r := run.f.a.rights
			for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage, grants.ApplicationMessageFullToolsAction} {
				if err := r.policy.RegisterAction(action); err != nil {
					t.Fatal(err)
				}
			}
			wireTakeoverRun(t, run)
			// The rights policy outlives a directory reopen in this test, and
			// its message permits are configured once.
			if err := r.configureMessagePermits(run.d); err != nil {
				t.Fatal(err)
			}
		})
		if helper != claude {
			return
		}
		old := perAccountHelper(t, helper)
		if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old, []byte("0.9.0 per-account helper"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The 0.9.0 copy holds the name, as the person's answer left it.
		holder := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(old)}
		if err := run.f.a.rights.policy.Set(holder, grants.ApplicationReceiveAction, "app:"+helper, true); err != nil {
			t.Fatal(err)
		}
		agent1478Register(t, run.selfRegisteredRun, helper, old)
		agent1478Set(t, run.selfRegisteredRun, helper, "", true)
		answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
		sender.Account = run.d.owner
		policy := run.f.a.rights.policy
		if err := policy.Set(sender, ActionApplicationMessage, "app:"+helper, true); err != nil {
			t.Fatal(err)
		}
		if err := policy.Set(sender, grants.ApplicationMessageFullToolsAction, "app:"+helper, true); err != nil {
			t.Fatal(err)
		}
		from = messageActor{Account: run.d.owner, Program: sender.Program, Application: "sender", Context: "source"}
		waiting = msg.SendRequest{To: "app:" + helper, Context: "chat", Kind: msg.KindNote, Subject: "waiting", Body: "sent before the update",
			IdempotencyKey: "waiting", ExpiresUnixMs: time.Now().Add(takeoverMessageLife).UnixMilli()}
		if out := store.accept(run.ctx, from, helper, waiting, false, ""); out.Outcome != msg.OutcomeSent {
			t.Fatalf("the waiting message was not accepted: %+v", out)
		}
		// The person let the Claude host answer questions.
		host.Account = run.d.owner
		if err := policy.Set(host, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
			t.Fatal(err)
		}
	}, stop)
	var kept []byte
	if stopAt != "" {
		if !stopped {
			t.Fatalf("the takeover did not reach %s", stopAt)
		}
		if raw := selfRegisteredBytes(t, run); raw != nil {
			ninetyZeroAccepts(t, raw)
		}
		switch between {
		case "reset":
			// 0.9.0's factory reset list, which has no takeover note.
			for _, name := range []string{"self-registered.json", "descriptors.json"} {
				if err := os.Remove(filepath.Join(run.d.dir, name)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if err := os.Remove(run.f.bookPath); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			book, err := asks.LoadApplicationBook(run.f.bookPath)
			if err != nil {
				t.Fatal(err)
			}
			run.f.a.book = book
		case "invalid note":
			path := filepath.Join(run.d.dir, takeoverNotesFile)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			notes := map[string]takeoverNote{}
			if err := json.Unmarshal(raw, &notes); err != nil {
				t.Fatal(err)
			}
			note := notes[claude]
			agent := *note.Mark.Agent
			agent.Binding = "not a binding"
			note.Mark.Agent = &agent
			notes[claude] = note
			if raw, err = json.Marshal(notes); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			kept = selfRegisteredBytes(t, run)
		}
		if between == "turn off" {
			installed := filepath.Join(root, claude, claude+".exe")
			if !run.d.lock(run.ctx) {
				t.Fatal("lock")
			}
			err := run.d.withRegistrationLegacyEditLocked(run.ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
				return run.d.endProgramLocked(run.ctx, identity.NormalizeSubjectProgram(installed), legacy)
			}, nil, false, false)
			run.d.unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		// The next start opens the folder anew and runs discovery again.
		reopenTakeoverRun(t, run)
		if between == "notes unreadable" || between == "notes set aside" {
			// takeovers.json cannot be read at this start, and a fresh
			// Codex helper was installed meanwhile.
			path := filepath.Join(run.d.dir, takeoverNotesFile)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if between == "notes set aside" {
				if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			placeHelper(t, root, "codex", "oa-codex-integration")
			run.d.discoverIntegrations(run.ctx)
			if _, f, ok := agentEntryAndFile(run, "oa-codex-integration"); !ok || f.Source.Program == "" {
				t.Fatal("the fresh Codex helper did not register while the notes could not be read")
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Logf("a question was open in the pass without the notes: %s", open[0].Key)
				t.Fail()
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if between == "notes set aside" {
				raw = nil
			} else if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			reopenTakeoverRun(t, run)
		}
		if between == "answers unreadable" {
			// The person's answers cannot be read at this start; the note
			// stays and the takeover waits for the next start.
			run.d.agentQuestions = nil
			run.d.discoverIntegrations(run.ctx)
			if _, err := os.Stat(filepath.Join(run.d.dir, takeoverNotesFile)); err != nil {
				t.Fatalf("the takeover note went while the answers could not be read: %v", err)
			}
			reopenTakeoverRun(t, run)
		}
		if between == "image replaced" {
			// The installed image is read with another file key than the
			// registration admitted; the carry waits with its note.
			installed := identity.NormalizeSubjectProgram(filepath.Join(root, claude, claude+".exe"))
			read := run.d.agentImage
			if read == nil {
				read = readApplicationAgentImage
			}
			run.d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
				image, err := read(ctx, program, binding)
				if identity.NormalizeSubjectProgram(program) == installed {
					image.Key += "-replaced"
				}
				return image, err
			}
			run.d.discoverIntegrations(run.ctx)
			if _, err := os.Stat(filepath.Join(run.d.dir, takeoverNotesFile)); err != nil {
				t.Fatalf("the takeover note went while another image was read: %v", err)
			}
			if !run.d.lock(run.ctx) {
				t.Fatal("lock")
			}
			marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
			run.d.unlock()
			if err == nil && marks[claude].Kind == "agent" {
				t.Fatal("the enrollment was carried to an image discovery did not admit")
			}
			reopenTakeoverRun(t, run)
		}
		run.d.discoverIntegrations(run.ctx)
	}
	if raw := selfRegisteredBytes(t, run); raw != nil {
		ninetyZeroAccepts(t, raw)
	}
	if _, err := os.Stat(filepath.Join(run.d.dir, takeoverNotesFile)); !os.IsNotExist(err) {
		t.Fatalf("the takeover note stayed after the carry: %v", err)
	}
	// A further start changes nothing.
	settled := selfRegisteredBytes(t, run)
	reopenTakeoverRun(t, run)
	run.d.discoverIntegrations(run.ctx)
	if again := selfRegisteredBytes(t, run); string(again) != string(settled) {
		t.Fatalf("a second carry changed self-registered.json:\n%s\n%s", settled, again)
	}
	installed := filepath.Join(root, claude, claude+".exe")
	if _, f, ok := agentEntryAndFile(run, claude); !ok || !oasetup.SamePrograms(f.Source.Program, installed) {
		t.Fatalf("the installed helper did not take over: %v %+v", ok, f.Source)
	}
	if kept != nil {
		if got := selfRegisteredBytes(t, run); string(got) != string(kept) {
			t.Fatalf("an invalid note changed self-registered.json:\n%s\n%s", kept, got)
		}
	}
	if between == "reset" {
		marks := map[string]selfMark{}
		if raw := selfRegisteredBytes(t, run); raw != nil {
			if err := decodeApplicationSelfMarks(raw, &marks); err != nil {
				t.Fatal(err)
			}
		}
		if m, ok := marks[claude]; ok && enrolledMark(m) {
			t.Fatalf("the note wrote the reset Connect back: %+v", m.Agent)
		}
	}
	if between != "" && between != "answers unreadable" && between != "notes unreadable" && between != "notes set aside" && between != "image replaced" {
		if state := agentEnrollmentState(t, run, claude); state == applications.AgentEnrollmentStateEnrolled {
			t.Fatal("the stopped takeover brought back a Connect the person turned off")
		}
		return
	}
	if state := agentEnrollmentState(t, run, claude); state != applications.AgentEnrollmentStateEnrolled && between != "notes set aside" {
		t.Fatalf("the person's Connect did not carry: %s", state)
	}
	if !agentRulePermitted(t, run, sender, ActionApplicationMessage, "app:"+claude) {
		t.Fatal("the other app lost its permission to message Claude")
	}
	if !agentRulePermitted(t, run, sender, grants.ApplicationMessageFullToolsAction, "app:"+claude) {
		t.Fatal("the other app lost its full-tools rule toward Claude")
	}
	now := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(installed)}
	if !agentRulePermitted(t, run, now, grants.ApplicationReceiveAction, "app:"+claude) {
		t.Fatal("the installed helper does not hold Claude's name")
	}
	if !agentRulePermitted(t, run, host, rights.MetaAnswerAction, rights.MetaScopeApps) {
		t.Fatal("the host's answering yes did not survive the helper takeover")
	}
	oldPath := identity.NormalizeSubjectProgram(perAccountHelper(t, claude))
	snapshot, err := run.f.a.rights.policy.RevokingSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range snapshot.Rules {
		if identity.SameSubjectProgram(rule.Subject.Program, oldPath) {
			t.Fatalf("a rule still names the per-account path: %+v", rule)
		}
	}
	// The installed helper attaches as Claude and receives the waiting
	// message once: the sender's permission to message Claude still admits it.
	permitted := map[string]string{}
	if agentRulePermitted(t, run, sender, ActionApplicationMessage, "app:"+claude) {
		permitted = messagesPermitted(t, store, from, claude, waiting.Context)
	}
	first := store.bodyPage(run.ctx, from.Account, claude, waiting.Context, "installed-helper", "", permitted)
	if first.Outcome != msg.OutcomePage || len(first.Messages) != 1 {
		t.Fatalf("the waiting message did not arrive after the update: %+v", first)
	}
	again := store.bodyPage(run.ctx, from.Account, claude, waiting.Context, "installed-helper", first.Cursor, permitted)
	if len(again.Messages) != 0 {
		t.Fatalf("the waiting message arrived twice: %+v", again)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("the update asked the person: %s", open[0].Key)
	}
}

func agentEntryAndFile(run *unsignedRun, name string) (applicationV3Registration, applicationV3ManifestFile, bool) {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	e, ok := run.d.v3.entries[name]
	return e, run.d.v3.files[name], ok
}

// discoverClaudeHelper lays the Claude helper out as its MSI installs it,
// runs before, and runs one discovery pass.
func discoverClaudeHelper(t *testing.T, before func(run *unsignedRun, helper string), stop func(*unsignedRun)) (*unsignedRun, string) {
	const helper = "oa-claude-integration"
	source := privateInput(t, "..", "adopters", "claude", "manifest")
	run, root := newIntegrationRun(t)
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	run.f.a.rights.policy.Definitions = catalog
	raw, err := os.ReadFile(filepath.Join(source, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.ReadFile(filepath.Join(source, "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, helper)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, helper+".exe"), manifestPE(raw, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, helper+".panel-manifest.json"), panel, 0o600); err != nil {
		t.Fatal(err)
	}
	before(run, helper)
	stop(run)
	run.d.discoverIntegrations(run.ctx)
	return run, root
}

// wireTakeoverRun connects run's directory to the runtime's rights and
// questions, as a runtime start does.
func wireTakeoverRun(t *testing.T, run *unsignedRun) {
	t.Helper()
	agent1478Attach(t, run.selfRegisteredRun)
	r := run.f.a.rights
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	run.d.receiveGrant = r.receiveGrant
	run.d.receiveReleased = r.releaseReceiveName
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	run.d.takeOverName = r.takeOverName
	run.d.nameHeldBy = r.nameHeldBy
	run.d.nameRefused = r.nameRefused
	r.applications = run.d
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
}

// reopenTakeoverRun drops run's directory and opens a new one on the same
// state folder.
func reopenTakeoverRun(t *testing.T, run *unsignedRun) {
	t.Helper()
	// The message permits stay configured on the rights policy; the new
	// directory blocks messages through the same rights.
	block := run.d.messageBlock
	run.start(t)
	wireTakeoverRun(t, run)
	run.d.messageBlock = block
}

func selfRegisteredBytes(t *testing.T, run *unsignedRun) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return raw
}

// 0.9.0's strict reader refuses a mark that carries a field it does not
// know, which is why the takeover note lives in its own file.
func TestNinetyZeroRefusesATakeoverField(t *testing.T) {
	raw := []byte(`{"oa-claude-integration":{"kind":"agent","program":"C:\\a.exe","agent":{"account":"acct","state":"enrolled","takeover_to":"C:\\b.exe"}}}`)
	if err := decodeApplicationSelfMarks(raw, &map[string]selfMark{}); err == nil {
		t.Fatal("the strict reader accepted takeover_to")
	}
}

// placeHelper lays out the adopter helper name as its MSI installs it under
// root. Codex's manifests are serve's own copy in testdata/agent-helpers.
func placeHelper(t *testing.T, root, adopter, name string) {
	t.Helper()
	source := filepath.Join("testdata", "agent-helpers", name)
	if adopter != "codex" {
		source = filepath.Join(privateInput(t, "..", "adopters"), adopter, "cmd", name)
	}
	raw, err := os.ReadFile(filepath.Join(source, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, name+".exe"), manifestPE(raw, false), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Only the exact program and account that hold a name's receive continue
// the name; another program holding it keeps the message reservation.
func TestNameHeldByComparesTheExactHolder(t *testing.T) {
	run := newSelfRegisteredRun(t)
	r := run.f.a.rights
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	if err := r.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	holder := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "holder.exe"))}
	other := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "installed.exe"))}
	if err := r.policy.Set(holder, grants.ApplicationReceiveAction, "app:oa-claude-integration", true); err != nil {
		t.Fatal(err)
	}
	if own, err := r.nameHeldBy(run.ctx, "oa-claude-integration", holder); err != nil || !own {
		t.Fatalf("the holder does not hold its name: %v %v", own, err)
	}
	if own, err := r.nameHeldBy(run.ctx, "oa-claude-integration", other); err != nil || own {
		t.Fatalf("another program reads as the holder: %v %v", own, err)
	}
	ctx := context.Background()
	if integrationNameCarried(ctx, "oa-claude-integration") {
		t.Fatal("a registration with no carried name skips the reservation")
	}
}

// An installed image that holds its name's receive with no registration
// continues the name only when the person did not remove it: a removal on
// record keeps it unregistered, and the senders' permits stay gone, on every
// discovery pass.
func TestRemovedNameIsNotCarriedByItsReceive(t *testing.T) {
	const claude = "oa-claude-integration"
	sender := rwire.Subject{Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "sender.exe"))}
	run, root := discoverClaudeHelper(t, func(run *unsignedRun, helper string) {
		if helper != claude {
			return
		}
		r := run.f.a.rights
		for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage, grants.ApplicationMessageFullToolsAction} {
			if err := r.policy.RegisterAction(action); err != nil {
				t.Fatal(err)
			}
		}
		wireTakeoverRun(t, run)
		if err := r.configureMessagePermits(run.d); err != nil {
			t.Fatal(err)
		}
	}, func(*unsignedRun) {})
	installed := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(root, claude, claude+".exe"))}
	entry, ok := agentEntryFor(t, run, claude)
	if !ok {
		t.Fatal("the installed helper did not register")
	}
	// The person connected Claude, and a sender may message it, before the
	// person removes it.
	agent1478Set(t, run.selfRegisteredRun, claude, "", true)
	answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, claude).ID, "keep")
	agent1478Wait(t, run.selfRegisteredRun, claude, "enrolled")
	policy := run.f.a.rights.policy
	sender.Account = run.d.owner
	if err := policy.Set(sender, ActionApplicationMessage, "app:"+claude, true); err != nil {
		t.Fatal(err)
	}
	if entry, ok = agentEntryFor(t, run, claude); !ok {
		t.Fatal("Claude has no entry to remove")
	}
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, claude, entry.Revision, "remove_person"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the person's Remove did not apply: %+v", out)
	}
	// The image holds the name's receive with no registration.
	if err := policy.Set(installed, grants.ApplicationReceiveAction, "app:"+claude, true); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		run.d.discoverIntegrations(run.ctx)
		if _, ok := agentEntryFor(t, run, claude); ok {
			t.Fatalf("pass %d registered a name the person removed", pass)
		}
		if _, err := os.Stat(filepath.Join(run.d.dir, takeoverNotesFile)); !os.IsNotExist(err) {
			t.Fatalf("pass %d wrote a takeover note: %v", pass, err)
		}
		if agentRulePermitted(t, run, sender, ActionApplicationMessage, "app:"+claude) {
			t.Fatalf("pass %d kept the sender's permit to a removed name", pass)
		}
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("discovery asked the person: %s", open[0].Key)
	}
}

// takeoverMessageLife is the waiting message's lifetime: an hour, far past
// any run of this test, so only the update can remove it.
const takeoverMessageLife = time.Hour
