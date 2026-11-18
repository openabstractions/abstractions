//go:build oa_identitytest

package main

import (
	"path/filepath"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/identitytest"
)

// A box's chat claim carrying host launch facts is refused before the
// runtime opens its cwd (InboxOpenChat, messages_native_inbox.go): the
// folder lies outside the box's grants (box admission ruling §3 condition
// 3). A box's claim without launch facts, and an unboxed program's claim
// with them, go on as before.
func TestBoxedCallerChatLaunchRefused(t *testing.T) {
	image := filepath.Join(t.TempDir(), "agent.exe")
	peers := identitytest.New(t,
		identitytest.Facts{User: identity.User{Kind: "windows", SID: "fixture-owner", Container: identity.Container{Kind: "appcontainer", ID: "S-1-15-2-1-2-3-4-5-6-7", Box: "app/0123456789abcdef"}}, Path: image},
		identitytest.Facts{User: identity.User{Kind: "windows", SID: "fixture-owner"}, Path: image})
	boxed, plain := peers[0], peers[1]
	launch := &msg.ChatBinding{ChatID: "chat", Launch: &msg.ChatLaunch{Session: "chat", Origin: msg.ChatOriginCli, Cwd: filepath.Join(t.TempDir(), "outside"), Mode: msg.ChatModeDefault}}
	if !boxedChatLaunch(boxed, launch) {
		t.Fatal("a boxed claim with a host cwd was admitted")
	}
	if boxedChatLaunch(boxed, &msg.ChatBinding{ChatID: "chat"}) || boxedChatLaunch(boxed, nil) {
		t.Fatal("a boxed claim without launch facts was refused")
	}
	if boxedChatLaunch(plain, launch) {
		t.Fatal("an unboxed claim with launch facts was refused")
	}
}
