//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// An 8 MiB chat with a 3 MiB tool result from a program on A reaches the
// local model host of the paired PC B byte-equal: A's lists travel to
// B's store, B relays the digests to the model host it started, and the
// model host reads them through B's content reader into the stand-in
// llama-server's body. The second turn writes only what is new.
func TestTwoRuntimesLongChatReachesTheModelHostOfB(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("two paired runtimes need native Program and loopback proof")
	}
	host := stageLongChatModelHost(t)
	a := preparePairedSide(t, "a", bin, `{"declared":true}`, t.TempDir())
	// B's home is short: the model host names its engine's channel under
	// it, and that name must fit an AF_UNIX path.
	// The protected temporary folder is itself deep, so B's home sits beside it.
	home, err := os.MkdirTemp(filepath.Dir(os.TempDir()), "b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	b := preparePairedSide(t, "b", bin, `{"declared":true}`, home)
	b.address = freeLoopbackPort(t)
	self := testProgram(t)
	b.operator = self
	b.firstStart(t)
	seedPairing(t, a, b)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// The person declares the model host on B with B's own command and keeps
	// it there; A's program may chat on B's model host.
	withSideRights(t, b, func(r *runtimeRights) string {
		for _, rule := range []struct {
			program, action string
		}{{bin, ActionProviderManage}, {self, ActionProviderManage}, {self, asks.AnswerAction}} {
			if err := setSideRule(r, rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(rule.program)}, rule.action, credentials.ResourceAccount); err != nil {
				t.Fatal(err)
			}
		}
		return ""
	})
	withSideRights(t, a, func(r *runtimeRights) string {
		if err := setSideRule(r, rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(self)}, inference.ActionComplete, inference.ResourceHost("machine-b/"+modelHostName)); err != nil {
			t.Fatal(err)
		}
		return ""
	})
	b.start(t)
	a.start(t)
	b.waitStarted(t)
	who, _, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	host.declare(t, b.options.endpoint, bin, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(bin))})
	// The person lets A use the model host on B once it is declared: the
	// rule names the host as B serves it now.
	setCompleteRule(t, b.options.endpoint, "remote:"+hex.EncodeToString(a.key[:]), modelHostName, true)
	a.waitModel(t, func(s routerclient.ModelsSnapshot) bool { return strings.Contains(fmt.Sprintf("%+v", s), pairedModel) })

	messages := []wire.ChatMessage{{Role: wire.RoleSystem, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "FAKE_DIGEST helper"}}}}
	for i := range 4000 {
		role := wire.RoleUser
		if i%2 == 1 {
			role = wire.RoleAssistant
		}
		messages = append(messages, wire.ChatMessage{Role: role, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: fmt.Sprintf("%d ", i) + strings.Repeat("x", 2048)}}})
	}
	messages = append(messages[:10], append([]wire.ChatMessage{
		{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolCall, CallID: "call-1", Name: "read", Arguments: "{}"}}},
		{Role: wire.RoleTool, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolResult, CallID: "call-1", Text: strings.Repeat("r", 3<<20)}}},
	}, messages[10:]...)...)
	want := func(messages []wire.ChatMessage) string {
		sum := sha256.New()
		for _, m := range messages {
			for _, p := range m.Parts {
				sum.Write([]byte(p.Text))
			}
		}
		return fmt.Sprintf("messages:%d text:sha256:%s", len(messages), hex.EncodeToString(sum.Sum(nil)))
	}
	chat := a.pairedChat(t)
	if reply := pairedTurn(t, chat, messages); reply.Result.Outcome != wire.ChatResultOutcomeCompleted || !strings.Contains(reply.Text, want(messages)) {
		t.Fatalf("first turn: %+v %q, want %q", reply.Result, reply.Text, want(messages))
	}
	before := b.storedBytes(t)
	messages = append(messages,
		wire.ChatMessage{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "ok"}}},
		wire.ChatMessage{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: strings.Repeat("y", 4<<10)}}})
	if reply := pairedTurn(t, chat, messages); reply.Result.Outcome != wire.ChatResultOutcomeCompleted || !strings.Contains(reply.Text, want(messages)) {
		t.Fatalf("second turn: %+v %q, want %q", reply.Result, reply.Text, want(messages))
	}
	if grew := b.storedBytes(t) - before; grew > 256<<10 {
		t.Fatalf("B's store grew %d bytes for a second turn of 4 KiB", grew)
	}
}
