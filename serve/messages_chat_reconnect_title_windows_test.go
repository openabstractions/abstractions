//go:build windows

package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Two OpenCode chats share the host title "Greeting". OpenCode restarts and
// its new helpers reclaim both chats in the same second; later the runtime
// restarts and they reclaim them again. Each chat keeps the listed name it
// had: the time OA first bound it, never the reconnect time or a count
// (owner, 2026-11-28: "Greeting · Nov 27 03:44:50" became
// "Greeting · 11:01:58 (2)").
func TestMessagesChatReconnectKeepsListedTitle(t *testing.T) {
	f := messagesObserveFixture(t)
	var clock atomic.Int64
	clock.Store(time.Now().Truncate(time.Minute).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	f.run.d.now, f.store.now = now, now
	advance := func(d time.Duration) { clock.Add(int64(d)) }

	_, one := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-one", "Greeting", "source-a1")
	firstOne := now()
	// Both chats start within one lease and one minute; their names carry seconds.
	advance(20 * time.Second)
	_, two := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-two", "Greeting", "source-a2")
	firstTwo := now()

	titles := func(when string) map[string]string {
		t.Helper()
		listed, err := messagesBaseListing(f.other, msg.InboxQuery{})
		if err != nil || listed.Outcome != msg.OutcomePage {
			t.Fatal(when, listed, err)
		}
		out := map[string]string{}
		for _, row := range listed.Inboxes {
			if row.Context == one || row.Context == two {
				out[row.Context] = row.ChatTitle
			}
		}
		if len(out) != 2 {
			t.Fatal(when, "chats missing from the listing", listed)
		}
		return out
	}
	want := map[string]string{
		one: "Greeting · " + messageListedTime(firstOne, now(), true),
		two: "Greeting · " + messageListedTime(firstTwo, now(), true),
	}
	same := func(when string, got map[string]string) {
		t.Helper()
		for context, title := range want {
			if got[context] != title {
				t.Fatalf("%s: listed %q, want %q (all %v)", when, got[context], title, got)
			}
		}
	}
	same("first bind", titles("first bind"))

	// OpenCode restarts: new helpers reclaim both chats in one second.
	advance(5 * time.Second)
	callB, _ := messages1608Call(t)
	reconnected := &messagesReceiver{host: f.reader.host, call: callB, ctx: f.run.ctx}
	for chat, context := range map[string]string{"chat-one": one, "chat-two": two} {
		if _, again := messagesTypedChatAt(t, f, reconnected, "native-agent", chat, "Greeting", "source-b-"+chat); again != context {
			t.Fatal("reconnect changed the chat's context", chat, again, context)
		}
	}
	same("host reconnect", titles("host reconnect"))
	records, err := filepath.Glob(filepath.Join(f.store.dir, "starts", "chat-*.json"))
	if err != nil || len(records) != 2 {
		t.Fatal("start records", records, err)
	}

	// The runtime restarts: its store knows the chats only from disk.
	restarted, err := openMessageStore(f.run.state, now)
	if err != nil {
		t.Fatal(err)
	}
	f.reader.host.messages = restarted
	advance(5 * time.Second)
	callC, _ := messages1608Call(t)
	again := &messagesReceiver{host: f.reader.host, call: callC, ctx: f.run.ctx}
	for _, chat := range []string{"chat-one", "chat-two"} {
		messagesTypedChatAt(t, f, again, "native-agent", chat, "Greeting", "source-c-"+chat)
	}
	same("runtime restart", titles("runtime restart"))

	// A host rename still reaches the listing.
	messagesTypedChatAt(t, f, again, "native-agent", "chat-one", "Renamed", "source-c-chat-one-renamed")
	if got := titles("rename"); got[one] != "Renamed" || got[two] != "Greeting" {
		t.Fatal("rename did not reach the listing", got)
	}
}

// A damaged start record, malformed or over its size limit, is replaced at
// the chat's next bind, and the chat lists by the time OA then knows for it.
// A listing of the chat while it is retained repairs it too, and logs once.
func TestMessagesChatStartRecordRepairs(t *testing.T) {
	f := messagesObserveFixture(t)
	_, context := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-repair", "Greeting", "source-r1")
	records, err := filepath.Glob(filepath.Join(f.store.dir, "starts", "chat-*.json"))
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	damaged := map[string][]byte{
		"malformed": []byte("{broken"),
		"oversized": []byte(`{"Profile":"` + messageChatStartProfile + `","Started":1}` + strings.Repeat(" ", 2*messageChatStartLimit)),
	}
	restart := func() *messageStore {
		t.Helper()
		restarted, err := openMessageStore(f.run.state, func() time.Time { return *f.now })
		if err != nil {
			t.Fatal(err)
		}
		f.reader.host.messages = restarted
		return restarted
	}
	repaired := func(when string) {
		t.Helper()
		raw, err := os.ReadFile(records[0])
		if err != nil || len(raw) > messageChatStartLimit || !strings.Contains(string(raw), messageChatStartProfile) {
			t.Fatal(when, "start record was not repaired", len(raw), err)
		}
	}
	for name, raw := range damaged {
		if err := os.WriteFile(records[0], raw, 0600); err != nil {
			t.Fatal(err)
		}
		restarted := restart()
		call, _ := messages1608Call(t)
		messagesTypedChatAt(t, f, &messagesReceiver{host: f.reader.host, call: call, ctx: f.run.ctx}, "native-agent", "chat-repair", "Greeting", "source-"+name)
		repaired(name + " bind")
		if at, ok := restarted.chatStartedAt(context); !ok || at.UnixMilli() <= 0 {
			t.Fatal(name, "repaired start not remembered", at, ok)
		}
	}

	if err := os.WriteFile(records[0], damaged["oversized"], 0600); err != nil {
		t.Fatal(err)
	}
	restarted := restart()
	kept, err := restarted.retainedChats(f.run.ctx, f.self.Account, f.selfProgram)
	if err != nil || len(kept) != 1 || kept[0].Context != context {
		t.Fatal(kept, err)
	}
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	for range 3 {
		if at := restarted.retainedChatStarted(f.run.ctx, kept[0]); at.UnixMilli() != kept[0].LastSeenUnixMs {
			t.Fatal("retained chat did not list by its repaired last-seen time", at, kept[0].LastSeenUnixMs)
		}
	}
	repaired("retained listing")
	if lines := strings.Count(logged.String(), "chat start record"); lines != 1 {
		t.Fatal("a damaged start record was logged more than once", logged.String())
	}
}
