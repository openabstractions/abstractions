package main

import (
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// TestStandInAdmitsItsLoadedModel starts a chat on the stand-in's provider as
// the runtime relays it to the leaf, and the leaf admits it.
func TestStandInAdmitsItsLoadedModel(t *testing.T) {
	engine, err := listenChatEngine([]string{"journey-chat-small"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	provider, err := newProvider(engine.Addr().String(), "journey-chat", []string{"journey-chat-small"})
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	runtime := inference.Subject{Account: "S-1-5-21-journey", Program: `C:\oa\openabstractions.exe`}
	request := wire.RequestV4{
		Identity: acceptance.RequestIdentity{Key: "journey", HistoryEpoch: provider.GetChatHistoryWindow(runtime).Window.HistoryEpoch},
		Target:   wire.ChatTarget{Model: "journey-chat-small"},
		Content: wire.ChatContentV4{Messages: []wire.ChatMessage{{Role: wire.RoleUser,
			Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "hello"}}}}, Guarantees: []wire.ChatGuarantee{}},
	}
	if a := provider.StartV4(t.Context(), runtime, request); a.Outcome != wire.ChatStartOutcomeAccepted {
		t.Fatalf("the leaf refused its loaded model: %s %s", a.Outcome, a.Reason)
	}
}
