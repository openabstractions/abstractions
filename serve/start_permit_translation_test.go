package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/remote"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// earlierStartFixture is the start fixture with one rule of the sender written
// in a form 0.9.0 and its previews stored: "current" and "previous" are the
// sentence forms, "legacy" the form before the sentence was bound.
func earlierStartFixture(t *testing.T, form string, permit bool) (h *applicationsHost, consent messageStartConsent, earlier string, progress func() (asked string, launched int32)) {
	t.Helper()
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	consent = messageStartFixtureConsent(t, h, r)
	target, err := h.directory.prepareMessageStart(context.Background(), "receiver")
	if err != nil {
		t.Fatal(err)
	}
	var sourceImage applicationAgentImage
	source := h.directory.currentAgentEnrollmentImage(context.Background(), "sender", &sourceImage)
	captured := capturedMessageAgent(*source.Enrollment, sourceImage)
	earlier = map[string]string{
		"current":  earlierStartResourceWorded(captured, target, messageStartWording()),
		"previous": earlierStartResourceWorded(captured, target, messageStartPreviousWording()),
		"legacy":   earlierStartLegacyResource(captured, target),
	}[form]
	if earlier == consent.resource {
		t.Fatal("the earlier form equals the current resource")
	}
	if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, earlier, permit); err != nil {
		t.Fatal(err)
	}
	progress = func() (string, int32) {
		asked := ""
		h.messageRights.firstUse = func(_ context.Context, _ rwire.Subject, _ func() asks.Publisher, _ string, resource string) string {
			asked = resource
			return "pending"
		}
		if err := h.progressMessageStartSettled(context.Background(), key, r); err != nil {
			t.Fatal(err)
		}
		return asked, calls.Load()
	}
	return h, consent, earlier, progress
}

func translateFixture(t *testing.T, h *applicationsHost) {
	t.Helper()
	if err := h.directory.translateStartPermits(context.Background(), h.messageRights, ""); err != nil {
		t.Fatal(err)
	}
}

func startRule(h *applicationsHost, subject rwire.Subject, resource string) rwire.RuleRead {
	return h.messageRights.policy.ReadRule(subject, grants.ApplicationMessageStartAction, resource)
}

// An allowed start from an earlier release starts the receiver with no
// question after the update, and the earlier rule stays for a person who goes
// back. The receiver's next release, with a new recipe, asks nothing.
func TestStartPermitFrom04ContinuesAfterMove(t *testing.T) {
	h, consent, earlier, progress := earlierStartFixture(t, "current", true)
	translateFixture(t, h)
	source := startRule(h, consent.subject, earlier)
	if source.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the earlier rule was removed: %+v", source)
	}
	// The carried rule keeps the reason of the person's answer.
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeFound || !got.Record.Rule.Permit || got.Record.Why != source.Record.Why {
		t.Fatalf("translated rule %+v, earlier %+v", got.Record, source.Record)
	}
	if asked, launched := progress(); asked != "" || launched != 1 {
		t.Fatalf("asked %q, launched %d", asked, launched)
	}
}

// A permit given under the previous sentence is asked once more, as before
// the update; nothing is carried for it.
func TestStartPermitUnderPreviousSentenceIsNotCarried(t *testing.T) {
	h, consent, _, _ := earlierStartFixture(t, "previous", true)
	translateFixture(t, h)
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("a previous-sentence permit was carried: %+v", got)
	}
}

// A Never allow under any earlier form still refuses after the update.
func TestNeverAllowContinuesAfterMove(t *testing.T) {
	for _, form := range []string{"current", "previous", "legacy"} {
		t.Run(form, func(t *testing.T) {
			h, consent, _, progress := earlierStartFixture(t, form, false)
			translateFixture(t, h)
			if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeFound || got.Record.Rule.Permit {
				t.Fatalf("translated rule %+v", got)
			}
			if asked, launched := progress(); asked != "" || launched != 0 {
				t.Fatalf("asked %q, launched %d", asked, launched)
			}
		})
	}
}

// The translation writes only where the current resource holds no rule: the
// person's later answer stays, and a second pass changes nothing.
func TestStartTranslationKeepsTheCurrentAnswer(t *testing.T) {
	h, consent, _, _ := earlierStartFixture(t, "current", true)
	if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, consent.resource, false); err != nil {
		t.Fatal(err)
	}
	translateFixture(t, h)
	translateFixture(t, h)
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeFound || got.Record.Rule.Permit {
		t.Fatalf("the person's answer changed: %+v", got)
	}
}

// The moving app's permits move with its subject and decide for its new
// program.
func TestMovedSenderKeepsItsStartPermits(t *testing.T) {
	h, consent, _, _ := earlierStartFixture(t, "current", true)
	translateFixture(t, h)
	to := rwire.Subject{Account: consent.subject.Account, Program: t.TempDir() + `\moved.exe`}
	if _, err := h.messageRights.policy.MoveSubjectRules(context.Background(), consent.subject, to, rights.RuleEdit{By: h.messageRights.self(), Why: installedByAdministratorWhy}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := startRule(h, to, consent.resource); got.Outcome != rwire.RuleReadOutcomeFound || !got.Record.Rule.Permit {
		t.Fatalf("moved rule %+v", got)
	}
}

// The person's revoke of a start permit removes it in every form, and a later
// pass brings nothing back.
func TestPanelStartEditReplacesEveryForm(t *testing.T) {
	h, consent, earlier, progress := earlierStartFixture(t, "current", true)
	// composeRightsBeforeLoad sets the same family on the runtime's policy.
	h.messageRights.policy.ResourceFamily = startPermitFamily
	translateFixture(t, h)
	current := startRule(h, consent.subject, consent.resource)
	edit, err := h.messageRights.policy.ChangeRuleContext(context.Background(), current.Revision, consent.subject, grants.ApplicationMessageStartAction, consent.resource,
		rights.RuleEdit{By: consent.subject, Family: true}, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("revoke %+v %v", edit, err)
	}
	for _, resource := range []string{consent.resource, earlier} {
		if got := startRule(h, consent.subject, resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("%s kept %+v", resource, got)
		}
	}
	translateFixture(t, h)
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the pass brought the permit back: %+v", got)
	}
	if asked, launched := progress(); asked != consent.resource || launched != 0 {
		t.Fatalf("asked %q, launched %d", asked, launched)
	}
}

// An expired permit and an expired Never allow carry nothing.
func TestExpiredStartAnswersAreNotCarried(t *testing.T) {
	for _, permit := range []bool{true, false} {
		h, consent, earlier, _ := earlierStartFixture(t, "current", permit)
		policy := h.messageRights.policy
		now := time.Now()
		policy.Clock = func() time.Time { return now }
		read := policy.ReadRule(consent.subject, grants.ApplicationMessageStartAction, earlier)
		edit, err := policy.ChangeRule(read.Revision, consent.subject, grants.ApplicationMessageStartAction, earlier,
			rights.RuleEdit{Permit: &permit, By: consent.subject, TTL: time.Second, Exact: true}, func() error { return nil })
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("expiring rule %+v %v", edit, err)
		}
		now = now.Add(2 * time.Second)
		translateFixture(t, h)
		if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("permit %v: an expired answer was carried: %+v", permit, got.Record)
		}
	}
}

// A carried permit keeps its expiry; the start decision also honours a Never
// allow stored under the earlier form with the current sentence.
func TestEarlierCurrentFormNeverAllowRefusesWithoutTranslation(t *testing.T) {
	h, consent, _, progress := earlierStartFixture(t, "current", false)
	if asked, launched := progress(); asked != "" || launched != 0 {
		t.Fatalf("asked %q, launched %d", asked, launched)
	}
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the decision wrote a rule: %+v", got)
	}
}

// A paired PC's earlier permit and Never allow carry to the paired
// form that names the receiver, its peer key, pairing generation and
// sentence.
func TestPairedStartAnswersAreCarried(t *testing.T) {
	for _, permit := range []bool{true, false} {
		h, _, _, _ := earlierStartFixture(t, "current", true)
		ctx := context.Background()
		s := pairingStateFixture(t)
		cert, transcript := pairingStatePeer(t)
		rev, _ := pairingStateRead(t, s)
		rev, err := s.stage(ctx, rev, cert, transcript, "peer", "")
		if err != nil {
			t.Fatal(err)
		}
		key := pairingKey(cert)
		if _, err := s.activate(ctx, rev, key, func(context.Context, pairingPeerRecord) (string, error) { return "fixture", nil }); err != nil {
			t.Fatal(err)
		}
		h.messageRights.messagePairing = s
		_, generation, _, err := messagePeerSnapshot(ctx, s, key)
		if err != nil {
			t.Fatal(err)
		}
		target, err := h.directory.prepareMessageStart(ctx, "receiver")
		if err != nil {
			t.Fatal(err)
		}
		subject := rwire.Subject{Account: h.directory.owner, Program: remote.SubjectPrefix + key}
		if err := h.messageRights.policy.Set(subject, grants.ApplicationMessageStartAction, earlierPairedStartResource(key, generation, target), permit); err != nil {
			t.Fatal(err)
		}
		translateFixture(t, h)
		got := startRule(h, subject, messagePairedStartResource(key, generation, "receiver"))
		if got.Outcome != rwire.RuleReadOutcomeFound || got.Record.Rule.Permit != permit {
			t.Fatalf("permit %v: carried %+v", permit, got)
		}
	}
}

// A new release of the receiver, with a new recipe, start session and
// profile, asks nothing: the start permit names the receiver and the
// sentence.
func TestStartPermitHoldsAcrossIntegrationRelease(t *testing.T) {
	h, _, _, progress := earlierStartFixture(t, "current", true)
	translateFixture(t, h)
	previous := h.directory.messageStartProfile
	h.directory.messageStartProfile = func(ctx context.Context, d facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		target, err := previous(ctx, d)
		target.Session, target.ProfileFingerprint = "released-session", "released-profile"
		return target, err
	}
	if asked, launched := progress(); asked != "" || launched != 1 {
		t.Fatalf("asked %q, launched %d", asked, launched)
	}
}

// An app whose recipe is gone or no longer parses holds up no pass: its
// recipe form cannot be computed, and the other forms still carry.
func TestMissingRecipeHoldsNoTranslation(t *testing.T) {
	for _, cause := range []string{"message start: recipe unavailable", "message start: approved folder unavailable"} {
		h, _, _, _ := earlierStartFixture(t, "current", true)
		h.directory.messageStartProfile = func(context.Context, facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
			return applicationMessageStartRequest{}, recipeCannotStart(errors.New(cause))
		}
		for _, only := range []string{"", "receiver", "sender"} {
			if _, err := h.directory.startCarries(context.Background(), h.messageRights, only); err != nil {
				t.Fatalf("%s, only %q: %v", cause, only, err)
			}
		}
		translateFixture(t, h)
	}
}

// A read that fails for a reason that may clear holds the pass for the app the
// move touches; the next pass completes, and a Never allow stays one with no
// question.
func TestFailedReadHoldsTheCarryAndKeepsNeverAllow(t *testing.T) {
	h, consent, _, progress := earlierStartFixture(t, "current", false)
	profile := h.directory.messageStartProfile
	failing := true
	h.directory.messageStartProfile = func(ctx context.Context, d facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
		if failing {
			return applicationMessageStartRequest{}, errors.New("applications: registration read failed")
		}
		return profile(ctx, d)
	}
	if _, err := h.directory.startCarries(context.Background(), h.messageRights, "receiver"); err == nil {
		t.Fatal("a failed read let the pass go ahead")
	}
	if got := startRule(h, consent.subject, consent.resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the held pass wrote %+v", got)
	}
	failing = false
	if err := h.directory.translateStartPermits(context.Background(), h.messageRights, "receiver"); err != nil {
		t.Fatal(err)
	}
	if got := startRule(h, consent.subject, consent.resource); got.Outcome != rwire.RuleReadOutcomeFound || got.Record.Rule.Permit {
		t.Fatalf("the Never allow did not carry: %+v", got)
	}
	if asked, launched := progress(); asked != "" || launched != 0 {
		t.Fatalf("asked %q, launched %d", asked, launched)
	}
}

// A 0.9.0 codex-v1 start permit, from an enrolled sender and from a paired
// computer, carries as an ordinary rule and gets a kept-wake entry bound to
// the written rule; a permit under another recipe gets none.
func TestUpgradeCarriesCodexChatSettingsEntry(t *testing.T) {
	pairFixtureReceiver(t, "codex-v1", true)
	for _, recipe := range []string{"codex-v1", "claude-v1"} {
		h, _, r, _, _ := messagesStartProgressFixtureWith(t, "ctx", recipe, nil)
		ctx := context.Background()
		consent := messageStartFixtureConsent(t, h, r)
		target, err := h.directory.prepareMessageStart(ctx, "receiver")
		if err != nil {
			t.Fatal(err)
		}
		var sourceImage applicationAgentImage
		source := h.directory.currentAgentEnrollmentImage(ctx, "sender", &sourceImage)
		earlier := earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, sourceImage), target, messageStartWording())
		if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, earlier, true); err != nil {
			t.Fatal(err)
		}
		s := pairingStateFixture(t)
		cert, transcript := pairingStatePeer(t)
		rev, _ := pairingStateRead(t, s)
		rev, err = s.stage(ctx, rev, cert, transcript, "peer", "")
		if err != nil {
			t.Fatal(err)
		}
		key := pairingKey(cert)
		if _, err := s.activate(ctx, rev, key, func(context.Context, pairingPeerRecord) (string, error) { return "fixture", nil }); err != nil {
			t.Fatal(err)
		}
		h.messageRights.messagePairing = s
		_, generation, _, err := messagePeerSnapshot(ctx, s, key)
		if err != nil {
			t.Fatal(err)
		}
		peer := rwire.Subject{Account: h.directory.owner, Program: remote.SubjectPrefix + key}
		if err := h.messageRights.policy.Set(peer, grants.ApplicationMessageStartAction, earlierPairedStartResource(key, generation, target), true); err != nil {
			t.Fatal(err)
		}
		translateFixture(t, h)
		self := h.messageRights.self()
		for _, pair := range [][2]rwire.RuleRead{
			{startRule(h, consent.subject, consent.resource), startRule(h, consent.subject, earlier)},
			{startRule(h, peer, messagePairedStartResource(key, generation, "receiver")), startRule(h, peer, earlierPairedStartResource(key, generation, target))},
		} {
			got, source := pair[0].Record, pair[1].Record
			if got == nil || source == nil || !got.Rule.Permit || got.Why != source.Why || got.SetBy.Program != self.Program {
				t.Fatalf("%s: carried %+v, want the reason of %+v", recipe, got, source)
			}
		}
		entries := keptWakeEntries(t, h.messageRights)
		if recipe == "codex-v1" && len(entries) != 2 || recipe != "codex-v1" && len(entries) != 0 {
			t.Fatalf("%s: kept-wake entries %+v", recipe, entries)
		}
		for _, e := range entries {
			if digest, _, _ := h.messageRights.policy.RuleDigest(ctx, e.Subjects[0], e.Action, e.Resource); !slices.Contains(e.Rule, digest) {
				t.Fatalf("entry %+v is not bound to the written rule %s", e, digest)
			}
		}
	}
}

// pairFixtureReceiver pairs the fixture app "receiver" with a catalogue
// entry whose earlier start profile is name, woken with the chat's settings
// when chatSettings.
func pairFixtureReceiver(t *testing.T, name string, chatSettings bool) {
	t.Helper()
	previous := formerStartProfileOf
	formerStartProfileOf = func(application string) (startprofile.Former, bool) {
		if application == "receiver" {
			return startprofile.Former{Name: name, ChatSettingsWake: chatSettings}, true
		}
		return previous(application)
	}
	t.Cleanup(func() { formerStartProfileOf = previous })
}

// A 0.9.0 start permit under a recipe whose profile is its receiver's
// catalogue entry's chat-settings profile carries kept; the same profile on
// a receiver no entry pairs with carries a plain permit. A pass that cannot
// read the receiver's recipe writes nothing toward it, and the next pass
// carries it kept.
func TestChatSettingsProfileFromCatalogue(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		paired bool
		unread bool
	}{{"paired", true, false}, {"unpaired", false, false}, {"unread first", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			if c.paired {
				pairFixtureReceiver(t, "codex-v1", true)
			} else {
				pairFixtureReceiver(t, "claude-v1", false)
			}
			h, _, r, _, _ := messagesStartProgressFixtureWith(t, "ctx", "codex-v1", nil)
			consent := messageStartFixtureConsent(t, h, r)
			target, err := h.directory.prepareMessageStart(ctx, "receiver")
			if err != nil {
				t.Fatal(err)
			}
			var sourceImage applicationAgentImage
			source := h.directory.currentAgentEnrollmentImage(ctx, "sender", &sourceImage)
			earlier := earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, sourceImage), target, messageStartWording())
			if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, earlier, true); err != nil {
				t.Fatal(err)
			}
			if c.unread {
				profile := h.directory.messageStartProfile
				h.directory.messageStartProfile = func(context.Context, facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
					return applicationMessageStartRequest{}, errors.New("applications: registration read failed")
				}
				if err := h.directory.translateStartPermits(ctx, h.messageRights, ""); err == nil {
					t.Fatal("a pass that could not read the receiver went ahead")
				}
				if got := startRule(h, consent.subject, consent.resource); got.Outcome == rwire.RuleReadOutcomeFound {
					t.Fatalf("the unread pass wrote %+v", got)
				}
				if entries := keptWakeEntries(t, h.messageRights); len(entries) != 0 {
					t.Fatalf("the unread pass kept %+v", entries)
				}
				h.directory.messageStartProfile = profile
			}
			translateFixture(t, h)
			if got := startRule(h, consent.subject, consent.resource); got.Record == nil || !got.Record.Rule.Permit {
				t.Fatalf("the permit did not carry: %+v", got)
			}
			entries := keptWakeEntries(t, h.messageRights)
			if c.paired && len(entries) != 1 || !c.paired && len(entries) != 0 {
				t.Fatalf("kept-wake entries %+v", entries)
			}
		})
	}
}

// keptWakeEntries reads r's kept-wake record.
func keptWakeEntries(t *testing.T, r *runtimeRights) []keptWakeEntry {
	t.Helper()
	data, err := os.ReadFile(r.kept().path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return decodeKeptWakes(data).Entries
}

// A 0.9.0 recipe form is computed from the registered recipe alone: while its
// approval cannot be read, or its folder is on a drive that does not answer,
// a Never allow and a permit under it still carry.
func TestRecipeFormCarriesWithoutApproval(t *testing.T) {
	for _, cause := range []string{"message start: native image unavailable", "message start: approved folder unavailable"} {
		for _, permit := range []bool{true, false} {
			h, _, r, _, _ := messagesStartProgressFixtureWith(t, "ctx", "codex-v1", nil)
			ctx := context.Background()
			consent := messageStartFixtureConsent(t, h, r)
			h.directory.messageStartForm = messageStartRecipeForm(func() (string, error) { return "windows:1", nil })
			h.directory.messageStartProfile = func(context.Context, facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
				return applicationMessageStartRequest{}, errors.New(cause)
			}
			base, _, _, err := h.directory.messageStartBase(ctx, "receiver")
			if err != nil {
				t.Fatal(err)
			}
			form, err := h.directory.earlierRecipeForm(ctx, base.Descriptor)
			if err != nil {
				t.Fatal(err)
			}
			var sourceImage applicationAgentImage
			source := h.directory.currentAgentEnrollmentImage(ctx, "sender", &sourceImage)
			earlier := earlierStartResourceWorded(capturedMessageAgent(*source.Enrollment, sourceImage), withMessageStartBase(form, base), messageStartWording())
			if err := h.messageRights.policy.Set(consent.subject, grants.ApplicationMessageStartAction, earlier, permit); err != nil {
				t.Fatal(err)
			}
			translateFixture(t, h)
			if got := startRule(h, consent.subject, consent.resource); got.Record == nil || got.Record.Rule.Permit != permit {
				t.Fatalf("%s, permit %v: carried %+v", cause, permit, got)
			}
		}
	}
}
