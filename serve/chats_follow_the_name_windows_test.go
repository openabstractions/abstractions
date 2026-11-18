//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// olderChatRelease is a published release's own message-store program, built
// by scripts/older_chat_store.py.
type olderChatRelease struct{ name, program string }

// olderChatProgramName is the cached program's name, which follows the
// tool's text as scripts/older_chat_store.py names it.
func olderChatProgramName(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "older-chat-store", "olderchats_test.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))
	return "olderchats-" + hex.EncodeToString(sum[:])[:12] + ".test.exe"
}

func olderChatReleases(t *testing.T) []olderChatRelease {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "older-chat-store", "releases.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	// The programs are built from this workspace's own history.
	privateInput(t, "..", "scripts", "older_chat_store.py")
	common, err := exec.Command("git", "rev-parse", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(string(common))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join("..", dir)
	}
	cache := filepath.Join(filepath.Dir(dir), ".forks", "older-chat-store")
	out := []olderChatRelease{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r", ""), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, commit, _ := strings.Cut(line, "\t")
		program := filepath.Join(cache, commit, olderChatProgramName(t))
		if _, err := os.Stat(program); err != nil {
			t.Fatalf("%s's message-store program is missing (%v); run py -3.12 scripts/older_chat_store.py", name, err)
		}
		out = append(out, olderChatRelease{name, program})
	}
	return out
}

func (r olderChatRelease) run(t *testing.T, test string, env ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), r.program, "-test.run", "^"+test+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s's %s: %v\n%s", r.name, test, err, out)
	}
	scan := bufio.NewScanner(bytes.NewReader(out))
	for scan.Scan() {
		if line, ok := strings.CutPrefix(scan.Text(), "OLDER-CHATS "); ok {
			return []byte(line)
		}
	}
	t.Fatalf("%s's %s printed nothing:\n%s", r.name, test, out)
	return nil
}

// olderChats is what an older release wrote: the inbox of chat-1, which
// has a Keep receipt, and of chat-2, which has none, and the question waiting
// in chat-1.
type olderChats struct{ Plan, Notes, Sent string }

func (r olderChatRelease) write(t *testing.T, dir, account, program, enrollment, sender string, env ...string) olderChats {
	t.Helper()
	raw := r.run(t, "TestOlderChatStoreWrite", append([]string{"OA_OC_MODE=write", "OA_OC_DIR=" + dir, "OA_OC_ACCOUNT=" + account, "OA_OC_PROGRAM=" + program,
		"OA_OC_IDENTITY=" + enrollment, "OA_OC_KEPT_MS=1", "OA_OC_SENDER=" + sender}, env...)...)
	var out olderChats
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type olderChatRow struct{ Program, Chat, Context, Title string }

func (r olderChatRelease) read(t *testing.T, dir, account string, programs ...string) []olderChatRow {
	t.Helper()
	raw := r.run(t, "TestOlderChatStoreRead", "OA_OC_MODE=read", "OA_OC_DIR="+dir, "OA_OC_ACCOUNT="+account, "OA_OC_PROGRAMS="+strings.Join(programs, "|"))
	var rows []olderChatRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// movedChatsSenderEnv, when set, gives the older release's writer the
// environment of a paired PC's question to app, whose image has key.
var movedChatsSenderEnv func(app, key string) []string

// movedChatsKeep is the Keep identity the person gave the per-account helper
// in the running test; the older release's receipts name it.
var movedChatsKeep string

// movedClaudeChats runs the update from release for Claude: the per-account
// helper registered, connected and holding its name, with two chats that
// release's own code retained. The installed integration is placed and
// discovery takes over the name. stopAt stops the takeover after that step
// once. It returns the run, the old and installed programs and the chats.
func movedClaudeChats(t *testing.T, release olderChatRelease, stopAt string, beforeMove ...func(run *unsignedRun, old string, chats olderChats)) (*unsignedRun, string, string, olderChats) {
	t.Helper()
	t.Setenv("APPDATA", t.TempDir())
	var old string
	var chats olderChats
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
		r := run.f.a.rights
		for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage} {
			if err := r.policy.RegisterAction(action); err != nil {
				t.Fatal(err)
			}
		}
		wireTakeoverRun(t, run)
		old = perAccountHelper(t, helper)
		if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old, []byte("per-account helper"), 0o600); err != nil {
			t.Fatal(err)
		}
		old = identity.NormalizeSubjectProgram(old)
		holder := rwire.Subject{Account: run.d.owner, Program: old}
		if err := r.policy.Set(holder, grants.ApplicationReceiveAction, "app:"+helper, true); err != nil {
			t.Fatal(err)
		}
		agent1478Register(t, run.selfRegisteredRun, helper, old)
		agent1478Set(t, run.selfRegisteredRun, helper, "", true)
		answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
		sender := ""
		if len(beforeMove) != 0 {
			sender = movedChatsSender(t)
		}
		// The Keep is read without a chat read, so the store first reads its
		// chats after the older release wrote them, as on the person's PC.
		keepCarry := run.d.chatKeepCarry
		run.d.chatKeepCarry = nil
		var image applicationAgentImage
		if view := run.d.currentAgentEnrollmentImage(run.ctx, helper, &image); view.Enrollment == nil || image.enrollmentIdentity == "" {
			t.Fatalf("the per-account helper's Keep: %+v", view)
		}
		run.d.chatKeepCarry = keepCarry
		movedChatsKeep = image.enrollmentIdentity
		var env []string
		if movedChatsSenderEnv != nil {
			env = movedChatsSenderEnv(helper, image.Key)
		}
		chats = release.write(t, run.state, run.d.owner, old, movedChatsKeep, sender, env...)
		for _, f := range beforeMove {
			f(run, old, chats)
		}
	}, stop)
	if stopAt != "" && !stopped {
		t.Fatalf("the takeover did not reach %s", stopAt)
	}
	installed := identity.NormalizeSubjectProgram(filepath.Join(root, "oa-claude-integration", "oa-claude-integration.exe"))
	return run, old, installed, chats
}

func chatStoreOf(t *testing.T, run *unsignedRun) *messageStore {
	t.Helper()
	store, err := openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// chatRowsUnder lists the inboxes and titles of program's retained chats.
func chatRowsUnder(t *testing.T, run *unsignedRun, program string) map[string]string {
	t.Helper()
	rows, err := chatStoreOf(t, run).retainedChats(run.ctx, run.d.owner, program)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		out[row.Context] = row.Title
	}
	return out
}

// chatFileTimes is the modification time of every file of the store's chat
// folders.
func chatFileTimes(t *testing.T, state string) map[string]time.Time {
	t.Helper()
	out := map[string]time.Time{}
	for _, folder := range []string{"sequences", "starts"} {
		root := filepath.Join(state, "messages", folder)
		if _, err := os.Stat(root); err != nil {
			root = filepath.Join(state, folder)
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			out[path] = info.ModTime()
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return out
}

// A takeover stopped after the name's rules moved carries the chats at the
// next pass, before the registration, and a third pass writes nothing.
func TestMovedChatCarryRepeatsAfterAStop(t *testing.T) {
	release := olderChatReleases(t)[0]
	run, old, installed, chats := movedClaudeChats(t, release, "moved")
	if _, f, ok := agentEntryAndFile(run, "oa-claude-integration"); ok && oasetup.SamePrograms(f.Source.Program, installed) {
		t.Fatal("the stopped takeover registered the installed image")
	}
	if got := chatRowsUnder(t, run, installed); len(got) != 0 {
		t.Fatalf("chats carried before the registry proved the move: %v", got)
	}
	reopenTakeoverRun(t, run)
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := agentEntryAndFile(run, "oa-claude-integration"); !ok || !oasetup.SamePrograms(f.Source.Program, installed) {
		t.Fatalf("the next pass did not register the installed image: %v %+v", ok, f.Source)
	}
	want := map[string]string{chats.Plan: "Plan", chats.Notes: "Notes"}
	for name, rows := range map[string]map[string]string{"installed": chatRowsUnder(t, run, installed), "former": chatRowsUnder(t, run, old)} {
		if len(rows) != len(want) || rows[chats.Plan] != "Plan" || rows[chats.Notes] != "Notes" {
			t.Fatalf("the %s program's chats: %v, want %v", name, rows, want)
		}
	}
	settled := chatFileTimes(t, run.state)
	reopenTakeoverRun(t, run)
	run.d.discoverIntegrations(run.ctx)
	if again := chatFileTimes(t, run.state); len(again) != len(settled) {
		t.Fatalf("a third pass changed the chat files: %d then %d", len(settled), len(again))
	} else {
		for path, at := range settled {
			if !again[path].Equal(at) {
				t.Fatalf("a third pass wrote %s", path)
			}
		}
	}
}

// After the carry, 0.9.0's and preview .4's own readers open the chat folder
// and list the former program's chats with their titles, and the installed
// program's carried rows with the same inboxes.
func TestMovedChatsOpenUnderNinetyZero(t *testing.T) {
	for _, release := range olderChatReleases(t) {
		t.Run(release.name, func(t *testing.T) {
			run, old, installed, chats := movedClaudeChats(t, release, "")
			for _, reader := range olderChatReleases(t) {
				rows := reader.read(t, run.state, run.d.owner, old, installed)
				got := map[string]int{}
				for _, row := range rows {
					if row.Context == chats.Plan && row.Title == "Plan" || row.Context == chats.Notes && row.Title == "Notes" {
						got[row.Program]++
					}
				}
				if got[old] != 2 || got[installed] != 2 {
					t.Fatalf("%s's reader lists %+v", reader.name, rows)
				}
			}
		})
	}
}

// A program that registers itself under a name another program holds is
// refused, by the name's holder or by conflict "program", and gets none of that app's chats.
func TestNamedProgramGetsNoChats(t *testing.T) {
	release := olderChatReleases(t)[0]
	run, _, installed, _ := movedClaudeChats(t, release, "")
	if got := chatRowsUnder(t, run, installed); len(got) != 2 {
		t.Fatalf("the installed program's chats: %v", got)
	}
	_, f, ok := agentEntryAndFile(run, "oa-claude-integration")
	if !ok {
		t.Fatal("no registration")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(f.Source.Program), "oa-claude-integration.exe"))
	if err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(t.TempDir(), "named.exe")
	if err := os.WriteFile(named, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	change := run.d.registerApplicationV3(run.ctx, rwire.Subject{Account: run.d.owner, Program: named}, fileid.Self, named, "")
	if change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("a program stating a held name was registered: %s", change.Reason)
	}
	if got := chatRowsUnder(t, run, identity.NormalizeSubjectProgram(named)); len(got) != 0 {
		t.Fatalf("the named program got chats: %v", got)
	}
}

// movedChatsSender is the program of the app that asked the question the
// older release queued.
func movedChatsSender(t *testing.T) string {
	t.Helper()
	return identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "sender.exe"))
}

// pageFor reads the body page of inbox for program as owner, with every
// waiting record permitted, and acknowledges after when it is not empty.
func pageFor(t *testing.T, run *unsignedRun, store *messageStore, program, inbox, owner, after string) msg.Page {
	t.Helper()
	refs, err := store.queueCandidates(run.ctx, run.d.owner, program, inbox)
	if err != nil {
		t.Fatal(err)
	}
	permitted := map[string]string{}
	for _, ref := range refs {
		permitted[ref.Key] = ref.Token
	}
	page := store.bodyPage(run.ctx, run.d.owner, program, inbox, owner, after, permitted)
	if page.Outcome != msg.OutcomeSent && page.Outcome != msg.OutcomePage && len(page.Messages) == 0 && page.Outcome == msg.OutcomeUnavailable {
		t.Fatalf("page unavailable: %+v", page)
	}
	return page
}

func pageBodies(page msg.Page) []string {
	out := []string{}
	for _, m := range page.Messages {
		out = append(out, m.Body)
	}
	return out
}

// A question the older release queued in a chat, and handed to the former
// helper's page without an acknowledgement, reaches the installed program at
// the chat's own inbox after the move, beside a question sent after the
// move. Each is read once: after the installed program acknowledges the
// page, neither program's inbox shows them again.
func TestMovedChatKeepsItsInboxAndWaitingMessages(t *testing.T) {
	release := olderChatReleases(t)[0]
	formerOwner := messageDeliveryOwner("windows:1", "former", identity.Process{})
	run, old, installed, chats := movedClaudeChats(t, release, "", func(run *unsignedRun, old string, chats olderChats) {
		if got := pageBodies(pageFor(t, run, chatStoreOf(t, run), old, chats.Plan, formerOwner, "")); len(got) != 1 {
			t.Fatalf("the former helper's page before the move: %v", got)
		}
	})
	store := chatStoreOf(t, run)
	actor := messageActor{Account: run.d.owner, Program: movedChatsSender(t), Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:oa-claude-integration", Context: chats.Plan, Kind: msg.KindQuestion, Subject: "question", Body: "sent after the move",
		IdempotencyKey: "after-move", ExpiresUnixMs: time.Now().Add(movedChatsMessageLife).UnixMilli(), AnswerByUnixMs: time.Now().Add(movedChatsAnswerBy).UnixMilli()}
	if got := store.accept(run.ctx, actor, installed, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	owner := messageDeliveryOwner("windows:1", "installed", identity.Process{})
	page := pageFor(t, run, store, installed, chats.Plan, owner, "")
	got := pageBodies(page)
	slices.Sort(got)
	if !slices.Equal(got, []string{"sent after the move", "waiting before the move"}) {
		t.Fatalf("the installed program's page at inbox %s: %v", chats.Plan, got)
	}
	if again := pageBodies(pageFor(t, run, store, installed, chats.Plan, owner, page.Cursor)); len(again) != 0 {
		t.Fatalf("acknowledged messages shown again: %v", again)
	}
	if former := pageBodies(pageFor(t, run, store, old, chats.Plan, formerOwner, "")); len(former) != 0 {
		t.Fatalf("the former program's inbox still shows: %v", former)
	}
}

// A row of another program that holds an inbox minted for neither program
// adds nothing to the caller's programs.
func TestInboxProgramsNeedsAMintedInbox(t *testing.T) {
	release := olderChatReleases(t)[0]
	run, old, installed, chats := movedClaudeChats(t, release, "")
	store := chatStoreOf(t, run)
	got, err := store.inboxPrograms(run.ctx, run.d.owner, installed, chats.Plan)
	if err != nil || len(got) != 2 || got[0] != old || got[1] != installed {
		t.Fatalf("the carried inbox's programs: %v %v", got, err)
	}
	// Two rows of two other programs hold an inbox minted for neither.
	nobody := store.chatContextName(run.d.owner, identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "nobody.exe")), "chat-9")
	var programs []string
	for _, name := range []string{"first.exe", "second.exe"} {
		program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), name))
		programs = append(programs, program)
		row := messageChatBindingRecord{Profile: "messages-chat@1", Owner: store.ownerNonce, Context: nobody, Account: run.d.owner, Program: program, Chat: "chat-9", Title: "Other"}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.chatBindingPath(store.chatKey(run.d.owner, program, "chat-9")), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.inboxPrograms(run.ctx, run.d.owner, programs[1], nobody); err != nil || len(got) != 1 || got[0] != programs[1] {
		t.Fatalf("an inbox minted for neither program: %v %v", got, err)
	}
	if got, err := store.inboxPrograms(run.ctx, run.d.owner, programs[0], chats.Plan); err != nil || len(got) != 1 || got[0] != programs[0] {
		t.Fatalf("a program without a row at the inbox: %v %v", got, err)
	}
}

// inboxPlace is one place that decides whether a waiting record of the
// former program is the installed program's. It answers whether the record
// counts for program at the place.
type inboxPlace struct {
	name   string
	counts func(t *testing.T, e *inboxPlaceRun, program string) (bool, error)
}

// inboxPlaceRun holds 0.9.0's rows: the question 0.9.0 queued in chat-1, a
// held question and a note the former helper sent before the move.
type inboxPlaceRun struct {
	run                *unsignedRun
	store              *messageStore
	old, installed     string
	chats              olderChats
	question, held     string
	note               messageActor
	noteKey, noteIdemp string
}

func inboxPlaceRecord(t *testing.T, e *inboxPlaceRun, key string) *messageRecord {
	t.Helper()
	r, err := e.store.readRecord(e.run.ctx, key)
	if err != nil || r == nil {
		t.Fatalf("record %s: %v %v", key, r, err)
	}
	return r
}

func pointersHold(refs []messagePointer, key string) bool {
	return slices.ContainsFunc(refs, func(ref messagePointer) bool { return ref.Key == key })
}

var inboxPlaces = []inboxPlace{
	{"queue", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		refs, err := e.store.queueCandidates(e.run.ctx, e.run.d.owner, program, e.chats.Plan)
		return pointersHold(refs, e.question), err
	}},
	{"headers", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		refs, err := e.store.headerQueueCandidates(e.run.ctx, e.run.d.owner, program, e.chats.Plan)
		return pointersHold(refs, e.question), err
	}},
	{"held queue", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		refs, err := e.store.heldCandidates(e.run.ctx, e.run.d.owner, program, e.chats.Plan)
		return pointersHold(refs, e.held), err
	}},
	{"event scope", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		receiver, err := e.store.messageEventReceiverFor(e.run.ctx, inboxPlaceRecord(t, e, e.question), messageActor{Account: e.run.d.owner, Program: program, Context: e.chats.Plan})
		if err != nil && strings.Contains(err.Error(), "context mismatch") {
			return false, nil
		}
		return receiver, err
	}},
	{"sender event scope", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		receiver, err := e.store.messageEventReceiverFor(e.run.ctx, inboxPlaceRecord(t, e, e.noteKey), messageActor{Account: e.run.d.owner, Program: program, Context: e.chats.Plan})
		if err != nil && strings.Contains(err.Error(), "context mismatch") {
			return false, nil
		}
		return err == nil && !receiver, err
	}},
	{"retry", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		sender := e.note
		sender.Program = program
		key, _, r, err := e.store.sendRecord(e.run.ctx, sender, e.noteIdemp)
		return key == e.noteKey && r != nil, err
	}},
	{"record check", func(t *testing.T, e *inboxPlaceRun, program string) (bool, error) {
		return e.store.inboxProgramCounts(e.run.ctx, e.run.d.owner, program, e.chats.Plan, inboxPlaceRecord(t, e, e.question).Receiver)
	}},
}

// movedInboxPlaces runs the update from 0.9.0 with its rows, stopping the
// takeover once at stopAt when it is set.
func movedInboxPlaces(t *testing.T, stopAt string) *inboxPlaceRun {
	t.Helper()
	release := olderChatReleases(t)[0]
	e := &inboxPlaceRun{}
	run, old, installed, chats := movedClaudeChats(t, release, stopAt, func(run *unsignedRun, old string, chats olderChats) {
		store := chatStoreOf(t, run)
		refs, err := store.queueCandidates(run.ctx, run.d.owner, old, chats.Plan)
		if err != nil || len(refs) != 1 {
			t.Fatalf("0.9.0's waiting question: %v %v", refs, err)
		}
		e.question = refs[0].Key
		asker := messageActor{Account: run.d.owner, Program: movedChatsSender(t), Application: "sender", Context: "source"}
		held := msg.SendRequest{To: "app:oa-claude-integration", Context: chats.Plan, Kind: msg.KindQuestion, Subject: "held", Body: "held before the move",
			IdempotencyKey: "held", ExpiresUnixMs: time.Now().Add(movedChatsMessageLife).UnixMilli(), AnswerByUnixMs: time.Now().Add(movedChatsAnswerBy).UnixMilli()}
		if got := store.accept(run.ctx, asker, old, held, true, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
		e.held = store.key(asker, "held")
		e.note = messageActor{Account: run.d.owner, Program: old, Application: "oa-claude-integration", Context: chats.Plan}
		e.noteIdemp = "note-before-the-move"
		note := msg.SendRequest{To: "app:sender", Context: "source", Kind: msg.KindNote, Body: "note before the move",
			IdempotencyKey: e.noteIdemp, ExpiresUnixMs: time.Now().Add(movedChatsMessageLife).UnixMilli()}
		if got := store.accept(run.ctx, e.note, asker.Program, note, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
		e.noteKey = store.key(e.note, e.noteIdemp)
	})
	e.run, e.old, e.installed, e.chats = run, old, installed, chats
	e.store = chatStoreOf(t, run)
	return e
}

func (e *inboxPlaceRun) expect(t *testing.T, when string, want bool) {
	t.Helper()
	e.store = chatStoreOf(t, e.run)
	for _, place := range inboxPlaces {
		got, err := place.counts(t, e, e.installed)
		if err != nil {
			t.Fatalf("%s, %s: unavailable: %v", when, place.name, err)
		}
		if got != want {
			t.Errorf("%s, %s: the installed program gets the former program's record: %v, want %v", when, place.name, got, want)
		}
		if former, err := place.counts(t, e, e.old); err != nil || !former {
			t.Errorf("%s, %s: the former program keeps its record: %v %v", when, place.name, former, err)
		}
	}
}

// Every place that decides whether a waiting record is a chat's answers
// through the receiver programs of its inbox: after the move the installed
// program gets each record 0.9.0 left at the chat's inbox, and before the
// registry proved the move it gets none. The former program keeps them
// throughout, so 0.9.0 still reads them after going back.
func TestInboxProgramsAnswerEveryPlace(t *testing.T) {
	for _, stopAt := range []string{"", "moved", "registered", "noted", "removed"} {
		t.Run("stop="+stopAt, func(t *testing.T) {
			e := movedInboxPlaces(t, stopAt)
			_, f, ok := agentEntryAndFile(e.run, "oa-claude-integration")
			registered := ok && oasetup.SamePrograms(f.Source.Program, e.installed)
			e.expect(t, "after the stop", registered)
			if stopAt != "" {
				reopenTakeoverRun(t, e.run)
				e.run.d.discoverIntegrations(e.run.ctx)
				e.expect(t, "after the next pass", true)
			}
			// The second chat of the same app gets nothing of the first's.
			refs, err := e.store.queueCandidates(e.run.ctx, e.run.d.owner, e.installed, e.chats.Notes)
			if err != nil || pointersHold(refs, e.question) {
				t.Fatalf("chat-2 holds chat-1's question: %v %v", refs, err)
			}
		})
	}
}

// A chat file that cannot be read costs only its own chat: every place
// still answers for the moved chat. A chat folder that cannot be listed
// leaves the inbox's programs unavailable.
func TestInboxProgramsUnreadableChatFileCostsOnlyItsChat(t *testing.T) {
	e := movedInboxPlaces(t, "")
	path := e.store.chatBindingPath(e.store.chatKey(e.run.d.owner, identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "damaged.exe")), "chat-7"))
	if err := os.WriteFile(path, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.expect(t, "with an unrelated unreadable chat file", true)

	store := chatStoreOf(t, e.run)
	folder := filepath.Join(store.dir, "sequences")
	if err := os.Rename(folder, folder+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(folder, []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.inboxPrograms(e.run.ctx, e.run.d.owner, e.installed, e.chats.Plan); err == nil {
		t.Fatalf("a chat folder that cannot be listed: %v, want unavailable", got)
	}
}

// Retiring the moved chat's inbox ends the message 0.9.0 left waiting in the
// former program's queue, once, as for a message in the chat's own queue.
func TestRetiredMovedChatEndsItsWaitingMessages(t *testing.T) {
	e := movedInboxPlaces(t, "")
	if err := e.store.retireChatQueue(e.run.ctx, e.run.d.owner, e.installed, e.chats.Plan, msg.UndeliveredReasonContextClosed, e.store.messageCanonicalChatRequest(e.run.ctx)); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{e.installed, e.old} {
		if refs, err := e.store.queueCandidates(e.run.ctx, e.run.d.owner, program, e.chats.Plan); err != nil || pointersHold(refs, e.question) {
			t.Fatalf("the retired inbox still holds 0.9.0's question for %s: %v %v", program, refs, err)
		}
	}
	if r := inboxPlaceRecord(t, e, e.question); r.Delivery == nil || r.Delivery.State != msg.DeliveryUndelivered {
		t.Fatalf("0.9.0's question after the retirement: %+v", r.Delivery)
	}
}

// A name that moved without its chats, as preview .4 moved names, gets them
// at the app's first chat read: every row whose receipt names the app's Keep
// identity carries. A row with another Keep identity, a row without a
// receipt and a row of another account stay where they are.
func TestChatCarriesByKeepAfterAnEarlierMove(t *testing.T) {
	release := olderChatReleases(t)[0]
	var keepCarry func(context.Context, string, string, string, func(string) bool) ([]string, error)
	var otherProgram string
	run, old, installed, chats := movedClaudeChats(t, release, "", func(run *unsignedRun, old string, chats olderChats) {
		keepCarry = run.d.chatKeepCarry
		if keepCarry == nil {
			t.Fatal("the fixture links no kept-chats carry")
		}
		run.d.chatKeepCarry = nil
		run.d.chatCarry = func(context.Context, string, string, string) error { return nil }
		otherProgram = identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "other.exe"))
		release.write(t, run.state, run.d.owner, otherProgram, strings.Repeat("ab", 24), "")
		release.write(t, run.state, "other-account", old, movedChatsKeep, "")
	})
	if got := chatRowsUnder(t, run, installed); len(got) != 0 {
		t.Fatalf("the move carried chats: %v", got)
	}
	run.d.chatKeepCarry = keepCarry
	var image applicationAgentImage
	if view := run.d.currentAgentEnrollmentImage(run.ctx, "oa-claude-integration", &image); view.Enrollment == nil || !oasetup.SamePrograms(image.Program, installed) {
		t.Fatalf("the app's chat read: %+v %+v", view, image)
	}
	got := chatRowsUnder(t, run, installed)
	if len(got) != 1 || got[chats.Plan] != "Plan" {
		t.Fatalf("the installed program's chats after its first read: %v, want only chat-1 %s", got, chats.Plan)
	}
	if rows := chatRowsUnder(t, run, old); len(rows) != 2 {
		t.Fatalf("the former program's rows changed: %v", rows)
	}
	others, err := chatStoreOf(t, run).retainedChats(run.ctx, "other-account", installed)
	if err != nil || len(others) != 0 {
		t.Fatalf("another account's rows carried: %v %v", others, err)
	}
}

// A launcher whose app's name moved keeps the roster 0.9.0 wrote under its
// former program: after the runtime starts again, the app's enrollment read
// finds that roster by the person's Keep. The launcher lists its boxed chat's
// title, routes to it, reads the question waiting in it, and adds a new boxed
// chat to the same roster, which 0.9.0's own reader then opens. Once the
// app's enrollment names another Keep, the launcher keeps its own roster.
func TestMovedBoxedChatKeepsItsRoster(t *testing.T) {
	for _, release := range olderChatReleases(t) {
		t.Run(release.name, func(t *testing.T) {
			f := messagesObserveFixture(t)
			keep := nativeAgentKeep(t, f)
			account, dir, box := f.run.d.owner, f.run.state, launcherTestBox
			old := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "per-account", "launcher.exe"))
			installed := f.selfProgram
			raw := release.run(t, "TestOlderChatStoreRoster", "OA_OC_MODE=roster", "OA_OC_DIR="+dir, "OA_OC_ACCOUNT="+account, "OA_OC_PROGRAM="+old,
				"OA_OC_IDENTITY="+keep, "OA_OC_BOX="+box, "OA_OC_SENDER="+movedChatsSender(t))
			var chats olderChats
			if err := json.Unmarshal(raw, &chats); err != nil {
				t.Fatal(err)
			}
			restartNativeAgent(t, f)
			ctx, store := f.run.ctx, f.store
			if view := f.run.d.currentAgentEnrollment(ctx, "native-agent"); view.Enrollment == nil {
				t.Fatalf("the app's enrollment: %+v", view)
			}
			listed := func() map[string]string {
				rows, err := store.retainedChats(ctx, account, installed)
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				for _, row := range rows {
					out[row.Context] = row.Title
				}
				return out
			}
			if got := listed(); got[chats.Plan] != "Boxed plan" {
				t.Fatalf("the installed launcher's chats: %v, want %s \"Boxed plan\"", got, chats.Plan)
			}
			if target, err := store.launcherDeliveryTarget(ctx, account, installed, chats.Plan); err != nil || target.VendorChat != "oc-1" {
				t.Fatalf("the boxed chat's route: %+v %v", target, err)
			}
			refs, err := store.queueCandidates(ctx, account, installed, chats.Plan)
			if err != nil || len(refs) != 1 {
				t.Fatalf("the question waiting in the boxed chat: %v %v", refs, err)
			}
			if refs, err := store.queueCandidates(ctx, account, old, chats.Plan); err != nil || len(refs) != 1 {
				t.Fatalf("the former program's own queue: %v %v", refs, err)
			}
			if _, _, err := store.reconcileAdmittedLauncherRoster(ctx, account, installed, box, keep,
				[]messageRetainedChat{{VendorChat: "oc-1", Title: "Boxed plan"}, {VendorChat: "oc-2", Title: "New boxed chat"}}, true); err != nil {
				t.Fatal(err)
			}
			var titles map[string]string
			if err := json.Unmarshal(release.run(t, "TestOlderChatStoreRosterRead", "OA_OC_MODE=rosterread", "OA_OC_DIR="+dir, "OA_OC_ACCOUNT="+account, "OA_OC_PROGRAM="+old), &titles); err != nil {
				t.Fatal(err)
			}
			if titles[chats.Plan] != "Boxed plan" || titles[store.chatContextName(account, old, "oc-2")] != "New boxed chat" {
				t.Fatalf("%s's reader of the roster: %v", release.name, titles)
			}
			// The Keep identity stays with the app's place; an enrollment read
			// that finds another one tells the store through the runtime's link.
			f.run.d.chatKeepNote(account, installed, strings.Repeat("7c", 24))
			if got := listed(); got[chats.Plan] != "" {
				t.Fatalf("the launcher keeps the former roster under a new Keep: %v", got)
			}
		})
	}
}

// A test message's lifetime and answer-by time are record fields, not
// waits: they only need to outlast the test.
const (
	movedChatsMessageLife = time.Hour
	movedChatsAnswerBy    = movedChatsMessageLife / 2
)

// A helper whose app's name moved, and whose first act in a runtime's life
// is to reopen a kept chat, binds that chat's own inbox and reads the
// question waiting in it.
func TestReopenedChatKeepsItsInboxBeforeAnyChatRead(t *testing.T) {
	release := olderChatReleases(t)[0]
	f := messagesObserveFixture(t)
	former := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "per-account", "native-agent.exe"))
	chats := release.write(t, f.run.state, f.run.d.owner, former, nativeAgentKeep(t, f), movedChatsSender(t))
	// The runtime starts again after the update, and the helper reconnects.
	restartNativeAgent(t, f)
	_, canonical := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-1", "Plan", "reopened-source")
	if canonical != chats.Plan {
		t.Fatalf("the reopened chat's inbox: %s, want its kept inbox %s", canonical, chats.Plan)
	}
	refs, err := f.store.queueCandidates(f.run.ctx, f.run.d.owner, f.selfProgram, canonical)
	if err != nil || len(refs) != 1 {
		t.Fatalf("the question waiting in the reopened chat: %v %v", refs, err)
	}
}

// nativeAgentKeep is the Keep identity the person gave the fixture's helper.
func nativeAgentKeep(t *testing.T, f *messagesObserveRun) string {
	t.Helper()
	var image applicationAgentImage
	if view := f.run.d.currentAgentEnrollmentImage(f.run.ctx, "native-agent", &image); view.Enrollment == nil || image.enrollmentIdentity == "" {
		t.Fatalf("the helper's Keep: %+v", view)
	}
	return image.enrollmentIdentity
}

// restartNativeAgent starts the fixture's runtime again from its state
// folder, as after an update, and connects its helper's receiver to it.
func restartNativeAgent(t *testing.T, f *messagesObserveRun) {
	t.Helper()
	run := f.run
	run.restart(t)
	run.d.operator = run.f.a.rights.isOperator
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	run.f.a.rights.applications = run.d
	run.d.decide = func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationAnnounce {
			return true, nil
		}
		return run.f.a.rights.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
	}
	store, err := openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	run.d.chatCarry = store.carryChats
	run.d.chatKeepCarry = store.carryChatsByKeep
	run.d.chatKeepNote = store.noteLauncherKeep
	call, _ := messages1608Call(t)
	f.reader = &messagesReceiver{host: &applicationsHost{directory: run.d, messages: store, messageRights: run.f.a.rights}, call: call, ctx: run.ctx}
}

// carryLog collects the log lines written while a test runs.
type carryLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *carryLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *carryLog) count(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), text)
}

// Files the carry cannot read leave the app usable: another account's
// damaged row, a damaged launcher roster and another program's unproven
// receipt are each logged once. A kept chat whose own receipt cannot be
// read stays where it is and carries once the receipt can be read again.
func TestUnreadableFilesLeaveTheCarryUsable(t *testing.T) {
	release := olderChatReleases(t)[0]
	f := messagesObserveFixture(t)
	keep := nativeAgentKeep(t, f)
	owner, state := f.run.d.owner, f.run.state
	former := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "per-account", "native-agent.exe"))
	unrelated := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "unrelated.exe"))
	chats := release.write(t, state, owner, former, keep, "")
	unrelatedChats := release.write(t, state, owner, unrelated, strings.Repeat("cd", 24), "")
	paths := chatStoreOf(t, &unsignedRun{selfRegisteredRun: f.run})
	sequences := filepath.Dir(paths.chatBindingPath("x"))
	receipt := paths.chatEnrollmentPath(paths.chatOccurrenceKey(owner, former, "chat-1", chats.Plan))
	kept, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	damaged := map[string][]byte{
		filepath.Join(sequences, "chat-"+strings.Repeat("0", 64)+".json"):                                  []byte("{"),
		filepath.Join(sequences, "launcher-"+strings.Repeat("1", 64)+".json"):                              []byte("{"),
		paths.chatEnrollmentPath(paths.chatOccurrenceKey(owner, unrelated, "chat-1", unrelatedChats.Plan)): []byte("{}"),
		receipt: []byte("{"),
	}
	for path, raw := range damaged {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logs := &carryLog{}
	log.SetOutput(io.MultiWriter(os.Stderr, logs))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	restartNativeAgent(t, f)
	carried := paths.chatBindingPath(paths.chatKey(owner, f.selfProgram, "chat-1"))
	for range 2 {
		if view := f.run.d.currentAgentEnrollment(f.run.ctx, "native-agent"); view.Outcome != applications.OutcomePage || view.Enrollment == nil {
			t.Fatalf("the app's enrollment with files it cannot read: %+v", view)
		}
	}
	for path := range damaged {
		if n := logs.count(filepath.Base(path)); n != 1 {
			t.Fatalf("%s logged %d times, want once", filepath.Base(path), n)
		}
	}
	if _, err := os.Stat(carried); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a chat whose receipt cannot be read carried: %v", err)
	}
	if err := os.WriteFile(receipt, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if view := f.run.d.currentAgentEnrollment(f.run.ctx, "native-agent"); view.Enrollment == nil {
		t.Fatalf("the app's enrollment: %+v", view)
	}
	raw, err := os.ReadFile(carried)
	if err != nil {
		t.Fatalf("the chat did not carry once its receipt could be read: %v", err)
	}
	var row messageChatBindingRecord
	if err := json.Unmarshal(raw, &row); err != nil || row.Context != chats.Plan {
		t.Fatalf("the carried chat: %+v %v, want inbox %s", row, err, chats.Plan)
	}
}

// After the move, the program a chat's inbox was minted for reads its own
// queue alone, and the program the chat moved to reads both.
func TestFormerProgramReadsOnlyItsOwnQueue(t *testing.T) {
	release := olderChatReleases(t)[0]
	run, old, installed, chats := movedClaudeChats(t, release, "")
	store := chatStoreOf(t, run)
	if got, err := store.inboxPrograms(run.ctx, run.d.owner, old, chats.Plan); err != nil || !slices.Equal(got, []string{old}) {
		t.Fatalf("the former program's receivers: %v %v, want only itself", got, err)
	}
	if got, err := store.inboxPrograms(run.ctx, run.d.owner, installed, chats.Plan); err != nil || !slices.Equal(got, []string{old, installed}) {
		t.Fatalf("the installed program's receivers: %v %v", got, err)
	}
	actor := messageActor{Account: run.d.owner, Program: movedChatsSender(t), Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:oa-claude-integration", Context: chats.Plan, Kind: msg.KindNote, Body: "sent after the move",
		IdempotencyKey: "after-move", ExpiresUnixMs: time.Now().Add(movedChatsMessageLife).UnixMilli()}
	if got := store.accept(run.ctx, actor, installed, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	if refs, err := store.queueCandidates(run.ctx, run.d.owner, old, chats.Plan); err != nil || len(refs) != 0 {
		t.Fatalf("the former program reads the installed program's queue: %v %v", refs, err)
	}
}

// When the app's new program already binds a chat under another inbox, the
// messages still waiting in the former inbox end as context closed and their
// senders are told; a message the former helper was already shown keeps its
// state, and a second carry ends nothing more.
func TestFormerInboxOfARebuiltChatEndsItsWaitingMessages(t *testing.T) {
	release := olderChatReleases(t)[0]
	formerOwner := messageDeliveryOwner("windows:1", "former", identity.Process{})
	var keepCarry func(context.Context, string, string, string, func(string) bool) ([]string, error)
	var shownKey string
	run, old, installed, chats := movedClaudeChats(t, release, "", func(run *unsignedRun, old string, chats olderChats) {
		store := chatStoreOf(t, run)
		page := pageFor(t, run, store, old, chats.Plan, formerOwner, "")
		if len(page.Messages) != 1 {
			t.Fatalf("the former helper's page: %v", pageBodies(page))
		}
		refs, err := store.queueCandidates(run.ctx, run.d.owner, old, chats.Plan)
		if err != nil || len(refs) != 1 {
			t.Fatal(refs, err)
		}
		shownKey = refs[0].Key
		keepCarry = run.d.chatKeepCarry
		run.d.chatKeepCarry = nil
		run.d.chatCarry = func(context.Context, string, string, string) error { return nil }
	})
	store := chatStoreOf(t, run)
	actor := messageActor{Account: run.d.owner, Program: movedChatsSender(t), Application: "sender", Context: "source"}
	request := msg.SendRequest{To: "app:oa-claude-integration", Context: chats.Plan, Kind: msg.KindNote, Body: "still waiting",
		IdempotencyKey: "still-waiting", ExpiresUnixMs: time.Now().Add(movedChatsMessageLife).UnixMilli()}
	if got := store.accept(run.ctx, actor, old, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	refs, err := store.queueCandidates(run.ctx, run.d.owner, old, chats.Plan)
	if err != nil || len(refs) != 2 {
		t.Fatal(refs, err)
	}
	waitingKey := refs[0].Key
	if waitingKey == shownKey {
		waitingKey = refs[1].Key
	}
	// The new program bound the same chat under its own inbox before any carry.
	rebuilt := release.write(t, run.state, run.d.owner, installed, movedChatsKeep, "")
	if rebuilt.Plan == chats.Plan {
		t.Fatal("the rebuilt chat shares the former inbox")
	}
	run.d.chatKeepCarry = keepCarry
	for range 2 {
		run.d.chatKeepCarried.Clear()
		if view := run.d.currentAgentEnrollment(run.ctx, "oa-claude-integration"); view.Enrollment == nil {
			t.Fatalf("the app's enrollment: %+v", view)
		}
	}
	delivery := func(key string) *messageDeliveryState {
		r, err := store.readRecord(run.ctx, key)
		if err != nil || r == nil {
			t.Fatalf("record %s: %v %v", key, r, err)
		}
		state, err := store.currentState(run.ctx, key, r)
		if err != nil {
			t.Fatal(err)
		}
		return state.Delivery
	}
	if d := delivery(waitingKey); d == nil || d.State != msg.DeliveryUndelivered || d.Reason != msg.UndeliveredReasonContextClosed {
		t.Fatalf("the waiting message: %+v, want undelivered, context closed", d)
	}
	if d := delivery(shownKey); d != nil {
		t.Fatalf("the shown message changed: %+v", d)
	}
	if refs, err := store.queueCandidates(run.ctx, run.d.owner, old, chats.Plan); err != nil || len(refs) != 1 || refs[0].Key != shownKey {
		t.Fatalf("the former inbox after the carry: %v %v", refs, err)
	}
	if rows := chatRowsUnder(t, run, installed); rows[rebuilt.Plan] == "" {
		t.Fatalf("the new program's chat: %v", rows)
	}
}
