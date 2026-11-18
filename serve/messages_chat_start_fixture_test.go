package main

import (
	"sync/atomic"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// retainedChatSession is the session of the fixtures' retained chat.
const retainedChatSession = "11111111-1111-4111-8111-111111111111"

// retainedChat is a retained chat whose recorded launch a claude-v1 recipe
// resumes.
func retainedChat(t *testing.T) *msg.ChatBinding {
	t.Helper()
	return retainedChatOf(t, retainedChatSession)
}

// retainedChatOf is retainedChat with its own session.
func retainedChatOf(t *testing.T, session string) *msg.ChatBinding {
	t.Helper()
	launch := &msg.ChatLaunch{Session: session, Cwd: t.TempDir(), Origin: msg.ChatOriginDesktop, Mode: msg.ChatModePlan}
	return &msg.ChatBinding{ChatID: launch.Session, Launch: launch}
}

// chatStartFixture is a question to a retained chat whose recipe can start
// it. It replaces the retired attach-* fixture for the start properties
// every conversation shares.
func chatStartFixture(t *testing.T) (*applicationsHost, string, *messageRecord, *atomic.Int32, *bool) {
	t.Helper()
	return messagesStartProgressFixtureWith(t, "", "claude-v1", retainedChat(t))
}

// chatFixtureContext is the chat-* context the fixture's question addresses.
func chatFixtureContext(t *testing.T, r *messageRecord) string {
	t.Helper()
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return request.Context
}
