package main

import (
	"context"
	"errors"
	"fmt"
	storageapi "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
)

// The Go library's recipe against the runtime's sealed text store: an
// 8 MiB chat of 4,000 messages with a 3 MiB tool result travels as stored
// lists and a part by digest, the store holds every piece, and the next
// turn uploads only its newest list.
func TestGoLibraryStoresALongChat(t *testing.T) {
	content, _, _, ctx := textWriter(t)
	transport := listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)}
	store := inferenceclient.ChatV3Store{Reader: storageclient.NewWithTransport(transport), Writer: storageclient.NewWriterWithTransport(transport)}
	messages := []wire.ChatMessage{{Role: wire.RoleSystem, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "You are a helper."}}}}
	for i := range 4000 {
		role := wire.RoleUser
		if i%2 == 1 {
			role = wire.RoleAssistant
		}
		text := fmt.Sprintf("%d ", i) + strings.Repeat("x", 2048)
		messages = append(messages, wire.ChatMessage{Role: role, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: text}}})
	}
	messages = append(messages[:10], append([]wire.ChatMessage{{Role: wire.RoleTool, Parts: []wire.ChatInputPart{
		{Kind: wire.PartKindToolResult, CallID: "call-1", Text: strings.Repeat("r", 3<<20)}}}}, messages[10:]...)...)
	request := wire.RequestV4{Target: wire.ChatTarget{Model: "stand-in"}, Content: wire.ChatContentV4{Messages: messages}}

	objects := func() int {
		content.text.mu.Lock()
		defer content.text.mu.Unlock()
		return len(content.text.objects)
	}
	sent, err := inferenceclient.PrepareChatV4(ctx, request, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent.Content.MessageLists) < 8 {
		t.Fatalf("an 11 MiB chat travels as %d lists", len(sent.Content.MessageLists))
	}
	answer, err := storageapi.NewContentReaderClient(store.Reader.Transport().WithContext(ctx)).Missing(sent.Content.MessageLists)
	if err != nil || len(answer.Missing) != 0 {
		t.Fatalf("after the upload the store lacks %v (%v)", answer.Missing, err)
	}
	first := objects()

	next := request
	next.Content.Messages = append(append([]wire.ChatMessage(nil), messages...),
		wire.ChatMessage{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: strings.Repeat("a", 1800)}}},
		wire.ChatMessage{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: strings.Repeat("m", 1200)}}})
	if _, err := inferenceclient.PrepareChatV4(ctx, next, store); err != nil {
		t.Fatal(err)
	}
	if added := objects() - first; added > 1 {
		t.Fatalf("the next turn stored %d new objects, want at most its newest list", added)
	}
	small := wire.RequestV4{Content: wire.ChatContentV4{Messages: messages[:3]}}
	before := objects()
	if got, err := inferenceclient.PrepareChatV4(ctx, small, store); err != nil || len(got.Content.MessageLists) != 0 || objects() != before {
		t.Fatalf("a small chat: %d lists, %d new objects, %v", len(got.Content.MessageLists), objects()-before, err)
	}
}

// A program the text store refuses gets forbidden from Missing, which the Go
// library reads as "this program's chats stay inline", never as an overflow.
func TestGoLibraryReadsAStoreRefusalAsInline(t *testing.T) {
	content, _, _, ctx := textWriter(t)
	content.text.blocked = func(context.Context, inference.Subject) bool { return true }
	transport := listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)}
	store := inferenceclient.ChatV3Store{Reader: storageclient.NewWithTransport(transport), Writer: storageclient.NewWriterWithTransport(transport)}
	messages := make([]wire.ChatMessage, 0, 1200)
	for i := range 1200 {
		messages = append(messages, wire.ChatMessage{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: fmt.Sprintf("%d ", i) + strings.Repeat("x", 2048)}}})
	}
	request := wire.RequestV4{Target: wire.ChatTarget{Model: "stand-in"}, Content: wire.ChatContentV4{Messages: messages}}
	_, err := inferenceclient.PrepareChatV4(ctx, request, store)
	if !errors.Is(err, inferenceclient.ErrStoreForbidden) {
		t.Fatalf("a refused program's long chat answered %v, want ErrStoreForbidden", err)
	}
	if errors.Is(err, inferenceclient.ErrRequestCannotTravel) {
		t.Fatalf("a store refusal read as a request that cannot travel: %v", err)
	}
}
