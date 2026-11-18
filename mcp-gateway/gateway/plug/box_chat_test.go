package plug

import (
	"encoding/json"
	"os"
	"testing"
)

// TestBoxChatStartNamesItsChatAndKey: a box chat start names the chat and
// key the runtime started the plug with, takes them out of the plug's
// environment, and keeps the Host's other methods; a start missing either
// is refused.
func TestBoxChatStartNamesItsChatAndKey(t *testing.T) {
	t.Setenv(boxChatVariable, "chat-7")
	t.Setenv(boxHelperVariable, "0123456789abcdef0123456789abcdef")
	boxed, ok := boxChatOf(&atStartHost{})
	if !ok {
		t.Fatal("a complete box chat start was refused")
	}
	chat := hostChat{host: boxed}
	if got, err := chat.ChatAtStart(t.Context()); err != nil || got.ChatID != "chat-7" {
		t.Fatalf("ChatAtStart = %+v, %v", got, err)
	}
	if key := chat.AdapterKeyAtStart(); key != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("AdapterKeyAtStart = %q", key)
	}
	if _, ok := chat.FormerChatStart(); ok {
		t.Fatal("a Host without a former start got one")
	}
	for _, name := range []string{boxChatVariable, boxHelperVariable} {
		if _, set := os.LookupEnv(name); set {
			t.Fatalf("%s stayed in the plug's environment", name)
		}
	}
	if _, ok := boxChatOf(&atStartHost{}); ok {
		t.Fatal("a box chat start without its chat and key was served")
	}
}

// formerAtStartHost is atStartHost with an earlier start whose answer
// names no chat.
type formerAtStartHost struct{ atStartHost }

func (*formerAtStartHost) FormerChatStart() FormerChatStart {
	return FormerChatStart{
		Schema:    map[string]any{"type": "object"},
		Arguments: func(raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
		Answer:    func(generic json.RawMessage) json.RawMessage { return generic },
	}
}

// TestBoxChatFormerAnswerNamesTheBoxedChat: under a box chat start, the
// earlier start's answer names the boxed chat as session_id.
func TestBoxChatFormerAnswerNamesTheBoxedChat(t *testing.T) {
	t.Setenv(boxChatVariable, "chat-7")
	t.Setenv(boxHelperVariable, "0123456789abcdef0123456789abcdef")
	boxed, ok := boxChatOf(&formerAtStartHost{})
	if !ok {
		t.Fatal("a complete box chat start was refused")
	}
	former, ok := hostChat{host: boxed}.FormerChatStart()
	if !ok {
		t.Fatal("the Host's former start was dropped")
	}
	var answer map[string]string
	if err := json.Unmarshal(former.Answer(json.RawMessage(`{"outcome":"observed","context":"c"}`)), &answer); err != nil || answer["session_id"] != "chat-7" || answer["outcome"] != "observed" {
		t.Fatalf("answer %v, %v", answer, err)
	}
}

// keyAtStartHost is a Host whose program hands the plug its key at start.
type keyAtStartHost struct{ turnHost }

func (*keyAtStartHost) AdapterKeyAtStart() string { return "" }

// TestPlugSaysWhichHostHandsItsKeyAtStart: the plug's chat says that a Host
// hands its key at start only when the Host does, the box chat's wrapper
// included, whatever key it hands.
func TestPlugSaysWhichHostHandsItsKeyAtStart(t *testing.T) {
	if (hostChat{host: &metaHost{}}).HandsAdapterKeyAtStart() {
		t.Fatal("a Host whose host pieces hand the key on their start call hands it at start")
	}
	if !(hostChat{host: &keyAtStartHost{}}).HandsAdapterKeyAtStart() {
		t.Fatal("a Host that hands its key at start, here empty, does not")
	}
	t.Setenv(boxChatVariable, "chat-7")
	t.Setenv(boxHelperVariable, "0123456789abcdef0123456789abcdef")
	boxed, ok := boxChatOf(&atStartHost{})
	if !ok {
		t.Fatal("a complete box chat start was refused")
	}
	if !(hostChat{host: boxed}).HandsAdapterKeyAtStart() {
		t.Fatal("a box chat does not hand its key at start")
	}
}
