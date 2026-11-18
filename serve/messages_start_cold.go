package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

func messageCanonicalChatContext(value string) bool { return strings.HasPrefix(value, "chat-") }
func validMessageStartSelectedTarget(r applicationMessageStartRequest) bool {
	if r.Cold == nil {
		return false
	}
	return startprofile.Valid(r.Cold) == nil && r.Target == r.Cold.Context && messageCanonicalChatContext(r.Target)
}

func messageColdRevision(row messageChatBindingRecord) string {
	// Presence renewal and display labels do not change the selected launch.
	row.LastSeenUnixMs, row.Title = 0, ""
	raw, _ := json.Marshal(row)
	return messageDigest(string(raw))
}

// messageChatSelection selects a retained chat's own conversation: a Claude
// chat by its recorded launch facts, a Codex chat, which records none, by its
// thread ID alone. The registered recipe decides which form it accepts.
func messageChatSelection(row messageChatBindingRecord) (*startprofile.Resume, error) {
	// A boxed chat opens only inside its box, through its own launcher.
	if row.Archived || row.LauncherBox != "" {
		return nil, errMessageStartIneligible
	}
	if row.Launch == nil && row.CwdKey == "" {
		c := &startprofile.Resume{Context: row.Context, Binding: string(msg.EncodeChatBinding(&msg.ChatBinding{ChatID: row.Chat})), Revision: messageColdRevision(row)}
		if _, err := startprofile.Thread(c); err != nil {
			return nil, err
		}
		return c, nil
	}
	launch, err := row.currentLaunch()
	if err != nil {
		return nil, err
	}
	c := &startprofile.Resume{Context: row.Context, Binding: string(msg.EncodeChatBinding(&msg.ChatBinding{ChatID: row.Chat, Launch: launch})), Host: row.CwdKey, Revision: messageColdRevision(row)}
	if _, err := startprofile.Launch(c); err != nil {
		return nil, err
	}
	return c, nil
}

func (s *messageStore) coldResumeForChat(ctx context.Context, account, program, canonical string) (*startprofile.Resume, error) {
	rows, err := s.retainedChats(ctx, account, program)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Context == canonical {
			cold, err := messageChatSelection(row)
			if err != nil {
				return nil, errMessageStartIneligible
			}
			return cold, nil
		}
	}
	return nil, errMessageStartIneligible
}

func (s *messageStore) checkColdResume(ctx context.Context, account, program string, expected *startprofile.Resume) error {
	if expected == nil {
		return errMessageStartIneligible
	}
	current, err := s.coldResumeForChat(ctx, account, program, expected.Context)
	if err != nil {
		return err
	}
	if *current != *expected {
		return errMessageStartIneligible
	}
	return nil
}

// messageChatStart reports whether a registered recipe of this kind can wake
// the selected retained chat now, and the chat's folder label for Activity.
// Claude answers from the chat's recorded launch facts: its launcher
// resumes the original in place while no Claude process runs and answers in a
// copy otherwise. Codex queues the turn into the chat's thread through the
// running Codex app only.
func messageChatStart(profile string, cold *startprofile.Resume, running messageAppsRunning) (string, bool) {
	switch profile {
	case "claude-v1":
		launch, err := startprofile.Launch(cold)
		if err != nil {
			return "", false
		}
		return filepath.Base(launch.Cwd), true
	case "codex-v1":
		if _, err := startprofile.Thread(cold); err != nil {
			return "", false
		}
		return "", running.codex()
	}
	return "", false
}

// messageAppsRunning answers, once per pass, whether each agent app runs.
type messageAppsRunning struct{ codex func() bool }

func (d *applicationDirectory) appsRunning(ctx context.Context) messageAppsRunning {
	return messageAppsRunning{codex: sync.OnceValue(func() bool { return d.codexRunning(ctx) })}
}

func (d *applicationDirectory) codexRunning(ctx context.Context) bool {
	if d.messageCodexRunning == nil {
		return false
	}
	running, err := d.messageCodexRunning(ctx)
	return err == nil && running
}

// retainedChatInbox lists a retained chat. A question starts it when the
// receiver's registered recipe can wake it now; otherwise the chat is closed
// and a message waits there until the person opens it.
func retainedChatInbox(application string, chat messageChatBindingRecord, profile applicationMessageStartRequest, profileErr error, running messageAppsRunning) msg.Inbox {
	inbox := msg.Inbox{Program: "app:" + application, Context: chat.Context, ChatTitle: chat.Title, Status: "Retained conversation", LastSeenUnixMs: chat.LastSeenUnixMs, Revision: messageDigest(chat.Context + "\x00" + chat.Title), Watching: true, Reach: new(msg.InboxReachQueued)}
	if chat.Archived {
		inbox.Status = "Archived conversation"
		inbox.Watching = false
		inbox.Reach = nil
		inbox.Revision = messageDigest(chat.Context + "\x00" + chat.Title + "\x00archived")
		return inbox
	}
	if profileErr != nil || profile.Descriptor.Activation == nil {
		return inbox
	}
	p, err := startprofile.Parse(profile.Descriptor.Activation.Arguments)
	if err != nil {
		return inbox
	}
	cold, err := messageChatSelection(chat)
	if err != nil {
		return inbox
	}
	if _, startable := messageChatStart(p.Name, cold, running); startable {
		inbox.Reach = new(msg.InboxReachStartsOnQuestion)
	}
	return inbox
}

// wakeChat is the chat behind canonical as this store keeps it, for an
// integration's wake: its ID and title, and its launch while the chat's
// folder still has the file identity recorded with it.
func (s *messageStore) wakeChat(ctx context.Context, account, program, canonical string) (*msg.ChatBinding, error) {
	rows, err := s.retainedChats(ctx, account, program)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Context != canonical || row.Archived || row.LauncherBox != "" || row.Chat == "" {
			continue
		}
		chat := &msg.ChatBinding{ChatID: row.Chat, ChatTitle: row.Title}
		if launch, err := row.currentLaunch(); err == nil {
			chat.Launch = launch
		}
		return chat, nil
	}
	return nil, errMessageStartIneligible
}
