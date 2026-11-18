package main

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/remote"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// The start permits 0.9.0 and its previews stored bound the sender's capture
// and the receiver's program, enrollment, registration and recipe into the
// resource. A start permit now names the receiver and the sentence only.
// translateStartPermits computes, from the current facts of each enrolled
// sender and each registered receiver, the resources those releases computed,
// and where the sender holds a rule there and none on the receiver's current
// resource, writes the same answer on it. A live Never allow under any
// earlier form gives a Never allow; a permit carries only under the current
// sentence; an expired rule carries nothing. The earlier rules stay. It writes
// only where the current resource holds no rule, so it keeps no marker and
// repeats safely: a pass that stops midway is finished by the next.

// startTranslationWhy is the reason a translated rule carries.
const startTranslationWhy = receiveUpgradeWhy

// formerStartProfileOf reads the start profile an earlier release stored
// for an app. Tests pair a fixture receiver with a fixture profile.
var formerStartProfileOf = startprofile.FormerOf

// chatSettingsRecipe reports whether t is a 0.9.0 recipe target of receiver
// whose woken turns ran with the chat's own settings: its stored profile is
// the earlier start profile of receiver, which woke with the chat's
// settings.
func chatSettingsRecipe(receiver string, t applicationMessageStartRequest) bool {
	if t.Integration != nil || t.Descriptor.Activation == nil {
		return false
	}
	former, ok := formerStartProfileOf(receiver)
	if !ok || !former.ChatSettingsWake {
		return false
	}
	profile, err := startprofile.Parse(t.Descriptor.Activation.Arguments)
	return err == nil && profile.Name == former.Name
}

// startTranslationSender is one enrolled sender as an earlier release
// captured it into a start permit.
type startTranslationSender struct {
	name    string
	subject rwire.Subject
	capture applications.CapturedAgentApplication
}

// translateStartPermits carries every sender's earlier start answers toward
// every registered receiver in one rights edit. A non-empty only limits the
// pass to the rules in which that app is the sender or the receiver.
func (d *applicationDirectory) translateStartPermits(ctx context.Context, r *runtimeRights, only string) error {
	if d == nil || r == nil || r.policy == nil {
		return nil
	}
	r.kept()
	carries, err := d.startCarries(ctx, r, only)
	if len(carries) > 0 {
		written, carryErr := r.policy.CarryRules(ctx, carries, rights.RuleEdit{By: r.self(), Why: startTranslationWhy}, ctx.Err)
		if len(written) > 0 {
			slog.Info("messages: earlier start answers were carried over", "rules", len(written))
		}
		err = errors.Join(err, carryErr)
	}
	return err
}

// startCarries are the carries of every enrolled and paired sender's earlier
// start answers toward every registered receiver. A Never allow under any
// earlier form carries; a permit carries only under the current sentence.
// An error means some earlier forms could not be computed; the carries
// returned are still correct for the rest.
func (d *applicationDirectory) startCarries(ctx context.Context, r *runtimeRights, only string) ([]rights.RuleCarry, error) {
	names, err := d.registeredApplicationNames(ctx)
	if err != nil {
		return nil, err
	}
	var senders []startTranslationSender
	for _, name := range names {
		var image applicationAgentImage
		view := d.currentAgentEnrollmentImage(ctx, name, &image)
		if view.Outcome == applications.OutcomeUnavailable {
			if only == "" || only == name {
				err = errors.Join(err, errors.New("messages: the enrollment of "+name+" is unavailable"))
			}
			continue
		}
		if view.Enrollment == nil || view.Enrollment.State != applications.AgentEnrollmentStateEnrolled || image.Program == "" {
			continue
		}
		capture := capturedMessageAgent(*view.Enrollment, image)
		senders = append(senders, startTranslationSender{name: name, subject: rwire.Subject{Account: d.owner, Program: image.Program}, capture: capture})
		// The sender's address, when it is no path, holds its start
		// answers too; answers saved under the path are carried as well.
		if address := heldAddress(image.Program, identity.Code{}, identity.ProofNone); strings.HasPrefix(address, identity.PackagedProgramPrefix) {
			senders = append(senders, startTranslationSender{name: name, subject: rwire.Subject{Account: d.owner, Program: address}, capture: capture})
		}
	}
	peers, peerErr := pairedStartSenders(ctx, r.messagePairing, d.owner)
	err = errors.Join(err, peerErr)
	var carries []rights.RuleCarry
	for _, receiver := range names {
		targets, targetErr := d.earlierStartTargets(ctx, receiver)
		if targetErr != nil {
			if only == "" || only == receiver || senderNamed(senders, only) {
				err = errors.Join(err, targetErr)
			}
			// A receiver whose facts did not read gets nothing this pass:
			// a plain carry would take the place a kept one needs. Its
			// earlier rules stay on disk for the next pass.
			slog.Info("messages: earlier start answers toward a receiver wait for its next read", "receiver", receiver, "error", targetErr)
			continue
		}
		if len(targets) == 0 {
			continue
		}
		to := messageStartResource(receiver)
		// A receiver woken through its kept integration declaration keeps
		// no chat-settings wake.
		keptLabel := keptWakeLabelFor(targets[0].Descriptor.Program)
		for _, t := range targets {
			if t.Integration != nil || t.Descriptor.Program == "" {
				keptLabel = ""
			}
		}
		for _, sender := range senders {
			if sender.name == receiver || only != "" && only != receiver && only != sender.name {
				continue
			}
			c := rights.RuleCarry{Subject: sender.subject, Action: grants.ApplicationMessageStartAction, To: to}
			kept := rights.RuleCarry{Subject: sender.subject, Action: grants.ApplicationMessageStartAction, To: to, Label: keptLabel}
			for _, t := range targets {
				current := earlierStartResourceWorded(sender.capture, t, messageStartWording())
				if chatSettingsRecipe(receiver, t) {
					kept.Permits = append(kept.Permits, current)
				} else {
					c.Permits = append(c.Permits, current)
				}
				c.Blocks = append(c.Blocks, current, earlierStartResourceWorded(sender.capture, t, messageStartPreviousWording()), earlierStartLegacyResource(sender.capture, t))
			}
			carries = append(carries, c)
			if len(kept.Permits) > 0 {
				carries = append(carries, kept)
			}
		}
		if only != "" && only != receiver {
			continue
		}
		for _, peer := range peers {
			to := messagePairedStartResource(peer.key, peer.generation, receiver)
			c := rights.RuleCarry{Subject: peer.subject, Action: grants.ApplicationMessageStartAction, To: to}
			kept := rights.RuleCarry{Subject: peer.subject, Action: grants.ApplicationMessageStartAction, To: to, Label: keptLabel}
			for _, t := range targets {
				earlier := earlierPairedStartResource(peer.key, peer.generation, t)
				if chatSettingsRecipe(receiver, t) {
					kept.Permits = append(kept.Permits, earlier)
				} else {
					c.Permits = append(c.Permits, earlier)
				}
				c.Blocks = append(c.Blocks, earlier)
			}
			carries = append(carries, c)
			if len(kept.Permits) > 0 {
				carries = append(carries, kept)
			}
		}
	}
	return carries, err
}

// pairedStartSender is one active paired PC as a start permit names it.
type pairedStartSender struct {
	subject         rwire.Subject
	key, generation string
}

// pairedStartSenders lists the active paired PCs.
func pairedStartSenders(ctx context.Context, s *runtimePairingState, account string) ([]pairedStartSender, error) {
	if s == nil {
		return nil, nil
	}
	_, peers, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var out []pairedStartSender
	for key, p := range peers {
		if p.State != "active" {
			continue
		}
		out = append(out, pairedStartSender{subject: rwire.Subject{Account: account, Program: remote.SubjectPrefix + key}, key: key, generation: hex.EncodeToString(p.Transcript[:])})
	}
	return out, nil
}

// earlierStartTargets are the receiver's start targets as an earlier release
// bound them: its kept wake declaration's and its stored recipe's. The
// recipe form is computed from the registered recipe alone, so approval,
// held programs and folders do not decide whether it is carried.
func (d *applicationDirectory) earlierStartTargets(ctx context.Context, receiver string) ([]applicationMessageStartRequest, error) {
	base, wake, integration, err := d.messageStartBase(ctx, receiver)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A receiver that is not eligible gives no earlier form now or
		// later. Every other error may clear, and holds the pass.
		if errors.Is(err, errMessageStartIneligible) {
			return nil, nil
		}
		return nil, err
	}
	var targets []applicationMessageStartRequest
	if integration {
		t, err := d.integrationWakeStart(receiver, wake)
		if err != nil {
			return nil, err
		}
		targets = append(targets, withMessageStartBase(t, base))
	}
	form, err := d.earlierRecipeForm(ctx, base.Descriptor)
	switch {
	case ctx.Err() != nil:
		return targets, ctx.Err()
	case err == nil:
		targets = append(targets, withMessageStartBase(form, base))
	case startFormsAbsent(err):
		// A recipe that is missing or never parses gives no earlier form
		// now or later; the receiver's other target still carries.
		if !errors.Is(err, errMessageStartIneligible) {
			slog.Info("messages: an earlier recipe form of a start permit cannot be computed", "receiver", receiver, "error", err)
		}
	default:
		return targets, err
	}
	return targets, nil
}

// earlierRecipeForm is a recipe's start target as earlier releases computed
// it, without the approval a start needs.
func (d *applicationDirectory) earlierRecipeForm(ctx context.Context, descriptor facade.ApplicationDescriptor) (applicationMessageStartRequest, error) {
	switch {
	case d.messageStartForm != nil:
		return d.messageStartForm(ctx, descriptor)
	case d.messageStartProfile != nil:
		return d.messageStartProfile(ctx, descriptor)
	}
	return applicationMessageStartRequest{}, errMessageStartIneligible
}

// startPermitFamily is the family a person's edit of a start permit covers:
// every start resource naming the same receiver, in every form a release
// stored it.
func startPermitFamily(action, resource string) string {
	if action != grants.ApplicationMessageStartAction {
		return ""
	}
	receiver, ok := grants.MessageStartResource(resource)
	if !ok {
		return ""
	}
	return messageStartFamily(receiver)
}

// errMessageStartEnrollmentUnavailable is a receiver's enrollment that
// cannot be read now.
var errMessageStartEnrollmentUnavailable = errors.New("message start: enrollment unavailable")

// startFormsAbsent reports whether err says a receiver has no earlier start
// form, now or on any later read.
func startFormsAbsent(err error) bool {
	return errors.Is(err, errMessageStartIneligible) || errors.Is(err, errMessageStartRecipeCannotStart)
}

// senderNamed reports whether name is one of the enrolled senders.
func senderNamed(senders []startTranslationSender, name string) bool {
	for _, s := range senders {
		if s.name == name {
			return true
		}
	}
	return false
}
