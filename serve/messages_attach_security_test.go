package main

import (
	"context"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// messageStartFixtureConsent returns the sender's consent for the fixture's
// receiver recipe, as progressMessageStart computes it.
func messageStartFixtureConsent(t *testing.T, h *applicationsHost, r *messageRecord) messageStartConsent {
	t.Helper()
	target, err := h.directory.prepareMessageStart(context.Background(), "receiver")
	if err != nil {
		t.Fatal(err)
	}
	consent, ok := h.messageStartConsent(context.Background(), r, target)
	if !ok {
		t.Fatal("fixture sender not admitted")
	}
	return consent
}

// VISION 2026-10-31: the start permit binds the sentence it was granted
// under. A permit granted under the earlier sentence admits nothing and the
// person is asked once more; a "Never allow" given under it stays in force.
func TestMessageStartPermitUnderEarlierSentenceAsksAgain(t *testing.T) {
	for _, c := range []struct {
		previous, earlier bool
	}{{false, true}, {false, false}, {true, true}, {true, false}} {
		earlier := c.earlier
		h, key, r, calls, _ := messagesStartProgressFixture(t)
		consent := messageStartFixtureConsent(t, h, r)
		if consent.resource == consent.earlier[2] || consent.resource == consent.earlier[1] || len(consent.earlier) != 3 {
			t.Fatal("resource does not bind the sentence")
		}
		for _, resource := range []string{consent.resource, consent.earlier[2], consent.earlier[1]} {
			if _, ok := grants.MessageStartResource(resource); !ok {
				t.Fatal(resource)
			}
		}
		earlierResource := consent.earlier[2]
		if c.previous {
			earlierResource = consent.earlier[1]
		}
		if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, earlierResource, earlier); err != nil {
			t.Fatal(err)
		}
		asked := ""
		h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, _ string, resource string) string {
			asked = resource
			return "pending"
		}
		if err := h.progressMessageStartSettled(context.Background(), key, r); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 0 {
			t.Fatal("earlier-sentence decision started the receiver", earlier)
		}
		if earlier && asked != consent.resource || !earlier && asked != "" {
			t.Fatalf("earlier permit %v asked %q", earlier, asked)
		}
	}
}

// The resource names the receiver and binds the owner's sentence; a paired
// subject's resource differs from every native one and changes with a new
// pairing. The receiver's program, enrollment and recipe stay out of it.
func TestMessageStartResourceBindsSentenceAndPairing(t *testing.T) {
	paired := messagePairedStartResource("aa", "g1", "receiver")
	if paired == messagePairedStartResource("aa", "g2", "receiver") || paired == messagePairedStartResource("bb", "g1", "receiver") || paired == messageStartResource("receiver") {
		t.Fatal("paired resource ignores the pinned key or the pairing generation")
	}
	for _, resource := range []string{paired, messageStartResource("receiver")} {
		if name, ok := grants.MessageStartResource(resource); !ok || name != "receiver" {
			t.Fatal(resource)
		}
	}
	if !strings.Contains(messageStartWording(), grants.MessageStartDisplaySlot) || !strings.Contains(messageStartWording(), "also while you're away") || messageStartWording() == messageStartPreviousWording() {
		t.Fatal("bound wording", messageStartWording())
	}
	if messageStartResource("receiver") == messageStartResource("other") || messageStartResource("receiver") == messageStartResourceWorded("receiver", messageStartPreviousWording()) {
		t.Fatal("resource not tied to the receiver name and the sentence")
	}
}
