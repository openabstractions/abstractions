package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// connectFacts are what an app's connect question shows for a registration
// that waits for its name: the guarded title, the manifest's requests and
// purposes in the question's words, and the manifest digest the
// registration proved.
type connectFacts struct {
	title, requests, purposes, digest string
	// answered receives the id of the connect question whose keep let
	// the registration go ahead.
	answered *string
	// nameAfter is set when the registration's after-work writes the name
	// permit in the one rights edit that writes the requests the question
	// listed, under the image pin.
	nameAfter bool
}

type connectFactsKey struct{}

// withConnectFacts binds the connect question's facts to a registration's
// name check: a name nobody holds then raises the app's connect question in
// place of a separate name question.
func withConnectFacts(ctx context.Context, facts connectFacts) context.Context {
	return context.WithValue(ctx, connectFactsKey{}, facts)
}

func connectFactsOf(ctx context.Context) (connectFacts, bool) {
	facts, ok := ctx.Value(connectFactsKey{}).(connectFacts)
	return facts, ok && facts.title != "" && facts.digest != ""
}

// connectRequestKey is the request key of the one connect question for a
// program, a name and a manifest digest: later registrations join it.
func connectRequestKey(program, name, digest string) string {
	sum := sha256.Sum256([]byte(identity.NormalizeSubjectProgram(program) + "\x00" + name + "\x00" + digest))
	return "connect:" + hex.EncodeToString(sum[:16])
}

// admitConnect admits the connect question for subject registering under
// name, or joins the one already admitted for the same program, name and
// digest. It returns the question's id and whether it holds the person's or
// the operator's keep. A name another app holds admits nothing.
func (a *runtimeAsks) admitConnect(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, name string, facts connectFacts) (string, bool) {
	if a == nil || a.book == nil || a.heldByAnother(ctx, subject, grants.ApplicationReceiveAction, "app:"+name) {
		return "", false
	}
	slots := map[string]string{
		"program":  selfRegisteredSlot(subject.Program),
		"title":    facts.title,
		"name":     selfRegisteredSlot(name),
		"requests": facts.requests,
		"purposes": facts.purposes,
		"digest":   facts.digest,
	}
	var who asks.Publisher
	if publisher != nil {
		who = publisher()
	}
	via := listen.Seen{Why: "admitted by the runtime for a registration that waits for the person's answer"}
	record, outcome, err := a.book.AskApplicationFrom(a.scope, a.display, connectRequestKey(subject.Program, name, facts.digest), asks.ConnectKey, slots, via, who)
	if err != nil {
		a.report(err)
		return "", false
	}
	switch outcome {
	case "pending":
		return record.ID, false
	case "answered":
		return record.ID, asks.ConnectYes(record)
	}
	slog.Info("asks: no connect question was admitted", "app", name, "program", subject.Program, "outcome", outcome)
	return "", false
}

// awaitConnect waits for the answer to the connect question id. handled is
// false when id names another question. allowed is the person's or the
// operator's keep; Not now, an expiry, a withdrawn question or the end of
// ctx is no yes.
func (a *runtimeAsks) awaitConnect(ctx context.Context, id string) (allowed, handled bool) {
	if a == nil || a.book == nil || id == "" {
		return false, false
	}
	record, found, err := a.book.ApplicationRecord(id)
	if err != nil || !found || record.Key != asks.ConnectKey {
		return false, false
	}
	if record.Pending() {
		select {
		case <-ctx.Done():
			return false, true
		case <-a.book.Decided(id):
		}
		if record, found, err = a.book.ApplicationRecord(id); err != nil || !found {
			return false, true
		}
	}
	return asks.ConnectYes(record), true
}

// joinedConnect returns the answered connect question that let the program's
// held registration under name apply with the manifest digest, or false. The
// answer joins only while it stands: the Allow is not carried out yet or a
// saved permit still carries it, and no removal record names the app. A
// program whose path the question shortened, and an answer given for another
// image of the program, join nothing.
func (a *runtimeAsks) joinedConnect(ctx context.Context, d *applicationDirectory, program, name, digest string) (asks.Record, bool) {
	program = identity.NormalizeSubjectProgram(program)
	about := selfRegisteredSlot(program)
	if a == nil || a.book == nil || d == nil || digest == "" || about != program {
		return asks.Record{}, false
	}
	var newest asks.Record
	for _, record := range a.book.List(false) {
		if record.Key != asks.ConnectKey || !asks.ConnectYes(record) || record.Content == nil ||
			!identity.SameSubjectProgram(record.About, about) || record.Content.Slots["name"] != selfRegisteredSlot(name) || record.Content.Slots["digest"] != digest {
			continue
		}
		if newest.ID == "" || record.Answered.After(newest.Answered) {
			newest = record
		}
	}
	if newest.ID == "" {
		return asks.Record{}, false
	}
	if newest.AskerImage != nil {
		if _, image := d.questionProgramFile(ctx, name); !sameImageDigest(newest.AskerImage.Digest, image) {
			slog.Info("asks: the connect answer was given for another image of the program, so the app is asked", "app", name, "question", newest.ID)
			return asks.Record{}, false
		}
	}
	if !a.connectAnswerStands(ctx, newest.ID) || !d.answerStands(ctx, name) {
		slog.Info("asks: the connect answer no longer stands, so the app is asked", "app", name, "question", newest.ID)
		return asks.Record{}, false
	}
	return newest, true
}

// connectAnswerStands reports whether the person's Allow on connect question
// id still counts: it is not carried out yet, or a saved permit carries it.
// A carried-out Allow has done its work: its Turn on completed the app's
// enrollment, and an Allow the person undid or a Remove took counts no more.
func (a *runtimeAsks) connectAnswerStands(ctx context.Context, id string) bool {
	if a.rights == nil || a.rights.policy == nil {
		return false
	}
	applied, err := a.rights.policy.AppliedFirstUseAllowContext(ctx, id)
	if err != nil {
		return false
	}
	if !applied {
		return true
	}
	carried, err := a.rights.policy.PermitCarriesAnswer(ctx, id)
	return err == nil && carried
}

// sameImageDigest compares two sha256 image digests, with or without their
// "sha256:" prefix.
func sameImageDigest(a, b string) bool {
	clean := func(s string) string { return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "sha256:") }
	return clean(a) != "" && clean(a) == clean(b)
}

// connectFactsFor reads the connect question's facts from the manifest a
// registration of v by program proved. ok is false when the manifest does
// not read.
func (d *applicationDirectory) connectFactsFor(ctx context.Context, v wire.ApplicationDescriptor, program string, raw []byte, digest string) (connectFacts, bool) {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil || digest == "" {
		return connectFacts{}, false
	}
	shown := v
	shown.Program = program
	title := d.questionTitle(ctx, v.Name, shown, program)
	requests, purposes := selfRegisteredRequestWords(v.Name, m.Requests, title, d.applicationTitle)
	return connectFacts{title: title, requests: requests, purposes: purposes, digest: digest}, true
}

// joinConnect takes joined, the answered connect question that let the
// registration of name by program apply, as the entry's own question. The
// requests Allow grants are read again from the registered manifest; every
// one must be among those the question showed, or the entry is asked again.
// It reports whether the entry took the answer.
func (k *selfRegisteredQuestions) joinConnect(ctx context.Context, joined asks.Record, name, program, revision string) bool {
	shown := map[string]bool{}
	if joined.Content != nil {
		for _, line := range strings.Split(joined.Content.Slots["requests"], asks.SelfRegisteredSeparator) {
			if line = strings.TrimSpace(line); line != "" {
				shown[line] = true
			}
		}
	}
	list, ok := k.d.currentQuestionGrants(ctx, name, k.a.tierFacts)
	if !ok {
		return false
	}
	entry := questionGrantsEntry{App: name, Revision: revision}
	if len(list) != 0 {
		words, _ := questionGrantWords(list, joined.Content.Slots["title"])
		for _, line := range strings.Split(words, asks.SelfRegisteredSeparator) {
			if !shown[strings.TrimSpace(line)] {
				slog.Info("applications: the registered requests differ from those the connect question showed, so the app is asked again", "app", name, "question", joined.ID)
				return false
			}
		}
		raw, digest := encodeQuestionGrants(list)
		if err := k.d.storeQuestionGrants(raw, digest); err != nil {
			return false
		}
		entry.Digest = digest
		entry.FileKey, entry.Image = k.d.questionProgramFile(ctx, name)
		if entry.FileKey == "" || entry.Image == "" {
			return false
		}
	} else if len(shown) != 0 {
		return false
	}
	if !k.setQuestion(name, program, joined.ID, revision) {
		return false
	}
	if entry.Digest != "" {
		if err := k.d.changeQuestionGrants(ctx, joined.ID, func(questionGrantsEntry, bool) *questionGrantsEntry { return &entry }); err != nil {
			slog.Warn("applications: the joined connect question's list could not be recorded", "app", name, "question", joined.ID, "error", err)
			return false
		}
	}
	k.apply(joined, name, program)
	return true
}

// grantConnect carries out the person's Allow on the connect question id for
// the registration of name that applied at revision. One conditional rights
// edit writes the app's name permit and the manifest's requests the question
// listed, under the question's answer and the image pin, and Turn on
// completes the app's enrollment and connection. An app without requests
// gets the edit with its name alone. The edit writes only while the answer
// stands, the registration is at revision and the manifest has the digest
// the question showed. Until it commits the name stays unheld, and the app's
// next registration joins the same answer and runs the edit again.
func (k *selfRegisteredQuestions) grantConnect(ctx context.Context, name, revision, id string) {
	record, found, err := k.a.book.ApplicationRecord(id)
	if err != nil || !found || !asks.ConnectYes(record) || record.Key != asks.ConnectKey || record.AnsweredBy != asks.AnsweredByOperator || record.Content == nil || k.d.allowTurnOn == nil {
		slog.Info("applications: the connect answer grants nothing", "app", name, "question", id)
		return
	}
	var retained []string
	if _, err := k.a.book.WithApplicationRecordContext(ctx, id, func(_ asks.Record, _ string, ids []string) error {
		retained = append([]string(nil), ids...)
		return nil
	}); err != nil {
		slog.Warn("applications: the connect answer waits: the Book could not be read; the next registration carries it out", "app", name, "question", id, "error", err)
		return
	}
	authorize := func() error {
		current, found, err := k.a.book.ApplicationRecord(id)
		if err != nil || !found || !asks.ConnectYes(current) || current.AnsweredBy != asks.AnsweredByOperator {
			return errors.New("applications: the Allow answer is no longer recorded")
		}
		return ctx.Err()
	}
	answer := connectAnswer{id: id, retained: retained, digest: record.Content.Slots["digest"]}
	result := k.d.allowTurnOn(context.WithValue(ctx, connectAnswerKey{}, answer), name, revision, authorize)
	slog.Info("applications: the connect answer's name and requests", "app", name, "question", id, "outcome", result.Outcome.String(), "reason", result.Reason)
}
