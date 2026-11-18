package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
)

// Inert holds at the native proof seam only. Both persistence owners, the
// application projection and the retained message store are the production ones.
type openCodeJoinFixtureHold struct{}

func (openCodeJoinFixtureHold) Close() error { return nil }

func (openCodeJoinFixtureHold) Recheck(ctx context.Context) error { return ctx.Err() }

func openCodeJoinFixture(t *testing.T, state string) (*applicationDirectory, wire.ApplicationDescriptor, wire.ApplicationDescriptor, applicationV3ManifestFile, *declarationJoinProof) {
	t.Helper()
	d := registration1459Directory(t, state)
	legacy := wire.ApplicationDescriptor{Name: openCodeBoxApplication, Title: "Existing OpenCode Desktop", Program: registration1459Program("OpenCode.exe")}
	connector := wire.ApplicationDescriptor{Name: openCodeMessagingApplication, Title: "OpenCode inbox", Program: registration1459Program("oa-opencode-integration.exe")}
	writeOpenCodeJoinFixtureLegacy(t, d, legacy, connector)
	d = registration1459Directory(t, state)
	_, manifest := registration1459File(t, openCodeBoxApplication, connector.Program, "Signed OpenCode declaration")
	hash, err := legacyDescriptorDigest(legacy)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	held := openCodeJoinFixtureHold{}
	proof := &declarationJoinProof{predecessor: hash, declaration: applicationV3Hash(encoded), declaring: held, desktop: held, legacy: held}
	return d, legacy, connector, manifest, proof
}

func writeOpenCodeJoinFixtureLegacy(t *testing.T, d *applicationDirectory, descriptors ...wire.ApplicationDescriptor) {
	t.Helper()
	ctx := context.Background()
	legacy := map[string]wire.ApplicationDescriptor{}
	for _, entry := range descriptors {
		legacy[entry.Name] = entry
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.withRegistrationDescriptorLocked(ctx, func([]byte) ([]byte, error) { return b, nil }); err != nil {
		t.Fatal(err)
	}
}

func readOpenCodeJoinFixture(t *testing.T, path string, limit int64) []byte {
	t.Helper()
	b, err := cas.ReadLimitContext(context.Background(), path, limit)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func publishOpenCodeJoinFixture(t *testing.T, d *applicationDirectory, manifest applicationV3ManifestFile, proof *declarationJoinProof) applicationV3RegistrationChange {
	t.Helper()
	desc, _, err := registration1459Decoder(manifest.Raw, manifest.Source.Program, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d.publishApplicationV3WithJoin(context.Background(), desc, manifest, "self", "", false, proof)
}

func keepOpenCodeJoinFixture(t *testing.T, d *applicationDirectory, program, question string, proof *declarationJoinProof) bool {
	t.Helper()
	ctx := context.Background()
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	defer d.unlock()
	return d.keepDeclarationLegacyLocked(ctx, openCodeBoxApplication, program, question, proof)
}

func TestOpenCodeLegacyDeclarationKeptAcrossRestart(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d, legacy, connector, manifest, proof := openCodeJoinFixture(t, state)
	registration1459Publish(t, d, "ordinary", registration1459Program("ordinary.exe"), "Unrelated kept app", "operator", "")
	index := filepath.Join(d.v3.dir, "index.json")
	legacyPath := filepath.Join(d.dir, "descriptors.json")
	indexBefore := readOpenCodeJoinFixture(t, index, applicationV3IndexLimit)
	descriptorsBefore := readOpenCodeJoinFixture(t, legacyPath, 600<<10)
	if got := d.setBox(ctx, openCodeBoxApplication, false); got.Outcome != applications.OutcomeApplied {
		t.Fatal(got)
	}
	choiceBefore := readOpenCodeJoinFixture(t, appBoxPath(state), appBoxFileLimit)

	// A real retained message keyed by the exact established box subject and
	// connector routing application. This fixture doesn't launch a job or inbox.
	const workspace = "1234567890abcdef"
	profile, ok := identity.BoxProfile(openCodeBoxApplication, workspace)
	if !ok {
		t.Fatal("invalid fixture workspace")
	}
	storeTemplate, _, actor, request := messagesStoreFixture(t)
	messages, err := openMessageStore(state, storeTemplate.now)
	if err != nil {
		t.Fatal(err)
	}
	actor.Program, actor.Application = "box:"+openCodeBoxApplication+"/"+workspace, openCodeMessagingApplication
	if got := messages.accept(ctx, actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	messageKey := messages.key(actor, request.IdempotencyKey)
	before, err := messages.readRecord(ctx, messageKey)
	if err != nil || before == nil {
		t.Fatal(before, err)
	}

	out := publishOpenCodeJoinFixture(t, d, manifest, proof)
	if out.Outcome != wire.ApplicationOutcomeApplied || out.Revision == "" {
		t.Fatal(out)
	}
	d = registration1459Directory(t, state)
	if !reflect.DeepEqual(d.descriptors[legacy.Name], legacy) || !reflect.DeepEqual(d.descriptors[connector.Name], connector) ||
		d.v3.entries[legacy.Name].State != "pending" || d.v3.entries[legacy.Name].Revision != out.Revision {
		t.Fatal("restart changed predecessor or staged declaration")
	}
	if _, found, err := d.applicationV3Declaration(ctx, legacy.Name); found || err != nil {
		t.Fatal("pending declaration served", found, err)
	}
	title, _, pending := d.selfEntry(legacy.Name)
	if !pending || title.Title != legacy.Title || title.Program != connector.Program {
		t.Fatal("pending review did not describe the current Desktop and the declaring connector", title, pending)
	}
	const question = "OpenCode exact Keep question"
	if !d.setQuestionForRevision(ctx, legacy.Name, connector.Program, question, out.Revision) {
		t.Fatal("question not persisted")
	}
	if !bytes.Equal(indexBefore, readOpenCodeJoinFixture(t, index, applicationV3IndexLimit)) ||
		!bytes.Equal(descriptorsBefore, readOpenCodeJoinFixture(t, legacyPath, 600<<10)) {
		t.Fatal("pending publication rewrote either older-format authority file")
	}
	if b := readOpenCodeJoinFixture(t, d.v3.filePath(out.Revision), applicationV3ManifestFileLimit); b != nil {
		t.Fatal("pending payload exposed to the old registration reclaimer")
	}

	// Fail the real index writer after the descriptor CAS. Startup must
	// finish exactly this authorized revision and clean its adjacent stage.
	prior := d.v3.beforeWrite
	d.v3.beforeWrite = func(ctx context.Context, next map[string]applicationV3Registration) error {
		if next[legacy.Name].State == "enabled" {
			return errors.New("fixture interruption before ordinary index commit")
		}
		return prior(ctx, next)
	}
	if keepOpenCodeJoinFixture(t, d, connector.Program, question, proof) {
		t.Fatal("Keep claimed publication before the real index committed")
	}
	current, err := decodeLegacyApplications(readOpenCodeJoinFixture(t, legacyPath, 600<<10))
	if err != nil || current[legacy.Name].Name != "" || !reflect.DeepEqual(current[connector.Name], connector) ||
		!bytes.Equal(indexBefore, readOpenCodeJoinFixture(t, index, applicationV3IndexLimit)) {
		t.Fatal("interruption did not leave exactly the authorized predecessor retired", current, err)
	}
	if readOpenCodeJoinFixture(t, d.declarationStagePath(openCodeBoxApplication), declarationJoinStageLimit) == nil {
		t.Fatal("authorized replay information went missing")
	}
	d = registration1459Directory(t, state)
	got, found, err := d.applicationV3Declaration(ctx, legacy.Name)
	entry := d.v3.entries[legacy.Name]
	if !found || err != nil || got.Program != connector.Program || entry.State != "enabled" ||
		entry.OwnKeep.Question != question || entry.OwnKeep.RequestedRevision != out.Revision || entry.OwnKeep.CommittedRevision != got.Revision {
		t.Fatal("recovery did not publish the exact Keep once", got, entry, err)
	}
	indexAfter := readOpenCodeJoinFixture(t, index, applicationV3IndexLimit)
	if bytes.Contains(indexAfter, []byte("legacy_join")) || readOpenCodeJoinFixture(t, d.declarationStagePath(openCodeBoxApplication), declarationJoinStageLimit) != nil ||
		!keepOpenCodeJoinFixture(t, d, connector.Program, question, nil) ||
		!bytes.Equal(indexAfter, readOpenCodeJoinFixture(t, index, applicationV3IndexLimit)) {
		t.Fatal("final ordinary index changed format or Keep replay advanced again")
	}
	if !bytes.Equal(choiceBefore, readOpenCodeJoinFixture(t, appBoxPath(state), appBoxFileLimit)) ||
		!reflect.DeepEqual(d.descriptors[connector.Name], connector) || nativecli.AgentDeclarationName(connector.Name) != legacy.Name {
		t.Fatal("person's choice or connector route changed")
	}
	if current, ok := identity.BoxProfile(got.Name, workspace); !ok || current != profile {
		t.Fatal("box profile changed")
	}
	messages, err = openMessageStore(state, storeTemplate.now)
	if err != nil {
		t.Fatal(err)
	}
	after, err := messages.readRecord(ctx, messageKey)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("retained box-scope message changed", err)
	}
}

func TestOpenCodeLegacyDeclarationRefusesChangedPredecessorAndConnectorName(t *testing.T) {
	ctx := context.Background()
	d, legacy, connector, manifest, proof := openCodeJoinFixture(t, t.TempDir())
	unverified := publishOpenCodeJoinFixture(t, d, manifest, nil)
	if unverified.Outcome != wire.ApplicationOutcomeConflict || unverified.Reason != "name" {
		t.Fatal("ordinary collision was not refused", unverified)
	}
	stale, staleFile := registration1459File(t, connector.Name, connector.Program, connector.Title)
	for _, source := range []string{"self", "operator"} {
		if got := d.publishApplicationV3(ctx, stale, staleFile, source, ""); got.Outcome != wire.ApplicationOutcomeInvalid || got.Reason != "name" {
			t.Fatal("connector-named declaration accepted", source, got)
		}
	}
	out := publishOpenCodeJoinFixture(t, d, manifest, proof)
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	_, rival := registration1459File(t, legacy.Name, registration1459Program("different-helper.exe"), legacy.Title)
	if got := publishOpenCodeJoinFixture(t, d, rival, nil); got.Outcome != wire.ApplicationOutcomeConflict || got.Reason != "name" {
		t.Fatal("a pending join obscured the still-serving legacy name conflict", got)
	}
	const question = "Current OpenCode question"
	if !d.setQuestionForRevision(ctx, legacy.Name, connector.Program, question, out.Revision) {
		t.Fatal("question not persisted")
	}
	legacy.Program = registration1459Program("different-desktop.exe")
	writeOpenCodeJoinFixtureLegacy(t, d, legacy, connector)
	if keepOpenCodeJoinFixture(t, d, connector.Program, question, proof) {
		t.Fatal("stale signed proof authorized a byte-different predecessor")
	}
	after, err := decodeLegacyApplications(readOpenCodeJoinFixture(t, filepath.Join(d.dir, "descriptors.json"), 600<<10))
	if err != nil || !reflect.DeepEqual(after[legacy.Name], legacy) || d.v3.entries[legacy.Name].State != "pending" {
		t.Fatal("changed predecessor did not retain existing authority", after, err)
	}
	if nativecli.AgentDeclarationName(strings.ToUpper(connector.Name)) != "" {
		t.Fatal("declaration mapping accepted a non-roster spelling")
	}
}

func TestOpenCodeLegacyConnectorNamedDeclarationIsManagementOnly(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d, _, connector, _, _ := openCodeJoinFixture(t, state)
	_, file := registration1459File(t, connector.Name, registration1459Program("stale-helper.exe"), "Obsolete declaration")
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	err = d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		next := maps.Clone(d.v3.entries)
		next[connector.Name] = applicationV3Registration{
			Revision: revision, FileRevision: revision, FileHash: applicationV3Hash(raw), State: "enabled", Source: "operator",
		}
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, d.v3.filePath(revision), store.Value{}, raw); err != nil {
			return err
		}
		return d.v3.persistLocked(ctx, next)
	})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	d = registration1459Directory(t, state)
	if _, found, err := d.applicationV3Declaration(ctx, connector.Name); found || err != nil {
		t.Fatal("stale connector declaration served", found, err)
	}
	if d.v3.entries[connector.Name].Revision != revision || !reflect.DeepEqual(d.descriptors[connector.Name], connector) {
		t.Fatal("management entry or existing Apps@2 receiver missing")
	}
	d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if got, err := d.resolveMessageApplication(ctx, connector.Name); err != nil || got != connector.Name {
		t.Fatal("existing Apps@2 receiver was not resolved", got, err)
	}
	legacy := d.descriptors[openCodeBoxApplication]
	writeOpenCodeJoinFixtureLegacy(t, d, legacy)
	if got, err := d.resolveMessageApplication(ctx, connector.Name); got != "" || !errors.Is(err, errMessageApplicationUnknown) {
		t.Fatal("management-only declaration participated in routing", got, err)
	}
	facts, err := d.refreshMessagePartyFacts(ctx)
	if err != nil || len(facts.inputs) != 3 {
		t.Fatal("stale declaration participated in messaging eligibility", facts, err)
	}
	writeOpenCodeJoinFixtureLegacy(t, d, legacy, connector)
	calls := 0
	d.messageBlock = func(context.Context, string) error {
		calls++
		return errors.New("stale declaration must not block its legacy connector")
	}
	if reserved, err := d.reserveMessageV3(ctx, connector.Name, revision, "", nil); reserved || err != nil {
		t.Fatal("old declaration reserved the existing connector", reserved, err)
	}
	d.mu.Lock()
	removed := d.changeApplicationV3Locked(ctx, connector.Name, revision, "", "", "remove", false)
	d.mu.Unlock()
	if !removed || calls != 0 || !reflect.DeepEqual(d.descriptors[connector.Name], connector) {
		t.Fatal("management removal touched the existing connector")
	}
}

func TestOpenCodeLegacyMalformedStageFencesOnlyRollover(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d, legacy, connector, manifest, proof := openCodeJoinFixture(t, state)
	registration1459Publish(t, d, "ordinary", registration1459Program("ordinary.exe"), "Unrelated kept app", "operator", "")
	invalid := []byte("{")
	if err := (store.BoundedFileStore{MaxBytes: declarationJoinStageLimit}).WriteContext(ctx, d.declarationStagePath(openCodeBoxApplication), store.Value{}, invalid); err != nil {
		t.Fatal(err)
	}
	d = registration1459Directory(t, state)
	if _, found, err := d.applicationV3Declaration(ctx, "ordinary"); !found || err != nil {
		t.Fatal("invalid staging affected an unrelated declaration", found, err)
	}
	out := publishOpenCodeJoinFixture(t, d, manifest, proof)
	if out.Outcome != wire.ApplicationOutcomeUnavailable || !reflect.DeepEqual(d.descriptors[legacy.Name], legacy) ||
		!reflect.DeepEqual(d.descriptors[connector.Name], connector) ||
		!bytes.Equal(invalid, readOpenCodeJoinFixture(t, d.declarationStagePath(openCodeBoxApplication), declarationJoinStageLimit)) {
		t.Fatal("invalid staging affected existing authority or was overwritten", out)
	}
}

func TestOpenCodeLegacyStageStaysOutOfInitialProgramPreparation(t *testing.T) {
	ctx := context.Background()
	d, legacy, connector, manifest, proof := openCodeJoinFixture(t, t.TempDir())
	if out := publishOpenCodeJoinFixture(t, d, manifest, proof); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	indexPath := filepath.Join(d.v3.dir, "index.json")
	if raw := readOpenCodeJoinFixture(t, indexPath, applicationV3IndexLimit); raw != nil {
		t.Fatal("fixture no longer exercises first index preparation")
	}
	ref := registrationProgramFile{Revision: strings.Repeat("a", 48), Hash: strings.Repeat("b", 64), Bytes: 1}
	d.mu.Lock()
	err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		return d.v3.prepareProgramFile(ctx, ref)
	})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var index registrationProgramIndex
	raw := readOpenCodeJoinFixture(t, indexPath, applicationV3IndexLimit)
	if err := registrationStrict(raw, &index); err != nil || len(index.Prepared) != 1 || len(index.Entries) != 0 {
		t.Fatal("ordinary prepared index published pending OpenCode", index, err)
	}
	reopened := registration1459Directory(t, filepath.Dir(d.dir))
	if reopened.v3.entries[legacy.Name].State != "pending" || !reflect.DeepEqual(reopened.descriptors[legacy.Name], legacy) ||
		!reflect.DeepEqual(reopened.descriptors[connector.Name], connector) {
		t.Fatal("ordinary preparation recovery changed the OpenCode predecessor or stage")
	}
}

type openCodeJoinFixtureImage struct {
	path string
	file os.FileInfo
}

func (h openCodeJoinFixtureImage) Close() error { return nil }

func (h openCodeJoinFixtureImage) Recheck(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := os.Stat(h.path)
	if err != nil {
		return err
	}
	if !os.SameFile(h.file, current) {
		return errors.New("fixture image occurrence changed")
	}
	return nil
}

func TestOpenCodeLegacyRestartRetiresOnlyWithRecheckedImage(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d, legacy, connector, manifest, proof := openCodeJoinFixture(t, state)
	legacy.Program = filepath.Join(t.TempDir(), "Desktop.exe")
	if err := os.WriteFile(legacy.Program, []byte("first owned fixture image"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := os.Stat(legacy.Program)
	if err != nil {
		t.Fatal(err)
	}
	proof.predecessor, err = legacyDescriptorDigest(legacy)
	if err != nil {
		t.Fatal(err)
	}
	proof.legacy = openCodeJoinFixtureImage{path: legacy.Program, file: first}
	writeOpenCodeJoinFixtureLegacy(t, d, legacy, connector)
	out := publishOpenCodeJoinFixture(t, d, manifest, proof)
	const question = "OpenCode delayed Keep"
	if out.Outcome != wire.ApplicationOutcomeApplied || !d.setQuestionForRevision(ctx, legacy.Name, connector.Program, question, out.Revision) {
		t.Fatal("fixture publication or question", out)
	}
	commit, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	err = d.withRegistrationStorageLocked(ctx, func(descriptors map[string]wire.ApplicationDescriptor) error {
		after, err := retireDeclarationLegacy(descriptors, openCodeBoxApplication)
		if err != nil {
			return err
		}
		entry := d.v3.entries[legacy.Name]
		entry.LegacyJoin.Commit, entry.LegacyJoin.Descriptor = commit, applicationV3Hash(after)
		// Interrupt between writing the verified intent and returning the
		// descriptor replacement to its owner.
		return d.persistDeclarationStageEntryLocked(ctx, openCodeBoxApplication, entry)
	})
	d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	saved := filepath.Join(filepath.Dir(legacy.Program), "former-desktop.exe")
	if err := os.Rename(legacy.Program, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy.Program, []byte("second owned fixture image"), 0o600); err != nil {
		t.Fatal(err)
	}
	d = registration1459Directory(t, state)
	descriptorPath := filepath.Join(d.dir, "descriptors.json")
	before := readOpenCodeJoinFixture(t, descriptorPath, 600<<10)
	if !reflect.DeepEqual(d.descriptors[legacy.Name], legacy) || d.v3.entries[legacy.Name].State != "pending" {
		t.Fatal("mere restart retired the still-present descriptor")
	}
	blocks := 0
	d.messageBlock = func(context.Context, string) error { blocks++; return nil }
	d.mu.Lock()
	messageRemove := d.removeMessageLegacyLocked(ctx, legacy.Name)
	d.mu.Unlock()
	personRemove := d.removeSelfRegistered(ctx, legacy.Name, legacy.Program, question, func() error { blocks++; return nil })
	if messageRemove == nil || personRemove == nil || blocks != 0 ||
		!bytes.Equal(before, readOpenCodeJoinFixture(t, descriptorPath, 600<<10)) {
		t.Fatal("a Remove bypassed the committed Keep's predecessor fence", messageRemove, personRemove, blocks)
	}
	if keepOpenCodeJoinFixture(t, d, connector.Program, question, proof) ||
		!bytes.Equal(before, readOpenCodeJoinFixture(t, descriptorPath, 600<<10)) {
		t.Fatal("same descriptor bytes authorized a replaced image")
	}
	unrelated := wire.ApplicationDescriptor{Name: "other", Program: registration1459Program("other.exe"), Title: "Unrelated Apps@2 app"}
	d.mu.Lock()
	next := maps.Clone(d.descriptors)
	next[unrelated.Name] = unrelated
	err = d.persistLocked(ctx, next)
	d.mu.Unlock()
	if err != nil || !reflect.DeepEqual(d.descriptors[unrelated.Name], unrelated) || !reflect.DeepEqual(d.descriptors[legacy.Name], legacy) {
		t.Fatal("divergent stage blocked an unrelated Apps@2 write", err)
	}
	if err := os.Remove(legacy.Program); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, legacy.Program); err != nil {
		t.Fatal(err)
	}
	if !keepOpenCodeJoinFixture(t, d, connector.Program, question, proof) {
		t.Fatal("verified retry did not complete the original Keep")
	}
	if d.v3.entries[legacy.Name].Revision != commit || !reflect.DeepEqual(d.descriptors[unrelated.Name], unrelated) {
		t.Fatal("verified retry changed revision or unrelated Apps@2 state")
	}
}

func TestOpenCodeFreshDeclarationRequiresExactSelfAndDesktopProof(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	connector := registration1459Program("oa-opencode-integration.exe")
	candidate, manifest := registration1459File(t, openCodeBoxApplication, connector, "OpenCode fixture")
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	held := openCodeJoinFixtureHold{}
	proof := &declarationJoinProof{declaration: applicationV3Hash(encoded), declaring: held, desktop: held}
	missingDesktop := *proof
	missingDesktop.desktop = openCodeJoinFixtureImage{path: filepath.Join(t.TempDir(), "missing.exe")}
	other, otherManifest := registration1459File(t, openCodeBoxApplication, registration1459Program("other-helper.exe"), "Other helper")
	for _, out := range []applicationV3RegistrationChange{
		d.publishApplicationV3WithJoin(ctx, candidate, manifest, "self", "", false, nil),
		d.publishApplicationV3WithJoin(ctx, candidate, manifest, "self", "", false, &missingDesktop),
		d.publishApplicationV3WithJoin(ctx, other, otherManifest, "self", "", false, proof),
		d.publishApplicationV3WithJoin(ctx, candidate, manifest, "operator", "", false, proof),
	} {
		if out.Outcome != wire.ApplicationOutcomeInvalid || out.Reason != "signed_source" {
			t.Fatal("fresh declaration accepted or lost its exact source refusal", out)
		}
	}
	if d.v3.entries[openCodeBoxApplication].Revision != "" {
		t.Fatal("refused fresh declarations reached the ordinary index")
	}
	out := d.publishApplicationV3WithJoin(ctx, candidate, manifest, "self", "", false, proof)
	if out.Outcome != wire.ApplicationOutcomeApplied || d.v3.entries[openCodeBoxApplication].State != "pending" ||
		d.v3.entries[openCodeBoxApplication].LegacyJoin.Predecessor != "" {
		t.Fatal("fresh exact declaration did not use the normal pending publication", out)
	}
}

func TestOpenCodeLegacyRemovalFinishesInterruptedRollover(t *testing.T) {
	for _, path := range []string{"person Remove", "message-bound Remove"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			state := t.TempDir()
			d, legacy, connector, manifest, proof := openCodeJoinFixture(t, state)
			other := wire.ApplicationDescriptor{
				Name: "other", Program: registration1459Program("other.exe"), Title: "Unrelated Apps@2 app",
			}
			writeOpenCodeJoinFixtureLegacy(t, d, legacy, connector, other)
			d = registration1459Directory(t, state)
			staged := publishOpenCodeJoinFixture(t, d, manifest, proof)
			const keepQuestion = "OpenCode Keep during unrelated Remove"
			if staged.Outcome != wire.ApplicationOutcomeApplied ||
				!d.setQuestionForRevision(ctx, legacy.Name, connector.Program, keepQuestion, staged.Revision) {
				t.Fatal("OpenCode declaration did not reach review", staged)
			}

			keeper := d
			if path == "message-bound Remove" {
				// This removal holds the directory mutex across its block
				// callback. A second owner of the same files gives us the
				// same interleaving under the shared native descriptor CAS.
				keeper = registration1459Directory(t, state)
			}
			var committed string
			interruptKeep := func() error {
				if committed != "" {
					t.Fatal("Remove applied its block twice")
				}
				indexWrite := keeper.v3.beforeWrite
				keeper.v3.beforeWrite = func(ctx context.Context, next map[string]applicationV3Registration) error {
					if next[legacy.Name].State == "enabled" {
						return errors.New("fixture interruption after descriptor retirement")
					}
					return indexWrite(ctx, next)
				}
				if keepOpenCodeJoinFixture(t, keeper, connector.Program, keepQuestion, proof) {
					t.Fatal("Keep claimed publication through an interrupted index write")
				}
				keeper.v3.beforeWrite = indexWrite
				if committed = keeper.v3.entries[legacy.Name].LegacyJoin.Commit; committed == "" {
					t.Fatal("Keep left no exact receiving revision")
				}
				current, err := decodeLegacyApplications(readOpenCodeJoinFixture(t, filepath.Join(d.dir, "descriptors.json"), 600<<10))
				if err != nil || current[legacy.Name].Name != "" || !reflect.DeepEqual(current[other.Name], other) {
					t.Fatal("fixture did not hit the exact gap between the two commits", current, err)
				}
				return nil
			}

			switch path {
			case "person Remove":
				const removeQuestion = "Remove the unrelated old application"
				d.mu.Lock()
				err := d.setMarkLocked(ctx, other.Name, selfMark{Program: other.Program, Question: removeQuestion})
				d.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				if err := d.removeSelfRegistered(ctx, other.Name, other.Program, removeQuestion, interruptKeep); err != nil {
					t.Fatal(err)
				}
			case "message-bound Remove":
				d.messageBlock = func(_ context.Context, name string) error {
					if name != other.Name {
						t.Fatalf("Remove tried to block %q", name)
					}
					return interruptKeep()
				}
				operator := rights.Subject{Account: "account", Program: "operator"}
				if out := d.remove(ctx, operator, other.Name); out.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(out)
				}
			}

			// Check the actual files before reopening. A restart is not
			// responsible for repairing either operation or its evidence.
			current, err := decodeLegacyApplications(readOpenCodeJoinFixture(t, filepath.Join(d.dir, "descriptors.json"), 600<<10))
			entry := d.v3.entries[legacy.Name]
			if err != nil || current[legacy.Name].Name != "" || current[other.Name].Name != "" ||
				!reflect.DeepEqual(current[connector.Name], connector) || entry.Revision != committed || entry.State != "enabled" ||
				entry.OwnKeep.Question != keepQuestion || entry.OwnKeep.CommittedRevision != committed ||
				readOpenCodeJoinFixture(t, d.declarationStagePath(openCodeBoxApplication), declarationJoinStageLimit) != nil {
				t.Fatal("Remove and exact OpenCode Keep did not both commit", current, entry, err)
			}
		})
	}
}

// TestRosterDeclarationStagesArePerName (ruling 2026-12-05 batch-2 7(a)):
// each roster declaration has its own stage, <name>-declaration-stage.json,
// and a malformed stage fences only its own declaration. Claude's and
// Codex's declarations register from the operator only.
func TestRosterDeclarationStagesArePerName(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	for name, file := range map[string]string{"opencode": "opencode-declaration-stage.json", "claude": "claude-declaration-stage.json", "codex": "codex-declaration-stage.json"} {
		if got := filepath.Base(d.declarationStagePath(name)); got != file {
			t.Fatalf("%s stages in %s", name, got)
		}
	}
	for _, name := range []string{"claude", "codex"} {
		v, f := registration1459File(t, name, registration1459Program("oa-"+name+"-integration.exe"), "Agent")
		if out := d.publishApplicationV3(ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeInvalid || out.Reason != "name" {
			t.Fatalf("self registration under %s: %+v", name, out)
		}
	}
	if err := (store.BoundedFileStore{MaxBytes: declarationJoinStageLimit}).WriteContext(ctx, d.declarationStagePath("claude"), store.Value{}, []byte("{")); err != nil {
		t.Fatal(err)
	}
	d = registration1459Directory(t, state)
	v, f := registration1459File(t, "claude", registration1459Program("oa-claude-integration.exe"), "Claude")
	if out := d.publishApplicationV3(ctx, v, f, "operator", ""); out.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatalf("a malformed claude stage did not fence claude: %+v", out)
	}
	registration1459Publish(t, d, "codex", registration1459Program("oa-codex-integration.exe"), "Codex", "operator", "")
	if !bytes.Equal(readOpenCodeJoinFixture(t, d.declarationStagePath("claude"), declarationJoinStageLimit), []byte("{")) {
		t.Fatal("the malformed claude stage was overwritten")
	}
}
