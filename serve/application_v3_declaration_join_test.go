package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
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

