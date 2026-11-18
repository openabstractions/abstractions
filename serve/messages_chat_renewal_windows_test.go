//go:build windows

package main

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A chat renewal with an unchanged binding writes nothing durable: the chat
// binding record and the store owner record keep their file, while the
// retained chat's last-seen time follows the renewals from memory. A changed
// title, and a last-seen copy older than the checkpoint interval, each write
// the record once.
func TestMessagesChatRenewalWritesNothingDurable(t *testing.T) {
	f := messagesObserveFixture(t)
	source := "source-renewal"
	instance, canonical := messagesTypedChatAt(t, f, f.reader, "native-agent", "renewed-chat", "Renewed chat", source)
	claim := msg.ChatBinding{ChatID: "renewed-chat", ChatTitle: "Renewed chat", SourceInstance: instance}
	records, err := filepath.Glob(filepath.Join(f.store.dir, "sequences", "chat-*.json"))
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	files := []string{records[0], f.store.ownerPath()}
	stat := func() []os.FileInfo {
		t.Helper()
		var infos []os.FileInfo
		for _, path := range files {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			infos = append(infos, info)
		}
		return infos
	}
	unchanged := func(before []os.FileInfo) bool {
		for i, info := range stat() {
			if !os.SameFile(before[i], info) || !before[i].ModTime().Equal(info.ModTime()) {
				return false
			}
		}
		return true
	}
	renew := func(c msg.ChatBinding) {
		t.Helper()
		if out, err := f.reader.InboxOpenChat(instance, source, "", c); err != nil || out.Outcome != msg.OutcomeOpened || out.Context != canonical {
			t.Fatal(out, err)
		}
	}
	before := stat()
	start := *f.now
	for i := 1; i <= 50; i++ {
		*f.now = start.Add(time.Duration(i) * time.Second)
		renew(claim)
	}
	if !unchanged(before) {
		t.Fatal("an unchanged chat renewal wrote a durable record")
	}
	rows, err := f.store.retainedChats(f.run.ctx, f.self.Account, f.selfProgram)
	if err != nil || len(rows) != 1 || rows[0].Context != canonical || rows[0].LastSeenUnixMs != f.now.UnixMilli() {
		t.Fatal("retained chat lost the in-memory last-seen time", rows, err)
	}

	renamed := claim
	renamed.ChatTitle = "Renamed chat"
	renew(renamed)
	if unchanged(before) {
		t.Fatal("a changed title was not written")
	}
	before = stat()
	renew(renamed)
	if !unchanged(before) {
		t.Fatal("the renewal after a title change wrote again")
	}

	*f.now = f.now.Add(messageChatSeenCheckpoint)
	renew(renamed)
	if unchanged(before) {
		t.Fatal("the coarse last-seen checkpoint was not written")
	}
	restarted, err := openMessageStore(f.run.state, func() time.Time { return *f.now })
	if err != nil {
		t.Fatal(err)
	}
	rows, err = restarted.retainedChats(f.run.ctx, f.self.Account, f.selfProgram)
	if err != nil || len(rows) != 1 || rows[0].Title != "Renamed chat" || rows[0].LastSeenUnixMs != f.now.UnixMilli() {
		t.Fatal("checkpoint lost after restart", rows, err)
	}
}

// A source binds one chat. While its first bind writes the chat record
// outside the directory lock, the same source claiming a second chat is
// refused and writes no record for it.
func TestMessagesChatSourceBindsOneChatWhileItsRecordIsWritten(t *testing.T) {
	f := messagesObserveFixture(t)
	ctx := t.Context()
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	source := "source-one-chat"
	presence := f.run.d.announceInSession(f.run.ctx, subject, session, wire.ApplicationPresence{Application: "native-agent", LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: source}}})
	if presence.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(presence)
	}
	if out, err := f.reader.InboxOpenChat(presence.Instance, source, "", msg.ChatBinding{}); err != nil || out.Outcome != msg.OutcomeOpened {
		t.Fatal(out, err)
	}
	writing, release := make(chan struct{}), make(chan struct{})
	// Only the first write waits; a second chat's write, if one runs,
	// passes at once and leaves a second record.
	var started atomic.Bool
	f.store.chatWrite = func() {
		if started.Swap(true) {
			return
		}
		close(writing)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	first := make(chan msg.ChatInboxChange, 1)
	go func() {
		out, _ := f.reader.InboxOpenChat(presence.Instance, source, "", msg.ChatBinding{ChatID: "first-chat", ChatTitle: "First", SourceInstance: presence.Instance})
		first <- out
	}()
	select {
	case <-writing:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second, err := f.reader.InboxOpenChat(presence.Instance, source, "", msg.ChatBinding{ChatID: "second-chat", ChatTitle: "Second", SourceInstance: presence.Instance})
	close(release)
	if err != nil || second.Outcome != msg.OutcomeForbidden {
		t.Fatal("a second chat of a binding source was admitted", second, err)
	}
	var out msg.ChatInboxChange
	select {
	case out = <-first:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if out.Outcome != msg.OutcomePage || out.Context == "" {
		t.Fatal("the first bind did not complete", out)
	}
	records, err := filepath.Glob(filepath.Join(f.store.dir, "sequences", "chat-*.json"))
	if err != nil || len(records) != 1 {
		t.Fatal("chat records", records, err)
	}
}
