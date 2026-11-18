package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// Where starts are limited to existing chats, a question to any other
// context, the recipe's own included, starts nothing and asks nothing.
func TestMessagesChatsOnlyNeverStartsANewSession(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	h.directory.messageStartChatsOnly = true
	asked := 0
	h.messageRights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	if err := h.progressMessageStartSettled(t.Context(), key, r); err != nil {
		t.Fatal(err)
	}
	if stored, err := h.messages.readRecord(t.Context(), key); err != nil || stored.Start != nil || asked != 0 || calls.Load() != 0 {
		t.Fatal("chats-only start ran for the recipe's own context", stored, asked, calls.Load(), err)
	}
}

// A retained chat is listed as starting on a question only when its
// receiver's recipe can wake it now; otherwise the message waits there.
func TestRetainedChatInboxReach(t *testing.T) {
	folder := t.TempDir()
	recipe := func(name string) applicationMessageStartRequest {
		p := startprofile.Profile{Name: name, Context: "ctx", Folder: folder, StateDir: folder, CLIFileID: "inert", Model: "inert", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 1}
		return applicationMessageStartRequest{Descriptor: wire.ApplicationDescriptor{Activation: &wire.ApplicationActivationRecipe{Arguments: p.Arguments()}}}
	}
	launch := &msg.ChatLaunch{Session: retainedChatSession, Cwd: folder, Origin: msg.ChatOriginDesktop, Mode: msg.ChatModePlan}
	key, err := messageChatLaunchKey(launch.Session, launch)
	if err != nil {
		t.Fatal(err)
	}
	claude := messageChatBindingRecord{Context: "chat-claude", Chat: launch.Session, Launch: launch, CwdKey: key}
	// A chat that records no launch, as a woken integration's chat.
	unlaunched := messageChatBindingRecord{Context: "chat-other", Chat: "019a6c1e-2b3d-7e4f-8a5b-6c7d8e9f0a1b", Title: "Other chat"}
	reach := func(inbox msg.Inbox) msg.InboxReach { return *inbox.Reach }
	for _, c := range []struct {
		name    string
		chat    messageChatBindingRecord
		profile applicationMessageStartRequest
		err     error
		want    msg.InboxReach
	}{
		{"no-recipe", unlaunched, applicationMessageStartRequest{}, errors.New("unregistered"), msg.InboxReachQueued},
		{"claude-recipe-unlaunched-chat", unlaunched, recipe("claude-v1"), nil, msg.InboxReachQueued},
		{"claude-launch", claude, recipe("claude-v1"), nil, msg.InboxReachStartsOnQuestion},
		{"former-codex-recipe", claude, recipe("codex-v1"), nil, msg.InboxReachQueued},
		{"former-codex-recipe-unlaunched-chat", unlaunched, recipe("codex-v1"), nil, msg.InboxReachQueued},
	} {
		inbox := retainedChatInbox("receiver", c.chat, c.profile, c.err)
		if reach(inbox) != c.want || inbox.Context != c.chat.Context || inbox.ChatTitle != c.chat.Title {
			t.Fatal(c.name, inbox)
		}
	}
}

// A chats-only start of a retained chat writes its Activity
// row with the delivery the launcher reported and the exact start permit.
// Revoking the direction from that row refuses the next start: nothing is
// claimed and nobody is asked again.
func TestMessagesChatStartActivityRowAndRevocation(t *testing.T) {
	for _, c := range []struct {
		recipe, delivery string
		chat             func(t *testing.T) *msg.ChatBinding
	}{
		{"claude-v1", messageStartResumed, func(t *testing.T) *msg.ChatBinding {
			launch := &msg.ChatLaunch{Session: "11111111-1111-4111-8111-111111111111", Cwd: t.TempDir(), Origin: msg.ChatOriginDesktop, Mode: msg.ChatModePlan}
			return &msg.ChatBinding{ChatID: launch.Session, Launch: launch}
		}},
	} {
		t.Run(c.recipe, func(t *testing.T) {
			h, key, r, calls, _ := messagesStartProgressFixtureWith(t, "", c.recipe, c.chat(t))
			h.directory.messageStartChatsOnly = true
			sink := &messageAuditSink{}
			if err := h.configureMessageAudit(sink); err != nil {
				t.Fatal(err)
			}
			defer h.messageAudit.close()
			audited := func(key string, r *messageRecord) *messageRecord {
				t.Helper()
				if err := h.messages.updateMessageNotice(t.Context(), key, r.Token, func(current *messageRecord) {
					entry, err := h.messageAudit.prepare(current)
					if err != nil {
						t.Fatal(err)
					}
					current.Audit = entry
				}); err != nil {
					t.Fatal(err)
				}
				current, err := h.messages.readRecord(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				return current
			}
			current := audited(key, r)
			h.directory.launchMessageStart = func(_ context.Context, request applicationMessageStartRequest, _ func(context.Context) error) error {
				calls.Add(1)
				request.Delivered(c.delivery)
				return nil
			}
			allowMessageStartFixture(t, h, key, current)
			if err := h.progressMessageStartSettled(t.Context(), key, current); err != nil || calls.Load() != 1 {
				t.Fatal("chat start", err, calls.Load())
			}
			row := map[string]string{}
			for _, record := range sink.records {
				if record.Attrs["message_id"] == r.ID+":start" && record.Attrs["delivery"] != "" {
					row = record.Attrs
				}
			}
			if row["delivery"] != c.delivery || row["permit_resource"] == "" || row["permit_action"] == "" || row["permit_program"] == "" {
				t.Fatal("Activity row without delivery or permit", row)
			}
			// The person revokes the direction from the row.
			if err := h.messageRights.policy.Set(rights.Subject{Account: r.Actor.Account, Program: row["permit_program"]}, row["permit_action"], row["permit_resource"], false); err != nil {
				t.Fatal(err)
			}
			request, err := decodeRetainedMessageRequest(r.Spec)
			if err != nil {
				t.Fatal(err)
			}
			request.IdempotencyKey, request.Subject, request.Body = "second-question", "second", "second private body"
			if got := h.messages.accept(t.Context(), r.Actor, r.Receiver, *request, false, ""); got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			nextKey := h.messages.key(r.Actor, request.IdempotencyKey)
			next, err := h.messages.readRecord(t.Context(), nextKey)
			if err != nil {
				t.Fatal(err)
			}
			asked := 0
			h.messageRights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
				asked++
				return "pending"
			}
			if err := h.progressMessageStartSettled(t.Context(), nextKey, audited(nextKey, next)); err != nil {
				t.Fatal(err)
			}
			stored, err := h.messages.readRecord(t.Context(), nextKey)
			if err != nil || stored.Start != nil || asked != 0 || calls.Load() != 1 {
				t.Fatal("a revoked direction started or asked again", stored, asked, calls.Load(), err)
			}
		})
	}
}

// T8: a discovered Claude session whose records state no origin lists queued
// and never starts; with its origin stated it starts on a question.
func TestDiscoveredClaudeWithoutOriginQueues(t *testing.T) {
	folder := t.TempDir()
	p := startprofile.Profile{Name: "claude-v1", Context: "ctx", Folder: folder, StateDir: folder, CLIFileID: "inert", Model: "inert", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 1}
	profile := applicationMessageStartRequest{Descriptor: wire.ApplicationDescriptor{Activation: &wire.ApplicationActivationRecipe{Arguments: p.Arguments()}}}
	work := filepath.Join(folder, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	s := discoveredSessionFixture(t, applicationAttachSession{Context: "chat-discovered", Chat: "11111111-1111-4111-8111-111111111111", Cwd: work, Updated: 120000, Mode: "default"})
	if inbox := discoveredChatInbox("receiver", s, profile, nil); *inbox.Reach != msg.InboxReachQueued || inbox.Status != "Not open in work" || inbox.ChatTitle != "work" {
		t.Fatal("no origin", inbox)
	}
	s.Origin = "cli"
	if inbox := discoveredChatInbox("receiver", s, profile, nil); *inbox.Reach != msg.InboxReachStartsOnQuestion {
		t.Fatal("stated origin", inbox)
	}
}
