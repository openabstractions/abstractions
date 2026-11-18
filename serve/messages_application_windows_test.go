//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

func TestMessageApplicationFamilyKeepsNativeImageAndRegistrationBoundaries(t *testing.T) {
	base := "oa-claude-integration"
	a, b := base+"-"+strings.Repeat("a", 32), base+"-"+strings.Repeat("b", 32)
	f := messagesObserveFixtureNamed(t, a, "current-a.exe")
	// Cross-platform family spelling is injected; all registration, image and
	// person Keep checks remain the actual native directory owners.
	family := func(name string) string {
		if name == base || name == a || name == b {
			return base
		}
		return name
	}
	image := func(leaf string) string {
		switch leaf {
		case "current-a.exe":
			return a
		case "current-b.exe":
			return b
		}
		return ""
	}
	resolve := func(name string) (string, error) {
		return f.run.d.resolveMessageApplicationWith(f.run.ctx, name, family, image)
	}
	if got, err := resolve(base); err != nil || got != a {
		t.Fatal(got, err)
	}
	raw, err := os.ReadFile(f.selfProgram)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "current-b.exe")
	if err := os.WriteFile(program, raw, 0700); err != nil {
		t.Fatal(err)
	}
	agent1478Register(t, f.run, b, identity.NormalizeSubjectProgram(program))
	if got, err := resolve(base); err != nil || got != a {
		t.Fatal("registration supplied Keep", got, err)
	}
	agent1478Set(t, f.run, b, "", true)
	answer(t, f.run.f, agent1478Question(t, f.run, b).ID, "keep")
	agent1478Wait(t, f.run, b, "enrolled")
	if got, err := resolve(base); got != "" || !errors.Is(err, errMessageApplicationAmbiguous) {
		t.Fatal("family collision selected a receiver", got, err)
	}
	old := f.run.d.currentAgentEnrollmentImage(f.run.ctx, a, nil)
	if old.Enrollment == nil {
		t.Fatal(old)
	}
	agent1478Set(t, f.run, a, old.Enrollment.Revision, false)
	if got, err := resolve(base); err != nil || got != b {
		t.Fatal("current replacement not selected", got, err)
	}
	if got, err := resolve(a); err != nil || got != a {
		t.Fatal("registered unkept exact name became absence", got, err)
	}
	// Replace the file identity retained by Keep. The inert image reader used
	// by this fixture deliberately validates file identity rather than signing.
	if err := os.Rename(program, program+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, raw, 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := resolve(base); got != "" || !errors.Is(err, errMessageApplicationUnavailable) {
		t.Fatal("changed native image became usable/absent", got, err)
	}
	if got, err := resolve("unregistered-exact"); got != "" || !errors.Is(err, errMessageApplicationUnknown) {
		t.Fatal(got, err)
	}
	current := f.run.d.currentAgentEnrollmentImage(f.run.ctx, "opencode", nil)
	if current.Outcome == applications.OutcomePage && current.Enrollment != nil && current.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		t.Fatal("stock inherited enrollment", current)
	}
}

// A receiver word reaches a registration and a helper family in any case,
// and two registered names that differ only by case are both candidates.
func TestAReceiverNameMatchesInAnyCase(t *testing.T) {
	base := "oa-claude-integration"
	a := base + "-" + strings.Repeat("a", 32)
	f := messagesObserveFixtureNamed(t, a, "current-a.exe")
	family := func(name string) string {
		if name == base || name == a {
			return base
		}
		return name
	}
	image := func(leaf string) string {
		if leaf == "current-a.exe" {
			return a
		}
		return ""
	}
	for _, word := range []string{strings.ToUpper(a), "OA-Claude-Integration"} {
		if got, err := f.run.d.resolveMessageApplicationWith(f.run.ctx, word, family, image); err != nil || got != a {
			t.Fatalf("%q reached %q (%v), want %q", word, got, err, a)
		}
	}
	if got := registeredNamesFolded(map[string]bool{"twin": true, "Twin": true, "other": true}, "TWIN"); len(got) != 2 {
		t.Fatalf("names differing only by case: %v, want both", got)
	}
}

// A registered name written exactly as asked wins; one that matches only by
// letter case comes after the words receivers declare, and is found when no
// receiver declares the word.
func TestACaseOnlyNameComesAfterDeclaredWords(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agent(t, "echo", "Echo app", nil, false)
	w.agent(t, "echo-helper", "Echo helper", map[string]any{"other_names": []string{"ECHO"}}, true)
	w.wantReaches(t, "echo", "echo")
	w.wantReaches(t, "ECHO", "echo-helper")
	w.wantReaches(t, "Echo", "echo-helper")
	w.agent(t, "solo", "Solo app", nil, false)
	w.wantReaches(t, "SOLO", "solo")

	// A word a registration whose host verdict is still unread declares is
	// taken by no case-only name.
	w.agent(t, "mute", "Mute app", nil, false)
	panel, err := json.Marshal(map[string]any{"name": "mute-helper", "agent_host": map[string]any{
		"program": "Programs/mute-helper/mute-helper.exe", "signer": "authenticode-dn-sha256:" + strings.Repeat("ab", 32), "other_names": []string{"MUTE"}},
		"panel": map[string]any{"sections": []any{map[string]any{"id": "assistant", "title": "Assistant", "kind": "agent"}}}})
	if err != nil {
		t.Fatal(err)
	}
	w.agentKeeping(t, "mute-helper", "Mute helper", panel, true, false)
	w.wantReaches(t, "mute", "mute")
	w.wantAnswer(t, "MUTE", msg.OutcomeUnavailable, "receiver_unavailable")
}

// A case-only match that is no enrolled receiver leaves the word to an
// enrolled receiver's title: an unsigned helper in the person's own folder
// titled OpenCode takes OpenCode beside OpenCode's own app registered as
// opencode, while the exact name opencode stays with that app.
func TestACaseOnlyNameThatReceivesNothingLeavesTheWordToATitle(t *testing.T) {
	w := newReceiverWordRun(t)
	messagesDiscoveryAgent(t, w.f, "opencode", "OpenCode desktop", false)
	w.agent(t, "oc-helper", "OpenCode", nil, false)
	w.wantReaches(t, "OpenCode", "oc-helper")
	w.wantReaches(t, "OPENCODE", "oc-helper")
	if _, reason := w.prepare(t, "opencode"); reason == "access:oc-helper" {
		t.Fatal("the exact name opencode reached the helper titled OpenCode")
	}
	w.agent(t, "oc-second", "OpenCode", nil, false)
	w.wantAnswer(t, "OpenCode", msg.OutcomeConflict, "ambiguous_receiver")
}
