//go:build windows

package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The full-tools question is admitted only for a sender chat that sent to
// the receiving chat. A chat that only received from the receiving chat,
// and a thread row written before sends were recorded, are refused.
func TestFullToolsRequestNeedsTheSenderChatsOwnSend(t *testing.T) {
	for _, thread := range []string{"sent", "only received", "row before the field"} {
		t.Run(thread, func(t *testing.T) {
			r := fullToolsRuntime(t)
			switch thread {
			case "sent", "row before the field":
				r.note(t, "full-tools-sent")
			case "only received":
				back := msg.SendRequest{To: "app:native-agent", Context: "source", Kind: msg.KindNote, Subject: "back", Body: "dummy back",
					IdempotencyKey: "full-tools-back", ExpiresUnixMs: r.f.now.Add(time.Hour).UnixMilli()}
				if sent, err := r.receiver.Send(r.ri, "target", back); err != nil || sent.Outcome != msg.OutcomeSent {
					t.Fatal("the receiving chat's note", sent, err)
				}
			}
			if thread == "row before the field" {
				store := r.f.other.host.messages
				path := store.threadPath(r.f.otherSubject.Account, messageChat{Program: "app:other-agent", Context: "target"})
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				index := readMessageThreads(raw)
				for i := range index.Peers {
					index.Peers[i].Sent = 0
				}
				earlier, err := json.Marshal(index)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, earlier, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := r.request(t, "source", true)
			if refused := out.Outcome == msg.FullToolsOutcomeForbidden; refused != (thread != "sent") {
				t.Fatalf("%s: %+v", thread, out)
			}
		})
	}
}
