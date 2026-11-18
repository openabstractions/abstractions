package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The installed agent helpers post waiting notices in their own name; the
// account's notify default permits them after install and after an update
// that keeps the rights store.
func TestInstalledHelpersHoldTheNotifyDefault(t *testing.T) {
	options, _ := isolatedRuntime(t)
	folder := t.TempDir()
	var helpers []string
	for _, name := range []string{"oa-claude-integration.exe", "oa-codex-integration.exe", "oa-opencode-integration.exe"} {
		program := filepath.Join(folder, name)
		if err := os.WriteFile(program, []byte("inert helper fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		helpers = append(helpers, program)
	}
	for _, start := range []string{"fresh install", "after an update"} {
		policy, err := composeRights(options)
		closeRightsAtCleanup(t, policy)
		if err != nil {
			t.Fatal(err)
		}
		if err := policy.install([]string{notificationPostAction}, nil); err != nil {
			t.Fatal(err)
		}
		for _, program := range helpers {
			subject := rights.Subject{Account: policy.owner, Program: program}
			if got := policy.decide(t.Context(), subject, notificationPostAction, notificationPostResource).Outcome; got != rights.DecisionOutcomePermitted {
				t.Errorf("%s: %s reads %v for notifications, want permitted", start, filepath.Base(program), got)
			}
		}
		policy.close()
	}
}

func TestPairedSenderLabelCannotRewriteTheSentence(t *testing.T) {
	h, _, _, _ := messagesNoticeFixture(t)
	for _, c := range []struct{ app, peer, want string }{
		{"opencode", "Studio PC", "opencode on Studio PC"},
		{"", "", "An app on a paired PC"},
		{"x” is done. “y", "pc‮​\"z", "x is done. y on pc z"},
		{strings.Repeat("a", 60), "pc", strings.Repeat("a", 39) + "… on pc"},
	} {
		got := h.messageNoticeSender(t.Context(), messageActor{Application: c.app, Remote: &messageRemoteActor{PeerLabel: c.peer, ProgramLabel: "forged”"}})
		if got != c.want {
			t.Errorf("paired sender reads %q, want %q", got, c.want)
		}
	}
}

// pairedQuestions sends n questions from a paired PC and runs each
// one's notice; it returns the live notices.
func pairedQuestions(t *testing.T, h *applicationsHost, actor messageActor, request msg.SendRequest, n int) {
	t.Helper()
	ctx := t.Context()
	for i := range n {
		q := request
		q.IdempotencyKey, q.Body = fmt.Sprint("paired-", i), fmt.Sprint("paired-", i)
		a := actor
		a.Context = fmt.Sprint("chat-", i)
		if result := h.messages.accept(ctx, a, "native-target", q, false, ""); result.Outcome != msg.OutcomeSent {
			t.Fatal(result)
		}
		key := h.messages.key(a, q.IdempotencyKey)
		r, err := h.messages.readRecord(ctx, key)
		if err != nil || r == nil {
			t.Fatalf("the paired question was not stored: %v", err)
		}
		if err := h.progressMessageNotifications(ctx, key, r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPairedSenderCannotSilenceThePairingWarning(t *testing.T) {
	h, _, actor, request := messagesNoticeFixture(t)
	peer, local, namespace := strings.Repeat("c", 64), strings.Repeat("e", 64), strings.Repeat("d", 64)
	actor.Program = "remote:" + peer
	actor.Remote = &messageRemoteActor{PeerKey: peer, LocalKey: local, Generation: strings.Repeat("f", 64), Namespace: namespace, ReceiverKey: "receiver", ProgramLabel: "OpenCode", PeerLabel: "Studio PC"}
	request.PeerKey, request.PairingEpoch = local, strings.Repeat("f", 64)
	request.Origin = &msg.OriginClaim{Namespace: namespace, Application: actor.Application, ProgramLabel: "OpenCode"}
	pairedQuestions(t, h, actor, request, 21)
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil || len(rows) != 1 || rows[0].Program != h.messageNotices.rights.self().Program {
		t.Fatalf("21 paired questions to one app posted %+v (%v), want one notice in the runtime's name", rows, err)
	}
	p := &runtimePairing{ctx: t.Context(), asks: h.messageNotices, rights: h.messageNotices.rights, epoch: "test"}
	if err := p.postStateWarning(); err != nil {
		t.Fatalf("paired messages silenced the pairing warning: %v", err)
	}
}

// Waiting notices replace only each other: the runtime's own warning stays
// up however many questions wait.
func TestWaitingNoticesLeaveTheRuntimeWarningsUp(t *testing.T) {
	h, _, actor, request := messagesNoticeFixture(t)
	p := &runtimePairing{ctx: t.Context(), asks: h.messageNotices, rights: h.messageNotices.rights, epoch: "test"}
	if err := p.postStateWarning(); err != nil {
		t.Fatal(err)
	}
	pairedQuestions(t, h, actor, request, MaxLiveWaitingProbe)
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Request.Title == pairingStateWarningTitle && row.State != awire.NotificationStatePosted {
			t.Fatalf("waiting notices pushed out the pairing warning: %v", row.State)
		}
	}
}

// MaxLiveWaitingProbe is more waiting questions than Asks keeps live in one
// scope.
const MaxLiveWaitingProbe = asks.MaxLiveNotifications + 2
