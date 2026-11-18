package main

import (
	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Agent records live in the existing self-registered metadata. Older writers
// that decode/rewrite only their known fields drop Kind/Agent, revoking class.
// Generic pending registrations keep their original empty kind and wire shape.
type applicationAgentMark struct {
	Account            string                           `json:"account"`
	EnrollmentIdentity string                           `json:"enrollment_identity,omitempty"`
	Binding            string                           `json:"binding"`
	State              string                           `json:"state"`
	AnsweredBy         string                           `json:"answered_by,omitempty"`
	AnsweredMs         int64                            `json:"answered_ms,omitempty"`
	BaseRevision       string                           `json:"base_revision,omitempty"`
	Activation         *applicationActivationTransition `json:"activation,omitempty"`
	Update             *applicationAgentUpdate          `json:"update,omitempty"`
	UpdateHistory      []*applicationAgentUpdate        `json:"update_history,omitempty"`
	UpdateProof        string                           `json:"update_proof,omitempty"`
	UpdateReservation  string                           `json:"update_reservation,omitempty"`
	ReleasePending     *agentNativeRelease              `json:"release_pending,omitempty"`
	KeptRelease        *agentKeptRelease                `json:"kept_release,omitempty"`
	// CompanionPending and Companions are kept byte for byte as earlier
	// releases wrote them, so their marks stay readable; only the members
	// still served are acted on.
	CompanionPending json.RawMessage `json:"companion_pending,omitempty"`
	Companions       json.RawMessage `json:"companions,omitempty"`
	// MovedKey is the file key of the image this application ran before its
	// latest committed update: the image the person kept. A helper still
	// running it after Setup moved it aside may read this application's
	// enrollment (CONNECTOR-HANDOVER-AUTH). The next commit replaces it; a
	// Keep, revoke or removal writes a mark without it.
	MovedKey string `json:"moved_key,omitempty"`
	// MovedHash is the SHA-256 of the image MovedKey names, where the
	// enrollment recorded one.
	MovedHash string `json:"moved_hash,omitempty"`
	// Signer is the Apple-anchored team and signing identifier of the
	// enrolled image, where the platform reads one, and MovedSigner the
	// signer of the image MovedKey names.
	Signer      *helperSigner `json:"signer,omitempty"`
	MovedSigner *helperSigner `json:"moved_signer,omitempty"`
	// ImageHash is the SHA-256 of the enrolled image's bytes, recorded where
	// the platform proves no code signature for it: macOS and Linux, and an
	// unsigned image on Windows. An
	// in-place write keeps the file key; admission compares these bytes
	// whenever the image's stamp changes (p-1 ruling, 2026-12-05).
	ImageHash string `json:"image_hash,omitempty"`
	// Basis names the person's act the enrollment rests on. Absent is
	// agentBasisQuestion.
	Basis string `json:"basis,omitempty"`
	// TurnedOnBy is the Panel program whose Turn on a turn_on enrollment
	// rests on.
	TurnedOnBy string `json:"turned_on_by,omitempty"`
	// TurnedOnRevision is the registration revision a turn_on enrollment
	// turned on. A mark whose revision has moved on rests on no Turn on.
	TurnedOnRevision string `json:"turned_on_revision,omitempty"`
	// Install is the install id of connect.json an install enrollment rests
	// on.
	Install string `json:"install,omitempty"`
}

// The acts an enrollment rests on. A mark whose basis is none of these is
// refused.
const (
	agentBasisQuestion = "question"
	agentBasisTurnOn   = "turn_on"
	agentBasisInstall  = "install"
)

// basis is the mark's basis, absent read as a question.
func (a *applicationAgentMark) basis() string {
	if a == nil || a.Basis == "" {
		return agentBasisQuestion
	}
	return a.Basis
}

// agentBasisKnown reports whether basis is one this runtime checks.
func agentBasisKnown(basis string) bool {
	return basis == agentBasisQuestion || basis == agentBasisTurnOn || basis == agentBasisInstall
}

// agentEvidence reports whether the act m's enrollment rests on still
// holds: for a question, the person's answered Asks record it names. err is
// a failure to read the evidence.
func (d *applicationDirectory) agentEvidence(m selfMark) (bool, error) {
	if m.Agent == nil {
		return false, nil
	}
	switch m.Agent.basis() {
	case agentBasisQuestion:
		if d.agentQuestions == nil || m.Question == "" {
			return false, nil
		}
		record, found, err := d.agentQuestions.a.book.ApplicationRecord(m.Question)
		if err != nil {
			return false, err
		}
		if !found {
			logEvidenceMissing(m.Program, m.Question)
		}
		return found && record.ID == m.Question && agentPersonAnswer(m, record), nil
	case agentBasisTurnOn:
		// The Panel was proven when the mark was written; an update or a
		// reinstall of the Panel leaves the mark valid.
		return m.Question == "" && m.Agent.AnsweredMs > 0 && m.Agent.TurnedOnBy != "" && m.Agent.turnedOnCurrent(m.RegistrationRevision), nil
	case agentBasisInstall:
		return m.Question == "" && m.Agent.AnsweredMs > 0 && installEvidence(m.Program, m.Agent.Install, m.Agent.Account), nil
	}
	return false, nil
}

// evidenceMissingLogged holds the app and question pairs whose missing
// evidence record is already a warning in this runtime.
var evidenceMissingLogged sync.Map

// logEvidenceMissing writes one warning per app and question id whose
// enrollment names an Asks record the Book does not hold.
func logEvidenceMissing(application, question string) {
	if _, seen := evidenceMissingLogged.LoadOrStore(application+"\x00"+question, struct{}{}); seen {
		return
	}
	slog.Warn("applications: an enrolled app's answer is not in the Book", "app", application, "question", question)
}

// turnedOnCurrent reports whether a turn_on enrollment turned on revision,
// the mark's current registration revision.
func (a *applicationAgentMark) turnedOnCurrent(revision string) bool {
	return a != nil && a.TurnedOnRevision != "" && a.TurnedOnRevision == revision
}

// agentAct is the person's act an enrollment write records in place of a
// question: Turn on by the Panel program by, or the install install. turnOn
// is the Turn on's decision about the app's held enrollment place.
type agentAct struct {
	basis, by, install string
	turnOn             *placeTurnOn
}

// agentActOf is the act request's write records, read from ctx and checked
// at the write: the Panel program for Turn on, connect.json for an install.
// An empty basis asks the question.
func (d *applicationDirectory) agentActOf(ctx context.Context, request applications.AgentEnrollmentRequest, image applicationAgentImage) agentAct {
	if !request.Enabled {
		return agentAct{}
	}
	if press, _ := ctx.Value(agentTurnOnKey{}).(agentTurnOnPress); press.by != "" && d.operator != nil && d.operator(press.by) {
		return agentAct{basis: agentBasisTurnOn, by: press.by, turnOn: &press.place}
	}
	if act, ok := ctx.Value(agentInstallKey{}).(agentInstallAct); ok && act.application == request.Application && installEvidence(image.Program, act.install, d.owner) {
		return agentAct{basis: agentBasisInstall, install: act.install}
	}
	return agentAct{}
}

// agentTurnOnKey marks a context whose enrollment is Turn on's own write:
// the Panel's press is the person's yes, and no question is asked.
type agentTurnOnKey struct{}

// appsTurningOn holds the apps whose Turn on runs now. Each app's entry
// counts its presses and closes done when the last one ends.
type appsTurningOn struct {
	mu   sync.Mutex
	apps map[string]*turnOnPresses
}

type turnOnPresses struct {
	n, waiting int
	done       chan struct{}
}

// begin records a Turn on of app until the returned func runs.
func (t *appsTurningOn) begin(app string) func() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.apps == nil {
		t.apps = map[string]*turnOnPresses{}
	}
	p := t.apps[app]
	if p == nil {
		p = &turnOnPresses{done: make(chan struct{})}
		t.apps[app] = p
	}
	p.n++
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if p.n--; p.n == 0 {
			delete(t.apps, app)
			close(p.done)
		}
	}
}

// wait returns true once no Turn on of app runs, or false when ctx ends
// first. The app's entry counts its waiting callers.
func (t *appsTurningOn) wait(ctx context.Context, app string) bool {
	for {
		t.mu.Lock()
		p := t.apps[app]
		if p != nil {
			p.waiting++
		}
		t.mu.Unlock()
		if p == nil {
			return ctx.Err() == nil
		}
		select {
		case <-p.done:
		case <-ctx.Done():
		}
		t.mu.Lock()
		p.waiting--
		t.mu.Unlock()
		if ctx.Err() != nil {
			return false
		}
	}
}

// enrollmentAsks reports whether an enrollment under ctx is one the person
// would be asked about: neither Turn on's own write nor an install's.
func enrollmentAsks(ctx context.Context, request applications.AgentEnrollmentRequest) bool {
	_, turnOn := ctx.Value(agentTurnOnKey{}).(agentTurnOnPress)
	_, install := ctx.Value(agentInstallKey{}).(agentInstallAct)
	return request.Enabled && !turnOn && !install
}

// agentTurnOnPress is the Panel program that pressed Turn on and the press's
// decision about the app's held enrollment place.
type agentTurnOnPress struct {
	by    string
	place placeTurnOn
}

// enrollByTurnOn enrolls application's agent for the Panel subject s whose
// Turn on press passed authorize, with the turn_on basis. place is the
// press's decision, read before it moved any pin.
func (d *applicationDirectory) enrollByTurnOn(ctx context.Context, s rights.Subject, application, revision string, place placeTurnOn, authorize func() error) applications.AgentEnrollmentResult {
	return d.setAgentEnrollmentChecked(context.WithValue(ctx, agentTurnOnKey{}, agentTurnOnPress{by: s.Program, place: place}), s, applications.AgentEnrollmentRequest{Application: application, ExpectedRevision: revision, Enabled: true}, authorize)

}

// agentImageHashKept reports whether an enrollment that follows a new image
// records that image's hash: always where bytes are checked, and where the
// enrollment already recorded one, as an unsigned Windows enrollment does.
func agentImageHashKept(recorded string) bool {
	return applicationAgentBytesChecked || recorded != ""
}

// agentEnrolledAtImage reports whether application's mark enrolls image:
// the same file key and the bytes or publisher the enrollment proves.
func (d *applicationDirectory) agentEnrolledAtImage(ctx context.Context, application string, image applicationAgentImage) bool {
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	m, ok := d.unconfirmed[application]
	return ok && m.Kind == "agent" && m.Agent != nil && m.Agent.State == "enrolled" && m.ProgramKey == image.Key && agentImageBytesMatch(m, image)
}

// agentImageBytesMatch reports whether image carries the bytes m enrolled.
// The native reader always hashes on systems that check bytes, so an older
// enrollment without a recorded hash no longer matches and is enrolled again.
func agentImageBytesMatch(m selfMark, image applicationAgentImage) bool {
	if !applicationAgentBytesChecked {
		return agentImagePublisherMatch(m, image)
	}
	return m.Agent != nil && m.Agent.ImageHash == image.Hash
}

// agentImagePublisherMatch reports whether image, at the file key m
// enrolled, still carries what m enrolled where the platform proves the
// code signature. A signed enrollment needs the same publisher: another
// publisher's bytes written in place, or bytes without the signature, do
// not match. An image whose signature's revocation cannot be answered now
// matches when its signer is the enrolled publisher, and asks nothing of the
// person; any other unread verdict does not match. An unsigned enrollment
// that recorded its bytes needs the same bytes.
func agentImagePublisherMatch(m selfMark, image applicationAgentImage) bool {
	if m.Agent == nil {
		return false
	}
	if image.publisherNotRead {
		return image.revocationNotRead && m.Trusted && m.Publisher != "" && image.unreadSubject == m.Publisher
	}
	if m.Trusted && m.Publisher != "" {
		return image.Publisher.Trusted && image.Publisher.Subject == m.Publisher
	}
	if image.Publisher.Trusted {
		return false
	}
	return m.Agent.ImageHash == "" || m.Agent.ImageHash == image.Hash
}

// agentEnrollmentIdentity is stable across an accepted connection update.
// Existing enrollments already have a unique revision to seed the identity.
func (m selfMark) agentEnrollmentIdentity() string {
	if m.Agent == nil || m.Agent.State != "enrolled" {
		return ""
	}
	if m.Agent.EnrollmentIdentity != "" {
		return m.Agent.EnrollmentIdentity
	}
	return m.RegistrationRevision
}

// agentEnrollmentKeptMs is when the person first kept this enrollment: the
// earliest answer recorded for it. An accepted update carries the original
// Keep in KeptRelease and may set AnsweredMs to the later update answer.
// It is 0 when the mark holds no enrollment.
func (m selfMark) agentEnrollmentKeptMs() int64 {
	if m.agentEnrollmentIdentity() == "" {
		return 0
	}
	kept := m.Agent.AnsweredMs
	if r := m.Agent.KeptRelease; r != nil && r.AnsweredMs > 0 && (kept <= 0 || r.AnsweredMs < kept) {
		kept = r.AnsweredMs
	}
	return max(kept, 0)
}

var errApplicationAgentSharedGateway = errors.New("agent enrollment: shared gateway cannot enroll")

// errAgentImageFollowing answers a helper whose app's place holds a new file
// the enrollment has neither followed nor declined yet. It grants nothing.
var errAgentImageFollowing = errors.New("agent enrollment: the app's enrollment has not yet followed the file at its place")

// agentReinstalled answers an admission inside the native inbox pass whose
// install enrollment no longer matches connect.json: the app's discovery
// decides it after the pass.
type agentReinstalled struct{ application string }

func (r agentReinstalled) Error() string {
	return "agent enrollment: " + r.application + " was reinstalled; its discovery runs after the inbox pass"
}

func decodeApplicationSelfMarks(b []byte, target *map[string]selfMark) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("applications: trailing self metadata")
	}
	if *target == nil || len(*target) > 64 {
		return errors.New("applications: self metadata capacity")
	}
	for name, m := range *target {
		normalizeAgentCompanions(m.Agent)
		if !providerName.MatchString(name) || !m.valid() {
			return errors.New("applications: invalid self metadata")
		}
		if m.Agent != nil && m.Agent.Activation != nil && m.Agent.Activation.Before.Name != name {
			return errors.New("applications: activation marker name")
		}
	}
	return nil
}

func (m selfMark) genericPending() bool { return m.Kind == "" && m.Agent == nil }
func (m selfMark) pendingOwnership() bool {
	return m.genericPending() || m.Kind == "agent" && m.Agent != nil && m.Agent.State == "pending"
}

func (m selfMark) validAgent() bool {
	a := m.Agent
	if a == nil || !oasetup.AgentHex(m.RegistrationRevision, 24) || !oasetup.AgentHex(a.Binding, 32) ||
		!identity.ValidSubjectProgram(m.Program) || m.ProgramKey == "" || len(m.ProgramKey) > 1024 || !utf8.ValidString(m.ProgramKey) ||
		a.Account == "" || len(a.Account) > 4096 || !utf8.ValidString(a.Account) || len(a.BaseRevision) > 256 || !utf8.ValidString(a.BaseRevision) || m.UnboundQuestion != "" ||
		len(m.Question) > 1024 || !utf8.ValidString(m.Question) {
		return false
	}
	if a.EnrollmentIdentity != "" && (!oasetup.AgentHex(a.EnrollmentIdentity, 24) || a.State != "enrolled") {
		return false
	}

	if len(a.MovedKey) > 1024 || !utf8.ValidString(a.MovedKey) || a.MovedKey != "" && a.State != "enrolled" {
		return false
	}
	if a.UpdateProof != "" && !oasetup.AgentHex(a.UpdateProof, 24) || a.UpdateReservation != "" && !oasetup.AgentHex(a.UpdateReservation, 24) || a.Update != nil && !a.Update.valid() {
		return false
	}
	if len(a.UpdateHistory) > agentUpdateHistoryLimit {
		return false
	}
	for _, u := range a.UpdateHistory {
		if u == nil || !u.Committed || !u.valid() {
			return false
		}
	}
	if a.ReleasePending != nil && !a.ReleasePending.valid() || a.KeptRelease != nil && !a.KeptRelease.validFor(a.basis()) {
		return false
	}
	if len(a.CompanionPending) > 0 && !companionDeclarationBounded(a.CompanionPending) || len(a.Companions) > 0 && !companionDeclarationBounded(a.Companions) {
		return false
	}
	if a.Activation != nil && (!a.Activation.valid(m.Program) || m.Removing || a.State != "enrolled" || a.Binding != activationDescriptorBinding(a.Activation.Before)) {
		return false
	}
	if m.Removing {
		validState := (a.State == "none" || a.State == "pending") && a.AnsweredBy == "" && a.AnsweredMs == 0 || a.State == "enrolled" && a.AnsweredBy == asks.AnsweredByOperator && a.AnsweredMs > 0
		return validState && strings.HasPrefix(m.Question, messageRemovalQuestion) && oasetup.AgentHex(m.RemovalRevision, 32)
	}
	if m.RemovalRevision != "" {
		return false
	}
	for _, v := range []string{m.Publisher, m.Description, m.OriginalName} {
		if len(v) > 1024 || !utf8.ValidString(v) {
			return false
		}
	}
	if !agentBasisKnown(a.basis()) {
		return false
	}
	switch a.State {
	case "none":
		return m.Question == "" && a.AnsweredBy == "" && a.AnsweredMs == 0
	case "pending":
		return a.AnsweredBy == "" && a.AnsweredMs == 0
	case "enrolled":
		if a.basis() == agentBasisTurnOn {
			return m.Question == "" && a.AnsweredBy == "" && a.AnsweredMs > 0 && a.TurnedOnBy != "" && a.TurnedOnRevision != "" && a.Install == ""
		}
		if a.basis() == agentBasisInstall {
			return m.Question == "" && a.AnsweredBy == "" && a.AnsweredMs > 0 && a.Install != "" && len(a.Install) <= 256 && utf8.ValidString(a.Install) && a.TurnedOnBy == "" && a.TurnedOnRevision == ""
		}
		return m.Question != "" && a.AnsweredBy == asks.AnsweredByOperator && a.AnsweredMs > 0 && a.TurnedOnBy == "" && a.TurnedOnRevision == "" && a.Install == ""
	}
	return false
}

// entry is captured under descriptors CAS. No program or signature I/O occurs
// here; @3 decoding uses retained provenance only. A legacy entry is supported
// directly and is never promoted to a signed-manifest server registration.
func (d *applicationDirectory) agentEntryLocked(legacy map[string]wire.ApplicationDescriptor, name string) (wire.ApplicationDescriptor, string, bool) {
	v, ok := legacy[name]
	revision := ""
	if d.v3 != nil {
		if e, found := d.v3.entries[name]; found && e.servesApplication(name) {
			f := d.v3.files[name]
			decoded, _, err := d.v3.decode(f.Raw, f.Source.Program, nil)
			if err != nil {
				return wire.ApplicationDescriptor{}, "", false
			}
			v, ok, revision = decoded, true, e.Revision
		}
	}
	if !ok {
		return v, "", false
	}
	b, err := json.Marshal(struct {
		Descriptor wire.ApplicationDescriptor
		Revision   string
	}{v, revision})
	if err != nil {
		return v, "", false
	}
	return v, applicationV3Hash(b), true
}

func agentEnrollmentResult(out applications.Outcome, reason string) applications.AgentEnrollmentResult {
	return applications.AgentEnrollmentResult{Outcome: out, Reason: reason}
}

func (d *applicationDirectory) agentOperator(ctx context.Context, s rights.Subject) wire.ApplicationOutcome {
	out, _ := d.agentOperatorWhy(ctx, s)
	return out
}

// agentOperatorWhy is agentOperator with the reason a refusal carries back
// to the caller: "account" (another account), "operator_program" (the
// program is not this account's operator) or "rights" (the rules refused
// application.manage on the account).
func (d *applicationDirectory) agentOperatorWhy(ctx context.Context, s rights.Subject) (wire.ApplicationOutcome, string) {
	if s.Account != d.owner {
		return wire.ApplicationOutcomeForbidden, "account"
	}
	if act, ok := ctx.Value(agentInstallKey{}).(agentInstallAct); ok && s.Program == "" && act.install != "" {
		// The runtime's own discovery pass writes an install enrollment;
		// the write itself checks connect.json again.
		return wire.ApplicationOutcomeApplied, ""
	}
	if d.operator == nil || !d.operator(s.Program) {
		return wire.ApplicationOutcomeForbidden, "operator_program"
	}
	out := d.authorized(ctx, s, ActionApplicationManage, "account")
	if out != wire.ApplicationOutcomeApplied {
		return out, "rights"
	}
	return out, ""
}

// enrollmentImageContinues asks the rights owner's AppContinues when the
// image at an enrolled app's place changed key. An answer Rights could not
// give now is its error.
func (d *applicationDirectory) enrollmentImageContinues(ctx context.Context, name string, m selfMark, image applicationAgentImage) (bool, error) {
	if m.Agent == nil || m.Agent.Account != d.owner || m.Agent.Binding != image.Binding || !oasetup.SamePrograms(m.Program, image.Program) {
		return false, nil
	}
	return d.appImageContinues(ctx, name, m.Program, image.Key, image.Hash)
}

// appImageFollows is appImageContinues for an update the runtime carries:
// Rights also moves the app's image pin to the accepted image.
func (d *applicationDirectory) appImageFollows(ctx context.Context, name, program, key, hash string) (bool, error) {
	subject := rights.Subject{Account: d.owner, Program: program}
	if d.imageContinues != nil {
		return d.imageContinues(ctx, subject, name, key, hash)
	}
	if d.connectRules == nil || d.connectRules.policy == nil {
		return false, nil
	}
	return d.connectRules.policy.FollowProgramImage(ctx, subject, name, key, hash)
}

// programPinImage is the image Rights has pinned at program, "" for none.
func (d *applicationDirectory) programPinImage(ctx context.Context, program string) (string, error) {
	if d.connectRules == nil || d.connectRules.policy == nil {
		return "", nil
	}
	return d.connectRules.policy.ProgramPinImage(ctx, rights.Subject{Account: d.owner, Program: program})
}

// changeWaits reports whether program changed since the person allowed it
// and the new version waits for the person's yes: a changed-program question
// about it is open or answered Not now, and the pin is on an earlier image.
func (d *applicationDirectory) changeWaits(ctx context.Context, program string) bool {
	if d.connectRules == nil || d.connectRules.changedProgramWaiting == nil || program == "" {
		return false
	}
	images := d.connectRules.changedProgramWaiting(program)
	if len(images) == 0 {
		return false
	}
	pinned, err := d.programPinImage(ctx, program)
	if err != nil {
		slog.Warn("applications: the pin did not read for the Apps page", "program", program, "error", err)
		return false
	}
	for _, image := range images {
		if strings.EqualFold(image, pinned) {
			return false
		}
	}
	return pinned != ""
}

// turnOnPlaceDecision is a Turn on press's decision about name's held
// enrollment place, read before the press moves any pin: Rights accepts the
// image registered for name as the app the person approved, or the press
// applies the Allow of a changed-program question that stands for it.
func (d *applicationDirectory) turnOnPlaceDecision(ctx context.Context, name string) placeTurnOn {
	if !d.registeredName(name) {
		return placeTurnOn{why: "the app was not registered at the press"}
	}
	image, err := d.currentAgentImage(ctx, name)
	if err != nil {
		return placeTurnOn{why: "the app's image could not be read"}
	}
	continues, err := d.appImageContinues(ctx, name, image.Program, image.Key, image.Hash)
	if err == nil && continues {
		return placeTurnOn{image: true}
	}
	if d.connectRules != nil && d.connectRules.changedProgramStands != nil && d.connectRules.changedProgramStands(image.Program, image.Hash) {
		return placeTurnOn{image: true}
	}
	if err != nil {
		return placeTurnOn{why: "Rights could not check the app's image"}
	}
	return placeTurnOn{why: "Rights does not accept the image as the app that was turned off"}
}

// appImageContinues reports whether Rights accepts the image now at program as

// the app the person approved under name.
func (d *applicationDirectory) appImageContinues(ctx context.Context, name, program, key, hash string) (bool, error) {
	subject := rights.Subject{Account: d.owner, Program: program}
	if d.imageContinues != nil {
		return d.imageContinues(ctx, subject, name, key, hash)
	}
	if d.connectRules == nil || d.connectRules.policy == nil {
		return false, nil
	}
	return d.connectRules.policy.ProgramImageContinues(ctx, subject, name, key, hash)
}

func agentEnrollmentView(name, program, binding, account string, m selfMark) applications.AgentEnrollment {
	v := applications.AgentEnrollment{Application: name, Program: program, State: applications.AgentEnrollmentStateNone}
	if m.Kind != "agent" || m.Agent == nil || m.Removing || m.Agent.Activation != nil {
		return v
	}
	v.Revision = m.RegistrationRevision
	if m.Agent.Binding != binding || m.Agent.Account != account || m.Program != program {
		return v
	}
	switch m.Agent.State {
	case "pending":
		v.State = applications.AgentEnrollmentStatePending
	case "enrolled":
		v.State = applications.AgentEnrollmentStateEnrolled
	}
	return v
}

func (d *applicationDirectory) readAgentEnrollment(ctx context.Context, s rights.Subject, name string) applications.AgentEnrollmentResult {
	if !providerName.MatchString(name) {
		return agentEnrollmentResult(applications.OutcomeInvalid, "application")
	}
	if s.Account != d.owner {
		return agentEnrollmentResult(applications.OutcomeForbidden, "")
	}
	operator := d.agentOperator(ctx, s) == wire.ApplicationOutcomeApplied
	d.applyDecidedAgentAnswer(ctx, name)
	result := d.currentAgentEnrollment(ctx, name)
	if operator && d.agentOperator(ctx, s) == wire.ApplicationOutcomeApplied {
		return result
	}
	if result.Enrollment != nil && identity.ValidSubjectProgram(s.Program) && oasetup.SamePrograms(s.Program, result.Enrollment.Program) {
		return result
	}
	if out := d.authorized(ctx, s, ActionApplicationRead, "app:"+name); out != wire.ApplicationOutcomeApplied {
		parsed, _ := applications.ParseOutcome(out.String())
		return agentEnrollmentResult(parsed, "rights")
	}
	if result.Enrollment != nil {
		view := *result.Enrollment
		view.Program = ""
		result.Enrollment = &view
	}
	return result
}

// currentAgentEnrollment is receiving composition's private class read. It
// reuses the same registered image and actual person-answer validation while
// readAgentEnrollment owns the public operation's native caller admission.
// Call without holding directory, registration or message-store locks.
func (d *applicationDirectory) currentAgentEnrollment(ctx context.Context, name string) applications.AgentEnrollmentResult {
	return d.currentAgentEnrollmentImage(ctx, name, nil)
}

// capture exposes the image owner's already-validated canonical Program/Key to
// private receiving composition. It performs no consumer normalization and
// grants no authority beyond the unchanged enrollment/image/person checks.
// The image check reuses admission's verification while the program file's
// stamp is unchanged (admittedAgentImage).
func (d *applicationDirectory) currentAgentEnrollmentImage(ctx context.Context, name string, capture *applicationAgentImage) applications.AgentEnrollmentResult {
	return d.currentAgentEnrollmentChecked(ctx, name, capture, d.admittedAgentImage)
}

// currentAgentEnrollmentVerified is currentAgentEnrollmentImage with a full
// image verification. A message permission request and its Allow capture
// their parties with it, as enrollment writes capture the image.
func (d *applicationDirectory) currentAgentEnrollmentVerified(ctx context.Context, name string, capture *applicationAgentImage) applications.AgentEnrollmentResult {
	return d.currentAgentEnrollmentChecked(ctx, name, capture, d.verifyAgentImage)
}

func (d *applicationDirectory) currentAgentEnrollmentChecked(ctx context.Context, name string, capture *applicationAgentImage, check func(context.Context, string, string) (applicationAgentImage, error)) applications.AgentEnrollmentResult {
	if capture != nil {
		*capture = applicationAgentImage{}
	}
	if !providerName.MatchString(name) {
		return agentEnrollmentResult(applications.OutcomeInvalid, "application")
	}
	timing := partyTimingFrom(ctx)
	lockStart := time.Now()
	locked := d.lock(ctx)
	timing.add(partyStageLockWait, lockStart)
	if !locked {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "")
	}
	out := agentEnrollmentResult(applications.OutcomeUnknown, "")
	expectedKey := ""
	registrationBinding := ""
	var captured applicationAgentImage
	var expectedMark selfMark
	var registered map[string]bool
	var err error
	func() {
		defer d.unlock()
		err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			v, binding, ok := d.agentEntryLocked(legacy, name)
			if !ok {
				return nil
			}
			marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			d.unconfirmed, d.selfBase = marks, base
			m := marks[name]
			expectedMark = m
			if d.chatKeepCarryDue(name, v.Program, m.agentEnrollmentIdentity()) {
				registered = d.registeredProgramsLocked(legacy)
			}
			expectedKey = m.ProgramKey
			registrationBinding = binding
			view := agentEnrollmentView(name, v.Program, binding, d.owner, m)
			out = agentEnrollmentResult(applications.OutcomePage, "")
			out.Enrollment = &view
			return nil
		})
	}()
	if err != nil {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "state")
	}
	if out.Enrollment != nil && out.Enrollment.State != applications.AgentEnrollmentStateNone {
		// Check the image of the same registration that supplied the enrollment.
		// A second directory read can pair it with a newer registration. A
		// replaced or rewritten program file is verified again before this
		// read trusts it.
		imageStart := time.Now()
		image, err := check(ctx, out.Enrollment.Program, registrationBinding)
		timing.add(partyStageImage, imageStart)
		if err != nil {
			if errors.Is(err, errApplicationAgentSharedGateway) {
				out.Enrollment.State = applications.AgentEnrollmentStateNone
				return out
			}
			slog.Warn("agent enrollment: the enrolled helper's image could not be verified", "application", name, "program", out.Enrollment.Program, "error", err)
			return agentEnrollmentResult(applications.OutcomeUnavailable, "native_identity")
		}
		if image.Key != expectedKey {
			continues := false
			if out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
				var err error
				if continues, err = d.enrollmentImageContinues(ctx, name, expectedMark, image); err != nil {
					slog.Warn("agent enrollment: the enrolled helper's changed image could not be checked now", "application", name, "program", out.Enrollment.Program, "error", err)
					return agentEnrollmentResult(applications.OutcomeUnavailable, "rights")
				}
			}
			if !continues {
				out.Enrollment.State = applications.AgentEnrollmentStateNone
			}
		} else if out.Enrollment.State == applications.AgentEnrollmentStateEnrolled && !agentImageBytesMatch(expectedMark, image) {
			out.Enrollment.State = applications.AgentEnrollmentStateNone
		}
		// A protected name's helper binds only while its image is trusted.
		if out.Enrollment.State != applications.AgentEnrollmentStateNone {
			if err := d.enrolledProtectedNameBinds(ctx, name, image, expectedMark); errors.Is(err, errStoredNameUntrusted) {
				out.Enrollment.State = applications.AgentEnrollmentStateNone
			} else if err != nil {
				return agentEnrollmentResult(applications.OutcomeUnavailable, err.Error())
			}
		}
		captured = image
	}
	if out.Enrollment != nil && out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		if d.agentQuestions == nil {
			return agentEnrollmentResult(applications.OutcomeUnavailable, "person_answer")
		}
		held, err := d.agentEvidence(expectedMark)
		if err != nil {
			return agentEnrollmentResult(applications.OutcomeUnavailable, "person_answer")
		}
		if !held {
			out.Enrollment.State = applications.AgentEnrollmentStateNone
		}
	}
	if d.chatKeepNote != nil && out.Enrollment != nil && out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		d.chatKeepNote(d.owner, out.Enrollment.Program, expectedMark.agentEnrollmentIdentity())
	}
	if registered != nil && out.Enrollment != nil && out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		if err := d.carryKeptChats(ctx, name, out.Enrollment.Program, expectedMark.agentEnrollmentIdentity(), registered); err != nil {
			return agentEnrollmentResult(applications.OutcomeUnavailable, "chats")
		}
	}
	if capture != nil && out.Enrollment != nil && out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		captured.enrollmentIdentity, captured.enrollmentKeptMs = expectedMark.agentEnrollmentIdentity(), expectedMark.agentEnrollmentKeptMs()
		*capture = captured
	}
	return out
}

// setAgentEnrollmentAtImage is the inert storage seam. The native caller must
// independently capture the current registered image and its identity first.
func (d *applicationDirectory) setAgentEnrollmentAtImage(ctx context.Context, s rights.Subject, request applications.AgentEnrollmentRequest, image applicationAgentImage) applications.AgentEnrollmentResult {
	if !providerName.MatchString(request.Application) {
		return agentEnrollmentResult(applications.OutcomeInvalid, "application")
	}
	if out := d.agentOperator(ctx, s); out != wire.ApplicationOutcomeApplied {
		parsed, _ := applications.ParseOutcome(out.String())
		return agentEnrollmentResult(parsed, "")
	}
	if request.Enabled && (d.agentQuestions == nil || image.Program == "" || image.Key == "" || image.Binding == "") {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "agent_owner")
	}
	renewRevision, renewQuestion, err := d.expiredAgentQuestion(ctx, request, image)
	if err != nil {
		slog.Warn("applications: the enrollment question does not read", "app", request.Application, "error", err)
		return agentEnrollmentResult(applications.OutcomeUnavailable, "question")
	}
	if !d.lock(ctx) {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "")
	}
	out := agentEnrollmentResult(applications.OutcomeUnavailable, "state")
	ask := false
	superseded := ""
	err = d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		superseded = ""
		v, binding, ok := d.agentEntryLocked(legacy, request.Application)
		if !ok {
			out = agentEnrollmentResult(applications.OutcomeUnknown, "")
			return nil
		}
		if request.Enabled && d.v3 != nil {
			if e, found := d.v3.entries[request.Application]; found && e.servesApplication(request.Application) && e.State != "enabled" {
				out = agentEnrollmentResult(applications.OutcomeConflict, "registration")
				return nil
			}
		}
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		d.unconfirmed, d.selfBase = marks, base
		m, exists := marks[request.Application]
		if m.Agent != nil && m.Agent.Activation != nil {
			out = agentEnrollmentResult(applications.OutcomeConflict, "activation")
			return nil
		}
		if m.Removing {
			out = agentEnrollmentResult(applications.OutcomeConflict, "registration")
			return nil
		}
		if exists && m.genericPending() {
			out = agentEnrollmentResult(applications.OutcomeConflict, "unconfirmed")
			return nil
		}
		current := ""
		if m.Kind == "agent" {
			current = m.RegistrationRevision
		}
		if image.catalogueHost.Reference != "" {
			if image.checkCatalogueConnector == nil || image.checkCatalogueConnector() != nil {
				out = agentEnrollmentResult(applications.OutcomeConflict, "catalogue_host")
				return nil
			}
		}
		var companion catalogueEnrollmentCompanion
		if image.catalogueHost.Reference != "" {
			companion, err = loadCatalogueCompanion(ctx, d.dir, request.Application, m)
			if err != nil {
				return err
			}
		}
		sameHost := sameCatalogueHost(companion.Host, image.catalogueHost)
		pendingFactsMatch := m.Agent == nil || m.Agent.State != "pending" || reflect.DeepEqual(m.Agent.ReleasePending, image.Release) && (!applicationAgentBytesChecked || m.Agent.ImageHash == image.Hash) && (image.catalogueHost.Reference == "" || companion.samePending(request.Application, m) && sameHost)
		equalPending := request.Enabled && m.Kind == "agent" && m.Agent.State == "pending" && m.Agent.BaseRevision == request.ExpectedRevision && m.Agent.Binding == binding && m.ProgramKey == image.Key && pendingFactsMatch
		if request.ExpectedRevision != current && !equalPending {
			out = agentEnrollmentResult(applications.OutcomeConflict, "revision")
			return nil
		}
		if request.Enabled && (image.Program != v.Program || image.Binding != binding) {
			out = agentEnrollmentResult(applications.OutcomeConflict, "registration")
			return nil
		}
		state := "none"
		if request.Enabled {
			state = "pending"
		}
		renew := renewRevision != "" && m.RegistrationRevision == renewRevision && m.Question == renewQuestion
		act := d.agentActOf(ctx, request, image)
		if _, installing := ctx.Value(agentInstallKey{}).(agentInstallAct); installing && act.basis == "" {
			// Discovery writes only what connect.json proves, and asks nothing.
			out = agentEnrollmentResult(applications.OutcomeConflict, "install")
			return nil
		}
		if act.basis != "" && m.Kind == "agent" && m.Agent.State == "pending" {
			// Turn on or the install is the yes a pending question waits
			// for; the mark is written anew below, and the question closes.
			renew = true
			superseded = m.Question
		}
		if act.basis == agentBasisInstall && m.Kind == "agent" && m.Agent.State == "enrolled" && m.Agent.basis() == agentBasisInstall && m.Agent.Install != act.install {
			// A reinstall's new install id replaces the old one.
			renew = true
		}
		if !renew && m.Kind == "agent" && m.Agent.Binding == binding && m.Agent.Account == d.owner && (!request.Enabled && m.Agent.State == "none" || request.Enabled && m.ProgramKey == image.Key && (m.Agent.State == "pending" && pendingFactsMatch || m.Agent.State == "enrolled" && agentImageBytesMatch(m, image) && (image.catalogueHost.Reference == "" || companion.matches(request.Application, m) && sameHost))) {
			// An idempotent Keep preserves its original member declaration.
			// Changed membership needs a new native person-mediated update.
			view := agentEnrollmentView(request.Application, v.Program, binding, d.owner, m)
			out = agentEnrollmentResult(applications.OutcomeApplied, "")
			out.Enrollment = &view
			ask = request.Enabled && m.Agent.State == "pending"
			return nil
		}
		for name, other := range marks {
			if name == request.Application {
				continue
			}
			if request.Enabled && other.Kind == "agent" && other.Agent.Account == d.owner && (other.Agent.State == "pending" || other.Agent.State == "enrolled") && applicationRegistrationPrograms(other.Program, v.Program, other.ProgramKey, image.Key) {
				out = agentEnrollmentResult(applications.OutcomeConflict, "enrollment:"+name)
				return nil
			}
			if request.Enabled && other.pendingOwnership() && applicationRegistrationPrograms(other.Program, v.Program, other.ProgramKey, image.Key) {
				out = agentEnrollmentResult(applications.OutcomeConflict, "unconfirmed")
				return nil
			}
		}
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		key := image.Key
		if !request.Enabled {
			key = m.ProgramKey
			if key == "" {
				key = "revoked"
			}
		}
		m = newSelfMark(v.Program, image.Publisher)
		m.Kind = "agent"
		m.ProgramKey = key
		m.RegistrationRevision = revision
		m.Agent = &applicationAgentMark{Account: d.owner, Binding: binding, State: state, BaseRevision: request.ExpectedRevision}
		if request.Enabled && (applicationAgentBytesChecked || !image.Publisher.Trusted) {
			m.Agent.ImageHash = image.Hash
		}
		if request.Enabled {
			m.Agent.Signer = image.signer
		}
		if request.Enabled && image.Release.valid() && image.Release.ImageKey == image.Key {
			m.Agent.ReleasePending = cloneAgentRelease(image.Release)
		}
		next := maps.Clone(marks)
		next[request.Application] = m
		if image.catalogueHost.Reference != "" {
			if err := writeCatalogueCompanion(ctx, d.dir, catalogueEnrollmentCompanion{Version: 1,
				App: request.Application, Revision: revision, Image: image.Key, Host: image.catalogueHost}, marks[request.Application]); err != nil {
				return err
			}
		}
		d.selfBase = base
		if err = d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
			return err
		}
		if act.basis != "" {
			now := time.Now().UnixMilli()
			m.Agent.State, m.Agent.Basis, m.Agent.AnsweredMs = "enrolled", act.basis, now
			if act.basis == agentBasisTurnOn {
				m.Agent.TurnedOnBy, m.Agent.TurnedOnRevision = act.by, revision
			} else {
				m.Agent.Install = act.install
			}
			m.Agent.KeptRelease = &agentKeptRelease{Revision: revision, FileKey: image.Key, AnsweredMs: now}
			if m.Agent.ReleasePending != nil {
				m.Agent.KeptRelease.Current = *m.Agent.ReleasePending
				m.Agent.ReleasePending = nil
			}
			m.Agent.Companions, m.Agent.CompanionPending = nil, nil
			place, err := d.rememberEnrollmentPlaceLocked(ctx, request.Application, d.owner, image.Program, revision, now, act.turnOn)
			if err != nil {
				return err
			}
			m.Agent.EnrollmentIdentity = place.Identity
			next[request.Application] = m
			if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
				return err
			}
		}
		view := agentEnrollmentView(request.Application, v.Program, binding, d.owner, m)
		out = agentEnrollmentResult(applications.OutcomeApplied, "")
		out.Enrollment = &view
		ask = request.Enabled && m.Agent.State == "pending"
		return nil
	})
	d.unlock()
	if err != nil {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "state")
	}
	if superseded != "" && out.Enrollment != nil && out.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		// The question the enrollment waited for closes unanswered: no
		// popup stays, and a late answer finds no pending mark.
		if _, _, err := d.agentQuestions.a.book.RetirePendingApplicationAuthorized(superseded, func() error { return nil }); err != nil {
			slog.Warn("applications: the enrollment question stays open after the app was connected", "app", request.Application, "question", superseded, "error", err)
		}
	}
	if ask {
		err := d.agentQuestions.ask(request.Application)
		if errors.Is(err, errSelfRegisteredEntryChanged) {
			// Another act enrolled the app meanwhile, as the person's
			// Connect does: an enrollment of this image answers applied,
			// any other change answers conflict, and the caller reads again.
			if d.agentEnrolledAtImage(ctx, request.Application, image) {
				if current := d.currentAgentEnrollment(ctx, request.Application); current.Enrollment != nil &&
					current.Enrollment.State == applications.AgentEnrollmentStateEnrolled && oasetup.SamePrograms(current.Enrollment.Program, image.Program) {
					current.Outcome, current.Reason = applications.OutcomeApplied, ""
					return current
				}
			}
			return agentEnrollmentResult(applications.OutcomeConflict, "revision")
		} else if err != nil {
			d.agentQuestions.a.report(err)
			return agentEnrollmentResult(applications.OutcomeUnavailable, "question")
		}
	}
	if out.Enrollment != nil {
		d.mu.Lock()
		d.lockCtx = ctx
		d.notifyLocked()
		d.unlock()
	}
	return out
}

func (d *applicationDirectory) applyAgentAnswer(ctx context.Context, name, revision string, record asks.Record) error {
	defer d.settleAgentAdmissionChange(ctx)()
	if record.Key != asks.AgentEnrollmentKey && record.Key != asks.ConnectKey || record.Pending() || record.Option == "keep" && record.AnsweredBy != asks.AnsweredByOperator {
		return errors.New("agent enrollment: no authenticated person answer")
	}
	image := applicationAgentImage{}
	var host *catalogueBindingHold
	if record.Option == "keep" {
		var err error
		image, err = d.currentAgentImage(ctx, name)
		if err != nil {
			return err
		}
		host, err = d.holdAgentAnswerCatalogueHost(ctx, name, revision, record.ID, image)
		if err != nil {
			return err
		}
		if host != nil {
			defer host.close()
		}
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	return d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m := marks[name]
		v, binding, ok := d.agentEntryLocked(legacy, name)
		if !ok || m.Kind != "agent" || m.Agent.State != "pending" || m.RegistrationRevision != revision || m.Question != record.ID || m.Agent.Binding != binding || m.Program != v.Program || record.Option == "keep" && (m.ProgramKey != image.Key || image.Binding != binding || !agentImageBytesMatch(m, image)) {
			return errStaleAgentAnswer
		}
		a := *m.Agent
		m.Agent = &a
		var companion catalogueEnrollmentCompanion
		if record.Yes && record.Option == "keep" {
			companion, err = loadCatalogueCompanion(ctx, d.dir, name, m)
			if err != nil && name == catalogueAgentApplication {
				return err
			}
			if companion.samePending(name, m) != (host != nil) || host != nil &&
				(companion.Host.Reference != host.host.Reference || companion.Host.Source != host.host.Source || !sameCatalogueHost(companion.Host, host.host)) {
				return errors.New("agent enrollment: catalogue host changed before Keep")
			}
			if m.Agent.ReleasePending != nil && (!image.Release.valid() || !reflect.DeepEqual(m.Agent.ReleasePending, image.Release)) {
				return errors.New("agent enrollment: signed image changed before Keep")
			}
			if len(m.Agent.CompanionPending) > 0 {
				slog.Info("agent enrollment: the recorded companion declaration is ignored", "application", name)
			}
			m.Agent.State = "enrolled"
			m.Agent.AnsweredBy = record.AnsweredBy
			m.Agent.AnsweredMs = record.Answered.UnixMilli()
			m.Agent.KeptRelease = &agentKeptRelease{Question: record.ID, Revision: revision, FileKey: image.Key, AnsweredMs: record.Answered.UnixMilli()}
			m.Agent.Companions, m.Agent.CompanionPending = nil, nil
			if m.Agent.ReleasePending != nil {
				m.Agent.KeptRelease = &agentKeptRelease{Question: record.ID, Revision: revision, FileKey: image.Key, AnsweredMs: record.Answered.UnixMilli(), Current: *cloneAgentRelease(image.Release)}
				m.Agent.ReleasePending = nil
			}
		} else {
			m.Agent.State = "none"
			m.Agent.ReleasePending = nil
			m.Agent.CompanionPending = nil
			m.Question = ""
		}
		if record.Yes && record.Option == "keep" {
			place, err := d.rememberEnrollmentPlaceLocked(ctx, name, d.owner, image.Program, m.RegistrationRevision, record.Answered.UnixMilli(), nil)
			if err != nil {
				return err
			}
			m.Agent.EnrollmentIdentity = place.Identity
		}
		next := maps.Clone(marks)
		next[name] = m
		if host != nil && record.Yes && record.Option == "keep" {
			if err := host.recheckLocked(ctx, d, catalogueDeclarationName()); err != nil {
				return err
			}
			companion.Question = record.ID
			companion.Host = host.host
			if err := writeCatalogueCompanion(ctx, d.dir, companion, marks[name]); err != nil {
				return err
			}
		}
		d.selfBase = base
		if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
			return err
		}
		d.notifyLocked()
		return nil
	})
}

// Native producer and classifier compose only the existing identity owner.
type applicationAgentImage struct {
	catalogueHost           catalogueHostRecord
	checkCatalogueConnector func() error
	enrollmentIdentity      string // populated together with a verified current Keep
	enrollmentKeptMs        int64  // when the person kept enrollmentIdentity
	Program, Key, Binding   string
	// signer is the image's Apple-anchored team and signing identifier,
	// read through the held file where the platform reads one.
	signer *helperSigner
	// Hash is the SHA-256 of the image's bytes on systems that check them.
	Hash      string
	imageSize int64
	Publisher asks.Publisher
	Release   *agentNativeRelease
	Proof     identity.Proof
	// trust is the protected-name trust check's answer for this image,
	// read when it was verified.
	trust error
	// heldTrust is the platform's trust answer the reader took through the
	// hold that verified the image; trustRead reports that it took one.
	heldTrust error
	trustRead bool
	// revocationUnknown is set when no revocation answer for the image's
	// signer was cached: it connects by its signature, and standing
	// maintenance waits for a known-good answer.
	revocationUnknown bool
	// publisherNotRead is set when the signer's verdict could not be
	// finished now, its chain not built included: the publisher is unknown,
	// never another one.
	publisherNotRead bool
	// revocationNotRead is set when the unread verdict is that the
	// signature's revocation could not be answered; unreadSubject is then
	// the signer the signature names, read without revocation.
	revocationNotRead bool
	unreadSubject     string
}

func (d *applicationDirectory) agentSnapshot(ctx context.Context, name string) (wire.ApplicationDescriptor, string, error) {
	if !d.lock(ctx) {
		return wire.ApplicationDescriptor{}, "", ctx.Err()
	}
	defer d.unlock()
	var v wire.ApplicationDescriptor
	binding := ""
	found := false
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		v, binding, found = d.agentEntryLocked(legacy, name)
		return nil
	})
	if err == nil && !found {
		err = errAgentRegistrationGone
	}
	return v, binding, err
}

// errAgentRegistrationGone reports a name with no current registration.
var errAgentRegistrationGone = errors.New("agent enrollment: current registration unavailable")

func (d *applicationDirectory) currentAgentImage(ctx context.Context, name string) (applicationAgentImage, error) {
	v, binding, err := d.agentSnapshot(ctx, name)
	if err != nil {
		return applicationAgentImage{}, err
	}
	return d.verifyAgentImage(ctx, v.Program, binding)
}

func (d *applicationDirectory) setAgentEnrollment(ctx context.Context, s rights.Subject, request applications.AgentEnrollmentRequest) applications.AgentEnrollmentResult {
	return d.setAgentEnrollmentChecked(ctx, s, request, nil)
}

func (d *applicationDirectory) setAgentEnrollmentChecked(ctx context.Context, s rights.Subject, request applications.AgentEnrollmentRequest, recheck func() error) applications.AgentEnrollmentResult {
	if out, why := d.agentOperatorWhy(ctx, s); out != wire.ApplicationOutcomeApplied {
		parsed, _ := applications.ParseOutcome(out.String())
		return agentEnrollmentResult(parsed, why)
	}
	// The person's Allow on the app's connect question is carried out by a
	// Turn on, whose enrollment is that Allow's one answer. An enrollment
	// asked for meanwhile, as the Panel's switch right after "Connected",
	// waits for the Turn on and then reads what it wrote: the same image
	// enrolled answers applied once the caller reads again, and nothing is
	// asked twice.
	if enrollmentAsks(ctx, request) && !d.turningOn.wait(ctx, request.Application) {
		return agentEnrollmentResult(applications.OutcomeUnavailable, "state")
	}
	defer d.settleAgentAdmissionChange(ctx)()
	bindHost := request.BindCatalogueHost != nil && *request.BindCatalogueHost
	if bindHost && (!request.Enabled || request.Application != catalogueAgentApplication ||
		!d.panelForConnect(ctx, rightspolicy.BoundPeer(ctx), s.Program)) {
		return agentEnrollmentResult(applications.OutcomeForbidden, "catalogue_host")
	}
	if recheck != nil && request.Enabled && !providerName.MatchString(request.Application) {
		return agentEnrollmentResult(applications.OutcomeInvalid, "application")
	}
	if recheck != nil && request.Enabled {
		finish, err := d.hostBindingOwner.Load().joinStartupHostMutation(ctx, false)
		if err != nil {
			return agentEnrollmentResult(applications.OutcomeUnavailable, "state")
		}
		defer finish()
		if ctx.Err() != nil {
			return agentEnrollmentResult(applications.OutcomeUnavailable, "state")
		}
		if err := recheck(); err != nil {
			return agentEnrollmentResult(applications.OutcomeForbidden, "caller")
		}
		if out, why := d.agentOperatorWhy(ctx, s); out != wire.ApplicationOutcomeApplied {
			parsed, _ := applications.ParseOutcome(out.String())
			return agentEnrollmentResult(parsed, why)
		}
		if bindHost && !d.panelForConnect(ctx, rightspolicy.BoundPeer(ctx), s.Program) {
			return agentEnrollmentResult(applications.OutcomeForbidden, "catalogue_host")
		}
	}
	image := applicationAgentImage{}
	if request.Enabled {
		var err error
		image, err = d.currentAgentImage(ctx, request.Application)
		if err != nil {
			if errors.Is(err, errApplicationAgentSharedGateway) {
				return agentEnrollmentResult(applications.OutcomeForbidden, "shared_gateway")
			}
			slog.Warn("agent enrollment: the helper's registered image could not be verified", "application", request.Application, "error", err)
			return agentEnrollmentResult(applications.OutcomeUnavailable, "native_identity")
		}
		if bindHost {
			host, recheck, close, err := d.prepareCatalogueHost(ctx, image)
			if err != nil {
				slog.Warn("agent enrollment: the catalogue host is not prepared", "application", request.Application,
					"program", image.Program, "error", err)
				return agentEnrollmentResult(applications.OutcomeUnavailable, "catalogue_host")
			}
			defer close()
			image.catalogueHost, image.checkCatalogueConnector = host, recheck
		}
	}
	return d.setAgentEnrollmentAtImage(ctx, s, request, image)
}

func (d *applicationDirectory) applicationV3AgentSubject(ctx context.Context, peer *identity.Peer) (bool, error) {
	return d.applicationAgentSubject(ctx, peer, "")
}

// applicationAgentSubject optionally restricts the existing enrollment check to
// one registered application. Inbox ownership cannot borrow another name's class.
func (d *applicationDirectory) applicationAgentSubject(ctx context.Context, peer *identity.Peer, application string) (bool, error) {
	return d.withApplicationAgentSubject(ctx, peer, application, nil)
}

// consume runs under the directory lock after the final current-enrollment
// check: a full admission also holds the registration-storage lock, and a
// reused verdict holds the directory lock only (ruling 2026-11-28,
// agent-admission-reuse). Native inbox acquisition joins that owner.
func (d *applicationDirectory) withApplicationAgentSubject(ctx context.Context, peer *identity.Peer, application string, consume func() error) (bool, error) {
	return d.withApplicationAgentSubjectAndRelated(ctx, peer, application, nil, consume)
}

// related contains currentAgentEnrollment snapshots captured outside admission
// locks. The same final registration snapshot fences their revocation/rebinding
// without reentering image, Asks or enrollment readers under those locks.
func (d *applicationDirectory) withApplicationAgentSubjectAndRelated(ctx context.Context, peer *identity.Peer, application string, related []applications.AgentEnrollment, consume func() error) (bool, error) {
	return d.withApplicationAgentCapture(ctx, peer, application, related, nil, consume)
}

type applicationAgentAdmission struct {
	Enrollment applications.AgentEnrollment
	Image      applicationAgentImage
	// Chat bindings retain this private identity across accepted image updates.
	enrollmentIdentity string
	enrollmentKeptMs   int64
}

func (d *applicationDirectory) captureApplicationAgent(ctx context.Context, peer *identity.Peer, application string) (applicationAgentAdmission, bool, error) {
	var result applicationAgentAdmission
	ok, err := d.withApplicationAgentCapture(ctx, peer, application, nil, &result, nil)
	return result, ok, err
}

func (d *applicationDirectory) withApplicationAgentCapture(ctx context.Context, peer *identity.Peer, application string, related []applications.AgentEnrollment, capture *applicationAgentAdmission, consume func() error) (bool, error) {
	return d.withApplicationAgentAdmission(ctx, peer, application, related, capture, consume, false)
}

func (d *applicationDirectory) withApplicationAgentAdmission(ctx context.Context, peer *identity.Peer, application string, related []applications.AgentEnrollment, capture *applicationAgentAdmission, consume func() error, sharedPublication bool) (bool, error) {
	return d.withApplicationAgentAdmissionLock(ctx, peer, application, related, capture, consume, sharedPublication, d.lockAgentAdmission, true)
}

func (d *applicationDirectory) lockAgentAdmission(ctx context.Context) error {
	if !d.lock(ctx) {
		return ctx.Err()
	}
	return nil
}

// reuse lets the admission answer from, and store, the retained verdict of
// the caller's process occurrence (application_agent_admission_memo.go).
// Calls with related snapshots or a shared publication take the full path.
func (d *applicationDirectory) withApplicationAgentAdmissionLock(ctx context.Context, peer *identity.Peer, application string, related []applications.AgentEnrollment, capture *applicationAgentAdmission, consume func() error, sharedPublication bool, lock func(context.Context) error, reuse bool) (bool, error) {
	if len(related) > 64 {
		return false, errors.New("agent enrollment: related snapshot bound")
	}
	if peer == nil {
		return false, errors.New("agent enrollment: native peer unavailable")
	}
	if err := peer.Check(listen.Program); err != nil {
		return false, err
	}
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil {
		return false, err
	}
	if subject.Account != d.owner {
		return false, nil
	}
	if d.agentQuestions == nil {
		return false, errors.New("agent enrollment: person-answer owner unavailable")
	}
	// RIGHTS-A3/A5 names the proven native Program subject. This fresh path
	// key is used by that existing subject comparator; it is not a retained
	// FileID of the caller's mapped image. Windows identity documents that
	// ceiling in the identity owner's Authenticode contract. An older image at the
	// same proven path may match when the current registered/kept image agrees.
	if application != "" && movedHelperPresenceCall(ctx) {
		moved, ok, err := d.movedHelperSubjectLock(ctx, peer, rights.Subject{Account: subject.Account, Program: subject.Program}, application, lock)
		if err != nil {
			return false, err
		}
		if ok {
			subject.Program = moved.Program
		}
	}
	peerKey := identity.ProgramKey(subject.Program)
	key, keyed := agentAdmissionKey{}, false
	if reuse && len(related) == 0 && !sharedPublication {
		key, keyed = agentAdmissionKeyOf(peer, application, subject.Account, peerKey)
	}
	if keyed {
		if handled, allowed, err := d.reuseAgentAdmission(ctx, key, capture, consume, lock); handled {
			return allowed, err
		}
	}
	if reuse {
		d.admissions.full.Add(1)
	}
	// Read before the first input; a verdict is stored only while it holds.
	generation, began := d.agentAdmissionGeneration(), d.now()
	if err := lock(ctx); err != nil {
		return false, err
	}
	type candidate struct {
		name string
		m    selfMark
	}
	candidates := []candidate{}
	err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		if marks, err = d.admissionMarks(ctx, marks); err != nil {
			return err
		}
		for name, m := range marks {
			if application != "" && name != application {
				continue
			}
			if m.Kind != "agent" || m.Agent.State != "enrolled" || m.Agent.Activation != nil || m.Agent.Account != subject.Account {
				continue
			}
			v, binding, ok := d.agentEntryLocked(legacy, name)
			if ok && m.Agent.Binding == binding && m.Program == v.Program && applicationRegistrationPrograms(m.Program, subject.Program, m.ProgramKey, peerKey) {
				candidates = append(candidates, candidate{name, m})
			}
		}
		return nil
	})
	d.unlock()
	if err != nil {
		return false, err
	}
	for _, c := range candidates {
		// An install enrollment whose connect.json moved on, as a reinstall
		// moves it, takes one discovery of its app before it is refused.
		refuse := func() (bool, error) {
			if c.m.Agent.basis() != agentBasisInstall || ctx.Value(agentInstallRecheckKey{}) != nil {
				return false, nil
			}
			if inboxEnrollmentPassCall(ctx) {
				// The enrollment write waits for the inbox pass; the pass
				// runs the discovery once it has ended.
				if installEvidence(c.m.Program, c.m.Agent.Install, d.owner) {
					return false, nil
				}
				return false, agentReinstalled{application: c.name}
			}
			if !d.enrollReinstalled(ctx, c.name) {
				return false, nil
			}
			return d.withApplicationAgentAdmissionLock(context.WithValue(ctx, agentInstallRecheckKey{}, true), peer, application, related, capture, consume, sharedPublication, lock, false)
		}
		// The candidate's mark matched its registered program and binding under
		// the read above; the final read below fences both before admission.
		image, verdict, err := d.admittedAgentImageVerdict(ctx, c.m.Program, c.m.Agent.Binding)
		if err != nil {
			if errors.Is(err, errApplicationAgentSharedGateway) {
				return false, nil
			}
			return false, err
		}
		if image.Key != c.m.ProgramKey {
			continues, err := d.enrollmentImageContinues(ctx, c.name, c.m, image)
			if err != nil {
				return false, err
			}
			if !continues {
				if admitted, err := refuse(); admitted || err != nil {
					return admitted, err
				}
				// A placed file the enrollment may still follow is not known
				// yet: the follow or its decline decides it.
				if err := lock(ctx); err != nil {
					return false, err
				}
				following := d.agentImageFollowingLocked(c.name, c.m.Program, image.Key)
				if process, _ := peer.Process.Get(); following && process.PID > 0 {
					// A second update while the helper reconnects: the
					// helper waits for this file's follow too.
					d.reconnectFollowingLocked(c.name, process)
				}
				d.unlock()
				if following {
					return false, errAgentImageFollowing
				}
				return false, nil
			}
		} else if !agentImageBytesMatch(c.m, image) {
			return refuse()
		}
		evidence, err := d.agentEvidence(c.m)
		if err != nil {
			return false, err
		}
		if !evidence {
			return refuse()
		}
		d.admissions.mu.Lock()
		hook := d.admissions.answerRead
		d.admissions.mu.Unlock()
		if hook != nil {
			hook()
		}
		if err := lock(ctx); err != nil {
			return false, err
		}
		current, followed := false, false
		var publication messagePublicationFacts
		var admitted applicationAgentAdmission
		var admittedMark selfMark
		err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			marks, markBytes, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			if marks, err = d.admissionMarks(ctx, marks); err != nil {
				return err
			}
			m := marks[c.name]
			entry, binding, ok := d.agentEntryLocked(legacy, c.name)
			keyContinues := ok && m.ProgramKey == image.Key && agentImageBytesMatch(m, image)
			if ok && m.ProgramKey != image.Key && m.Kind == "agent" && m.Agent.State == "enrolled" && m.Agent.Activation == nil {
				if keyContinues, err = d.enrollmentImageContinues(ctx, c.name, m, image); err != nil {
					return err
				}
			}
			current = ok && m.Kind == "agent" && m.Agent.State == "enrolled" && m.Agent.Activation == nil && m.RegistrationRevision == c.m.RegistrationRevision && m.Agent.Binding == binding && binding == image.Binding && keyContinues && m.Question == c.m.Question && m.Agent.basis() == c.m.Agent.basis() && (m.Agent.basis() != agentBasisTurnOn || m.Agent.turnedOnCurrent(m.RegistrationRevision)) && m.Program == c.m.Program && entry.Program == c.m.Program
			if !current && enrolledMark(m) && m.Agent.Account == subject.Account && agentEnrollmentMoved(c.m, m) {
				followed = true
			}
			if current {
				for _, expected := range related {
					entry, entryBinding, exists := d.agentEntryLocked(legacy, expected.Application)
					if !exists {
						current = false
						break
					}
					actual := agentEnrollmentView(expected.Application, entry.Program, entryBinding, d.owner, marks[expected.Application])
					if expected.State != applications.AgentEnrollmentStateEnrolled || actual.State != expected.State || actual.Revision != expected.Revision || actual.Program != expected.Program {
						current = false
						break
					}
				}
			}
			if current && sharedPublication {
				publication.admission.Enrollment = agentEnrollmentView(c.name, entry.Program, binding, d.owner, m)
				publication.admission.enrollmentIdentity, publication.admission.enrollmentKeptMs = m.agentEnrollmentIdentity(), m.agentEnrollmentKeptMs()
				if err := d.captureMessagePublication(ctx, c.name, related, markBytes.Data, &publication); err != nil {
					return err
				}
				d.prepareMessageRegistrationSnapshot(legacy, marks, c.name, related, publication)
				return nil
			}
			if current {
				admittedMark = m
				admitted = applicationAgentAdmission{Enrollment: agentEnrollmentView(c.name, entry.Program, binding, d.owner, m), Image: image, enrollmentIdentity: m.agentEnrollmentIdentity(), enrollmentKeptMs: m.agentEnrollmentKeptMs()}
				if capture != nil {
					*capture = admitted
				}
			}
			if current && consume != nil {
				return consume()
			}
			return nil
		})
		if err == nil && current && sharedPublication {
			d.unlock()
			current, err = d.publishMessageWithReadCustody(ctx, &publication, func() error {
				if capture != nil {
					*capture = publication.admission
					capture.Image = image
				}
				return consume()
			})
		} else {
			if err == nil && current && keyed {
				// Still under the final lock: stored only while the
				// generation read before the first input holds.
				d.storeAgentAdmission(key, agentAdmissionMemo{admission: admitted, mark: admittedMark, program: c.m.Program, binding: c.m.Agent.Binding, verdict: verdict, at: began}, generation)
			}
			d.unlock()
		}
		if err != nil {
			return false, err
		}
		if current {
			d.recordEnrollmentBytes(ctx, c.name, c.m, image)
			return true, nil
		}
		if followed {
			// The app's enrollment changed between the first read and the
			// final one, as an update's follow changes it while a helper's
			// successor calls. The admission decides again from the state
			// that change committed; a change that keeps going answers
			// errAgentEnrollmentMoving, which grants nothing.
			passes, _ := ctx.Value(agentEnrollmentMovedKey{}).(int)
			if passes >= agentEnrollmentMovedPasses {
				return false, errAgentEnrollmentMoving
			}
			return d.withApplicationAgentAdmissionLock(context.WithValue(ctx, agentEnrollmentMovedKey{}, passes+1), peer, application, related, capture, consume, sharedPublication, lock, reuse)
		}
	}
	return false, nil
}

// agentEnrollmentMovedKey counts the admissions that decided again because
// the enrollment changed under them.
type agentEnrollmentMovedKey struct{}

// agentEnrollmentMovedPasses bounds those repeats for one call.
const agentEnrollmentMovedPasses = 3

// errAgentEnrollmentMoving answers a caller whose app's enrollment kept
// changing while it was admitted. It grants nothing; the caller tries again.
var errAgentEnrollmentMoving = errors.New("agent enrollment: the app's enrollment changed while the caller was admitted")

// agentEnrollmentMoved reports whether the app's enrollment read last, now,
// differs from the one the admission began with, was: a follow, re-key,
// re-registration or new answer committed between the two reads.
func agentEnrollmentMoved(was, now selfMark) bool {
	return now.RegistrationRevision != was.RegistrationRevision || now.ProgramKey != was.ProgramKey ||
		now.Agent.Binding != was.Agent.Binding || now.Question != was.Question || now.Agent.ImageHash != was.Agent.ImageHash ||
		now.Agent.basis() != was.Agent.basis() || now.Agent.AnsweredMs != was.Agent.AnsweredMs || !oasetup.SamePrograms(now.Program, was.Program)
}

// enrollmentNeedsBytes reports an unsigned enrollment without recorded
// bytes, as an earlier version wrote it, that image matches unsigned.
func enrollmentNeedsBytes(m selfMark, image applicationAgentImage) bool {
	return m.Agent != nil && m.Agent.State == "enrolled" && m.Agent.ImageHash == "" && !(m.Trusted && m.Publisher != "") &&
		image.Hash != "" && !image.Publisher.Trusted && !image.publisherNotRead
}

// recordEnrollmentBytes records the bytes of image in name's unsigned
// enrollment at its first match, when the enrollment holds none. From then
// on the enrollment holds for those bytes. Nothing is asked, and a write
// that fails leaves the enrollment as it was, to be recorded at a later
// match.
func (d *applicationDirectory) recordEnrollmentBytes(ctx context.Context, name string, m selfMark, image applicationAgentImage) {
	if !enrollmentNeedsBytes(m, image) || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		current, ok := marks[name]
		if !ok || current.RegistrationRevision != m.RegistrationRevision || current.ProgramKey != image.Key || !enrollmentNeedsBytes(current, image) {
			return nil
		}
		agent := *current.Agent
		agent.ImageHash = image.Hash
		current.Agent = &agent
		next := maps.Clone(marks)
		next[name] = current
		d.selfBase = base
		return d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy)
	})
	if err != nil {
		slog.Warn("applications: the bytes of an enrolled helper were not recorded; a later match records them", "app", name, "error", err)
	}
}

func (d *applicationDirectory) publishMessageWithReadCustody(ctx context.Context, facts *messagePublicationFacts, consume func() error) (bool, error) {
	if !d.lockRead(ctx) {
		return false, ctx.Err()
	}
	defer d.mu.RUnlock()
	return facts.publish(ctx, consume)
}

type messagePublicationFacts struct {
	descriptor string
	admission  applicationAgentAdmission
	raw        []messagePartyInput
	manifests  []struct{ path, hash string }
}

// Capture inside the existing exclusive read while its validated v3
// projection and the exact registration bytes still describe the same state.
func (d *applicationDirectory) captureMessagePublication(ctx context.Context, sender string, related []applications.AgentEnrollment, marks []byte, facts *messagePublicationFacts) error {
	facts.descriptor = filepath.Join(d.dir, "descriptors.json")
	descriptors, err := cas.ReadLimitContext(ctx, facts.descriptor, d.store.MaxBytes)
	if err != nil {
		return err
	}
	index := filepath.Join(filepath.Dir(d.dir), "applications-v3", "registrations", "index.json")
	facts.raw = []messagePartyInput{
		{path: facts.descriptor, limit: d.store.MaxBytes, raw: descriptors},
		{path: filepath.Join(d.dir, selfRegisteredFile), limit: 600 << 10, raw: marks},
		{path: index, limit: applicationV3IndexLimit},
	}
	if d.v3 == nil {
		return nil // The exclusive read already proved that this index is absent.
	}
	facts.raw[2].path = filepath.Join(d.v3.dir, "index.json")
	facts.raw[2].raw = d.v3.indexRaw
	names := []string{sender}
	for _, enrollment := range related {
		names = append(names, enrollment.Application)
	}
	for _, name := range names {
		if entry, ok := d.v3.entries[name]; ok && entry.servesApplication(name) {
			facts.manifests = append(facts.manifests, struct{ path, hash string }{d.v3.filePath(entry.FileRevision), entry.FileHash})
		}
	}
	return d.fenceConnections(ctx, facts)
}

func (f *messagePublicationFacts) publish(ctx context.Context, consume func() error) (bool, error) {
	release, err := cas.LockContext(ctx, f.descriptor, true)
	if err != nil {
		return false, err
	}
	defer release()
	current, err := f.current(ctx)
	if err != nil || !current {
		return false, err
	}
	return true, consume()
}

func (f *messagePublicationFacts) current(ctx context.Context) (bool, error) {
	for _, input := range f.raw {
		raw, err := cas.ReadLimitContext(ctx, input.path, input.limit)
		if err != nil {
			return false, err
		}
		if (raw == nil) != (input.raw == nil) || !bytes.Equal(raw, input.raw) {
			return false, nil
		}
	}
	for _, manifest := range f.manifests {
		raw, err := cas.ReadLimitContext(ctx, manifest.path, applicationV3ManifestFileLimit)
		if err != nil {
			return false, err
		}
		if raw == nil || applicationV3Hash(raw) != manifest.hash {
			return false, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, nil
}

// errStaleAgentAnswer is an answer whose enrollment moved on: another apply
// consumed it, or the registration changed.
var errStaleAgentAnswer = errors.New("agent enrollment: stale answer")

// endEnrollmentForProgram ends every enrolled agent at program after the
// person chose Don't allow for its changed image: the marks become none, the
// enrollment place rows leave so old chats cannot reopen, and held inboxes
// retire on the admission recheck.
func (d *applicationDirectory) endEnrollmentForProgram(ctx context.Context, program string) error {
	defer d.settleAgentAdmissionChange(ctx)()
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	return d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		return d.endProgramLocked(ctx, program, legacy)
	})
}

func (d *applicationDirectory) endProgramLocked(ctx context.Context, program string, legacy map[string]wire.ApplicationDescriptor) error {
	if program == "" {
		return nil
	}
	var ended bool
	marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		return err
	}
	next := maps.Clone(marks)
	for name, m := range marks {
		if m.Kind != "agent" || m.Agent == nil || m.Agent.Account != d.owner || m.Agent.State == "none" || m.Removing || !oasetup.SamePrograms(m.Program, program) {
			continue
		}
		if integrationNameCarried(ctx, name) {
			// The takeover note holds this mark for the installed program.
			continue
		}
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		ended = true
		none := newSelfMark(m.Program, m.publisher())
		none.Kind = "agent"
		none.ProgramKey = m.ProgramKey
		none.RegistrationRevision = revision
		none.Agent = &applicationAgentMark{Account: d.owner, Binding: m.Agent.Binding, State: "none", BaseRevision: m.RegistrationRevision}
		next[name] = none
	}
	// A mark the view hides behind a newer removal still stands in
	// self-registered.json, where an earlier runtime reads it; it goes.
	onDisk, _, _ := d.decodeSelfFile(base.Data)
	for name, m := range onDisk {
		if _, shown := marks[name]; !shown && m.Kind == "agent" && m.Agent != nil && m.Agent.State != "none" && oasetup.SamePrograms(m.Program, program) {
			ended = true
		}
	}
	if !ended {
		return d.dropPlacesLocked(ctx, "", program)
	}
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		return err
	}
	d.notifyLocked()
	return d.dropPlacesLocked(ctx, "", program)
}

// Hold admission across the rights edit and the projection cleanup. A failed
// cleanup leaves the pin marked and the next registration read retries it.
func (d *applicationDirectory) finishRefusalsLocked(ctx context.Context, p *rightspolicy.DecisionPolicy) error {
	d.pendingEnds = p
	err := p.FinishEnrollmentEnds(ctx, d.owner, func(program string) error {
		return d.withRegistrationLegacyEditLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			return d.endProgramLocked(ctx, program, legacy)
		}, nil, false, false)
	})
	if err == nil {
		d.pendingEnds = nil
	}
	return err
}
func (d *applicationDirectory) resumeRefusals(ctx context.Context, p *rightspolicy.DecisionPolicy) error {
	if p == nil {
		return nil
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	return d.finishRefusalsLocked(ctx, p)
}

// applyDecidedAgentAnswer applies a pending enrollment's recorded answer
// before a read, so a reader that observed the answer reads its effect. The
// question's follower applies the same answer; whichever runs second finds
// the enrollment no longer pending and changes nothing.
func (d *applicationDirectory) applyDecidedAgentAnswer(ctx context.Context, name string) {
	if d.agentQuestions == nil || !providerName.MatchString(name) || !d.lock(ctx) {
		return
	}
	var mark selfMark
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		mark = marks[name]
		return err
	})
	d.unlock()
	if err != nil || mark.Kind != "agent" || mark.Agent == nil || mark.Agent.State != "pending" || mark.Question == "" {
		return
	}
	record, found, err := d.agentQuestions.a.book.ApplicationRecord(mark.Question)
	if err != nil || !found || record.Pending() {
		return
	}
	if err := d.applyAgentAnswer(ctx, name, mark.RegistrationRevision, record); err != nil && !errors.Is(err, errStaleAgentAnswer) {
		d.agentQuestions.a.report(err)
	}
}

// agentAwaitsConnect reports whether name's registration stands, is not
// being removed or turned off, and keeps an agent connection the person
// has not taken back, while its current image is not admitted: the app
// waits for the person's Connect. ok is false when the state could not be
// read.
func (d *applicationDirectory) agentAwaitsConnect(ctx context.Context, name string) (waits, ok bool) {
	if !d.lock(ctx) {
		return false, false
	}
	defer d.unlock()
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if d.v3 == nil {
			return nil
		}
		e, found := d.v3.entries[name]
		if !found || !e.servesApplication(name) || e.State != "enabled" && e.State != "pending" {
			return nil
		}
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m, found := marks[name]
		waits = found && !m.Removing && (m.Agent.State == "enrolled" || m.Agent.State == "pending")
		return nil
	})
	return waits, err == nil
}

// markQuestions reads the question ids the current registry marks name as
// the question their enrollment rests on. The Book's import retry adds an
// answered Keep only when a mark names it; it reads this before it takes
// the Book's lock, the order every other reader of both keeps.
func (d *applicationDirectory) markQuestions(ctx context.Context) (map[string]bool, error) {
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	defer d.unlock()
	named := map[string]bool{}
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		for _, m := range marks {
			if m.Question != "" {
				named[m.Question] = true
			}
		}
		return nil
	})
	return named, err
}
