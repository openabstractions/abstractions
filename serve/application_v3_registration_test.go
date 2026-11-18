package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// These fixtures exercise persistence through real raw CAS and native files.
// Synthetic code provenance supplies no signed native positive or trust claim.
func registration1459Program(name string) string {
	return filepath.Join(os.TempDir(), "Registration1459-fixture", name)
}

func registration1459Decoder(raw []byte, program string, _ *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
	var v wire.ApplicationDescriptor
	err := json.Unmarshal(raw, &v)
	if err != nil || !validApplicationDescriptor(v) || v.Program != program {
		return v, "", errors.New("fixture manifest")
	}
	return v, applicationV3Hash(raw), nil
}

func registration1459Directory(t *testing.T, state string) *applicationDirectory {
	t.Helper()
	d, err := openTestApplications(state, "account", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := d.attachApplicationV3(context.Background(), registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	d.operator = func(p string) bool { return p == "operator" }
	// The applications host closes its directory's image verdict store at
	// Close; this directory has no host. A folder watch the store keeps
	// otherwise outlives the test, and in a synctest bubble its reporter,
	// parked in a system call, keeps the bubble from ever exiting.
	t.Cleanup(d.agentImages.close)
	return d
}

func TestApplicationV3DeclaredRoleProjectionCommitReloadAndRemoval(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	// The production decoder reads the validated Manifest.ScriptHost; this
	// inert storage fixture uses its existing title field as that pure bit.
	d.roleDecode = func(raw []byte, _ string) (bool, error) {
		var v wire.ApplicationDescriptor
		err := json.Unmarshal(raw, &v)
		return v.Title == "Host", err
	}
	if d.roles.Load() != nil {
		t.Fatal("unattached role owner looked available")
	}
	if err := d.refreshRoles(ctx); err != nil {
		t.Fatal(err)
	}
	if roles := d.roles.Load(); roles == nil || len(roles.hosts) != 0 {
		t.Fatal("verified empty", roles)
	}
	program := registration1459Program("role.exe")
	revision := registration1459Publish(t, d, "role", program, "Host", "operator", "")
	if roles := d.roles.Load(); roles == nil || len(roles.hosts) != 1 || roles.hosts[0].FileKey == "" {
		t.Fatal("host publication", roles)
	}
	old := d.roles.Load()
	revision = registration1459Publish(t, d, "role", program, "Ordinary", "operator", revision)
	if roles := d.roles.Load(); roles == nil || len(roles.hosts) != 0 || len(old.hosts) != 1 {
		t.Fatal("false update or immutable prior view", roles)
	}
	registration1459Publish(t, d, "alias", program, "Host", "operator", "")
	if roles := d.roles.Load(); roles == nil || len(roles.hosts) != 1 {
		t.Fatal("true alias", roles)
	}
	// A failed callback and a corrupt reload invalidate the complete view.
	d.mu.Lock()
	err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return errors.New("failed commit") })
	d.mu.Unlock()
	if err == nil || d.roles.Load() != nil {
		t.Fatal("failed commit retained safe-looking facts")
	}
	if err := d.refreshRoles(ctx); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(d.v3.dir, "index.json")
	bytes, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	// A corrupt index is set aside with every record; the reload grants
	// nothing from it (registry_v3_set_aside.go).
	if err := d.refreshRoles(ctx); err != nil || d.roles.Load() == nil || len(d.roles.Load().hosts) != 0 || len(d.v3.entries) != 0 {
		t.Fatal("corrupt reload retained facts", err)
	}
	items, _ := setAsideItems(setAsideFolder(d.v3.dir))
	if len(items) != 1 {
		t.Fatal("the corrupt index was not set aside", items)
	}
	// The version that reads the index takes it back at its start.
	if err := os.WriteFile(filepath.Join(items[0], "index.json"), bytes, 0600); err != nil {
		t.Fatal(err)
	}
	d.v3.restorePending = true
	if err := d.refreshRoles(ctx); err != nil {
		t.Fatal(err)
	}
	aliasRevision := d.v3.entries["alias"].Revision
	s := rights.Subject{Account: "account", Program: "operator"}
	if got := d.changeApplicationV3(ctx, s, "alias", aliasRevision, "remove"); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	if roles := d.roles.Load(); roles == nil || len(roles.hosts) != 0 {
		t.Fatal("remove", roles)
	}
	_ = revision
}

func TestApplicationV3DeclaredRoleExternalCommitReachesQuietAndAnswerUse(t *testing.T) {
	ctx := context.Background()
	f := newAnswererFixture(t)
	f.enroll(t, f.answerer)
	question := f.ask(t, f.comfy, "abstraction.model/lookup", "hf")
	state := t.TempDir()
	first := registration1459Directory(t, state)
	second := registration1459Directory(t, state)
	decodeRole := func(raw []byte, _ string) (bool, error) {
		var v wire.ApplicationDescriptor
		err := json.Unmarshal(raw, &v)
		return v.Title == "Host", err
	}
	first.roleDecode, second.roleDecode = decodeRole, decodeRole
	if err := first.refreshRoles(ctx); err != nil {
		t.Fatal(err)
	}
	f.a.rights.applications = first
	f.a.rights.policy.RefreshMetaHolder = first.refreshRoles
	revision := registration1459Publish(t, second, "external", f.answerer.Program, "Host", "operator", "")
	// No intervening Applications read may be required for a current quiet
	// query or actual answer-use to observe the committed conservative veto.
	got := f.a.rights.policy.ExplainForContext(ctx, f.answerer, asks.AnswerAction, rightspolicy.MetaScopeApps)
	if got.Outcome != rights.DecisionOutcomeForbidden || got.PolicyRevision != "" || got.Source != nil {
		t.Errorf("external commit quiet query: %+v", got)
	}
	if f.answerable(f.me(), question, "allow") {
		t.Error("external commit still answered through retained enrollment")
	}
	// Independent operations share their original parent, never the returned
	// preparation context. A later false and true each reach the next operation.
	revision = registration1459Publish(t, second, "external", f.answerer.Program, "Ordinary", "operator", revision)
	if got := f.a.rights.policy.ExplainForContext(ctx, f.answerer, asks.AnswerAction, rightspolicy.MetaScopeApps); got.Outcome != rights.DecisionOutcomePermitted {
		t.Fatal("same parent false update", got)
	}
	registration1459Publish(t, second, "external", f.answerer.Program, "Host", "operator", revision)
	if f.answerable(f.me(), question, "allow") {
		t.Error("independent answer-use missed later true without a preceding quiet query")
	}
}

// A cancelled reload answers unavailable and leaves the published roles for
// the next caller.
func TestApplicationV3DeclaredRoleCancelledOuterReloadKeepsPublishedRoles(t *testing.T) {
	f := newAnswererFixture(t)
	d := registration1459Directory(t, t.TempDir())
	d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := d.refreshRoles(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.a.rights.applications = d
	entered := make(chan struct{})
	f.a.rights.policy.RefreshMetaHolder = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return d.refreshRoles(ctx)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan rights.DecisionExplanation, 1)
	go func() {
		done <- f.a.rights.policy.ExplainForContext(ctx, f.answerer, asks.AnswerAction, rightspolicy.MetaScopeApps)
	}()
	<-entered
	cancel()
	select {
	case got := <-done:
		if got.Outcome != rights.DecisionOutcomeUnavailable || got.PolicyRevision != "" || got.Source != nil || d.roles.Load() == nil {
			t.Fatal("cancelled refresh answered or dropped the published roles", got)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled refresh did not join")
	}
}

func registration1459File(t *testing.T, name, program, title string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	v := wire.ApplicationDescriptor{Name: name, Program: program, Title: title}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return v, applicationV3ManifestFile{Raw: raw, Digest: applicationV3Hash(raw), Source: applicationV3Source{Program: program, FileKey: applicationV3Hash([]byte(program)), Code: identity.Code{Trusted: true, Subject: "synthetic test provenance"}, Proof: identity.ProofBound}}
}

func TestApplicationV3RegistrationRetainedIdentityUsesCapturedKeys(t *testing.T) {
	_, f := registration1459File(t, "captured", registration1459Program("absent.exe"), "Captured")
	alias := f.Source
	alias.Program = registration1459Program("also-absent.exe")
	if !f.Source.valid() || !alias.valid() || !f.Source.sameProgram(alias) {
		t.Fatal("captured identity must remain usable as provenance without reopening absent programs")
	}
	alias.FileKey = "different-captured-key"
	if f.Source.sameProgram(alias) {
		t.Fatal("distinct captured identities matched")
	}
}

func registration1459SetRaw(t *testing.T, f *applicationV3ManifestFile, v wire.ApplicationDescriptor) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	f.Raw = raw
	f.Digest = applicationV3Hash(raw)
}

func registration1459Publish(t *testing.T, d *applicationDirectory, name, program, title, source, revision string) string {
	t.Helper()
	v, f := registration1459File(t, name, program, title)
	out := d.publishApplicationV3(context.Background(), v, f, source, revision)
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("publish: %+v", out)
	}
	return d.v3.entries[name].Revision
}

func TestApplicationV3RegistrationRestartAndLegacyFence(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	revision := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	reopened := registration1459Directory(t, state)
	if reopened.v3.entries["native"].Revision != revision || reopened.descriptors["native"].Title != "Native" {
		t.Fatal("restart lost projection/revision")
	}
	if len(reopened.v3.files["native"].Raw) == 0 {
		t.Fatal("raw missing")
	}
	b, err := cas.ReadLimit(filepath.Join(d.dir, "descriptors.json"), 600<<10)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "native") {
		t.Fatal("@3 data leaked into legacy store")
	}
	s := rights.Subject{Account: "account", Program: "operator"}
	if out := reopened.remove(ctx, s, "native"); out.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatalf("legacy remove: %+v", out)
	}
	if out := reopened.addDescriptor(ctx, wire.ApplicationDescriptor{Name: "native", Program: registration1459Program("other.exe"), Title: "Other"}, nil); out.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatalf("legacy add: %+v", out)
	}
	if out := reopened.activateInSession(ctx, s, "session", "native"); out.Outcome != wire.ApplicationActivationOutcomeDisabled {
		t.Fatalf("legacy activation: %+v", out)
	}
}

func TestApplicationV3RegistrationLegacyCreateCollision(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	v := wire.ApplicationDescriptor{Name: "legacy", Program: registration1459Program("legacy.exe"), Title: "Legacy"}
	if out := d.addDescriptor(ctx, v, nil); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	native, f := registration1459File(t, "legacy", registration1459Program("native.exe"), "Native")
	if out := d.publishApplicationV3(ctx, native, f, "operator", ""); out.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatal(out)
	}
	if len(d.v3.entries) != 0 || d.descriptors["legacy"].Program != v.Program {
		t.Fatal("collision mutated state")
	}
}

func TestApplicationV3RegistrationTwoOwnersSharedCapacity(t *testing.T) {
	for _, first := range []string{"legacy", "v3"} {
		t.Run(first, func(t *testing.T) {
			ctx := context.Background()
			state := t.TempDir()
			a := registration1459Directory(t, state)
			for i := 0; i < 63; i++ {
				if out := a.addDescriptor(ctx, wire.ApplicationDescriptor{Name: fmt.Sprintf("app%d", i), Program: registration1459Program(fmt.Sprintf("program%d.exe", i)), Title: "App"}, nil); out.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(out)
				}
			}
			b := registration1459Directory(t, state)
			v, f := registration1459File(t, "native", registration1459Program("native.exe"), "Native")
			legacy := wire.ApplicationDescriptor{Name: "last", Program: registration1459Program("last.exe"), Title: "Last"}
			if first == "legacy" {
				if out := a.addDescriptor(ctx, legacy, nil); out.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(out)
				}
				if out := b.publishApplicationV3(ctx, v, f, "operator", ""); out.Outcome == wire.ApplicationOutcomeApplied {
					t.Fatal("65th admitted")
				}
			} else {
				if out := b.publishApplicationV3(ctx, v, f, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(out)
				}
				if out := a.addDescriptor(ctx, legacy, nil); out.Outcome == wire.ApplicationOutcomeApplied {
					t.Fatal("65th admitted")
				}
			}
			reopened := registration1459Directory(t, state)
			if len(reopened.descriptors) != 64 {
				t.Fatalf("count=%d", len(reopened.descriptors))
			}
		})
	}
}

func TestApplicationV3RegistrationRetainedCorruptionAndOrphan(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	r := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	// A crash before index publication leaves inert immutable bytes.
	_, orphan := registration1459File(t, "orphan", registration1459Program("orphan.exe"), "Orphan")
	encoded, _ := json.Marshal(orphan)
	orphanPath := filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json")
	if err := os.WriteFile(orphanPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphanPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("bounded recovery did not reclaim orphan", err)
	}
	if err := os.WriteFile(d.v3.filePath(r), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	// The corrupt entry is set aside and the directory serves without it.
	if err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, kept := d.v3.entries["native"]; kept {
		t.Fatal("corrupt retained bytes accepted")
	}
	if b, _ := setAsideFile(t, setAsideFolder(d.v3.dir), filepath.Base(d.v3.filePath(r))); string(b) != "corrupt" {
		t.Fatal("the corrupt bytes changed when they were set aside", string(b))
	}
	if got := d.changeApplicationV3(ctx, rights.Subject{Account: "account", Program: "operator"}, "native", r, "enabled"); got.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("corruption promoted")
	}
}

func TestApplicationV3RegistrationPublicationInterruptedBeforeIndex(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	r1 := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "First", "operator", "")
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- cas.ChangeLimitContext(ctx, filepath.Join(d.v3.dir, "index.json"), applicationV3IndexLimit, func(b []byte) ([]byte, error) { close(entered); <-release; return b, nil })
	}()
	<-entered
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	v, f := registration1459File(t, "native", registration1459Program("native.exe"), "Second")
	out := d.publishApplicationV3(short, v, f, "operator", r1)
	cancel()
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if out.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatalf("interrupted index write: %+v", out)
	}
	reopened := registration1459Directory(t, state)
	if reopened.v3.entries["native"].Revision != r1 || reopened.descriptors["native"].Title != "First" {
		t.Fatal("prepublication bytes promoted or old record lost")
	}
}

func TestApplicationV3RegistrationOrphanAdmissionAndRecovery(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"unexpected", "malformed", "hardlink", "overbound"} {
		t.Run(kind, func(t *testing.T) {
			d := registration1459Directory(t, t.TempDir())
			r := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "First", "operator", "")
			_, f := registration1459File(t, "orphan", registration1459Program("orphan.exe"), "Orphan")
			b, _ := json.Marshal(f)
			p := filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json")
			switch kind {
			case "unexpected":
				p = filepath.Join(d.v3.dir, "unowned.bin")
			case "malformed":
				b = []byte("unknown bytes")
			case "hardlink":
				outside := filepath.Join(t.TempDir(), "protected.json")
				if err := os.WriteFile(outside, b, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(outside, p); err != nil {
					t.Fatal(err)
				}
			case "overbound":
				for i := 0; i <= registrationDirectoryEntryLimit; i++ {
					if err := os.WriteFile(filepath.Join(d.v3.dir, fmt.Sprintf("%048x.json.lock", i)), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if kind != "hardlink" && kind != "overbound" {
				if err := os.WriteFile(p, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadDir(d.v3.dir)
			v, next := registration1459File(t, "native", registration1459Program("native.exe"), "Second")
			got := d.publishApplicationV3(ctx, v, next, "operator", r)
			if kind == "overbound" {
				if got.Outcome != wire.ApplicationOutcomeUnavailable {
					t.Fatal("unsafe inventory admitted", got)
				}
				if after, _ := os.ReadDir(d.v3.dir); len(before) != len(after) {
					t.Fatal("refusal changed inventory")
				}
				return
			}
			// A file the folder may not hold is set aside unchanged, and
			// the registration goes on without it.
			if got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal("one unsafe file refused the registration", got)
			}
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the unsafe file stayed in the registrations folder", err)
			}
			if kept, _ := setAsideFile(t, setAsideFolder(d.v3.dir), filepath.Base(p)); !bytes.Equal(kept, b) {
				t.Fatal("the unsafe file changed when it was set aside")
			}
		})
	}
}

func TestApplicationV3RegistrationSnapshotSurvivesOtherOwnerReclamation(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	a := registration1459Directory(t, state)
	r := registration1459Publish(t, a, "native", registration1459Program("native.exe"), "First", "operator", "")
	b := registration1459Directory(t, state)
	entered, release := make(chan struct{}), make(chan struct{})
	a.decide = func(context.Context, rights.Subject, string, string) (bool, error) {
		close(entered)
		<-release
		return true, nil
	}
	finished := make(chan []applicationV3RegistrationView, 1)
	go func() {
		views, _, _, _ := a.applicationV3Snapshot(ctx, rights.Subject{Account: "account", Program: "reader"}, "native")
		finished <- views
	}()
	<-entered // The storage callback has captured the raw manifest and released CAS.
	registration1459Publish(t, b, "native", registration1459Program("native.exe"), "Second", "operator", r)
	if err := b.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.v3.filePath(r)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old file not retired", err)
	}
	close(release)
	views := <-finished
	if len(views) != 1 || views[0].Revision != r || !bytes.Contains(views[0].Raw, []byte("First")) {
		t.Fatal("promised snapshot lost captured bytes", views)
	}
}

func TestApplicationV3RegistrationBoundsUnknownAndPrecedence(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	v, f := registration1459File(t, "native", registration1459Program("native.exe"), "Native")
	if out := d.publishApplicationV3(ctx, v, f, "operator", "nonexistent"); out.Outcome != wire.ApplicationOutcomeUnknown {
		t.Fatal(out)
	}
	oversized := f
	oversized.Raw = make([]byte, 262145)
	if out := d.publishApplicationV3(ctx, v, oversized, "operator", ""); out.Outcome != wire.ApplicationOutcomeInvalid {
		t.Fatal(out)
	}
	oversized = f
	oversized.Source.Code.Subject = strings.Repeat("x", applicationV3ManifestFileLimit)
	if out := d.publishApplicationV3(ctx, v, oversized, "operator", ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("oversize encoded manifest published")
	}
	if len(d.v3.entries) != 0 {
		t.Fatal("refusal mutated index")
	}
	r := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	if out := d.publishApplicationV3(ctx, v, f, "self", r); out.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal("self overwrote operator", out)
	}
	if out := d.publishApplicationV3(ctx, v, f, "operator", "stale"); out.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatal(out)
	}
}

func TestApplicationV3RegistrationCrossOwnerRemovalRefreshesProjection(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	a := registration1459Directory(t, state)
	r := registration1459Publish(t, a, "native", registration1459Program("native.exe"), "Native", "operator", "")
	b := registration1459Directory(t, state)
	if out := b.changeApplicationV3(ctx, rights.Subject{Account: "account", Program: "operator"}, "native", r, "remove"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	if out := a.addDescriptor(ctx, wire.ApplicationDescriptor{Name: "legacy", Program: registration1459Program("legacy.exe"), Title: "Legacy"}, nil); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	if _, ok := a.descriptors["native"]; ok {
		t.Fatal("removed @3 projection survived fresh CAS mutation")
	}
}

func TestApplicationV3RegistrationStateCASAdvancesRevision(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	a := registration1459Directory(t, state)
	r := registration1459Publish(t, a, "native", registration1459Program("native.exe"), "Native", "operator", "")
	b := registration1459Directory(t, state)
	operator := rights.Subject{Account: "account", Program: "operator"}
	first := a.changeApplicationV3(ctx, operator, "native", r, "disabled")
	if first.Outcome != wire.ApplicationOutcomeApplied || first.Revision == "" || first.Revision == r {
		t.Fatalf("state change did not advance revision: %+v", first)
	}
	if second := b.changeApplicationV3(ctx, operator, "native", r, "enabled"); second.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("stale second state writer applied")
	}
	reopened := registration1459Directory(t, state)
	if reopened.v3.entries["native"].State != "disabled" || reopened.v3.entries["native"].Revision != first.Revision || reopened.v3.entries["native"].FileRevision != r {
		t.Fatal("state revision or immutable raw reference changed incorrectly")
	}
}

func TestApplicationV3RegistrationEqualKeptInputPreservesRevision(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	notifications := 0
	d.registeredSelf = func(string) { notifications++ }
	d.askKeep = func(string) error { notifications++; return nil }
	v, f := registration1459File(t, "native", registration1459Program("native.exe"), "Native")
	first := d.publishApplicationV3(ctx, v, f, "self", "")
	if first.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(first)
	}
	current := d.v3.entries["native"].Revision
	changed := d.changed
	replay := d.publishApplicationV3(ctx, v, f, "self", current)
	if replay.Outcome != wire.ApplicationOutcomeApplied || replay.Revision != current || d.v3.entries["native"].State != "enabled" || d.changed != changed || notifications != 1 { // notified once, asked nothing
		t.Fatal("equal input changed approval/generation", replay, notifications)
	}
}

func TestApplicationV3RegistrationCommandAndObserveReadOwners(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { return false, nil }
	subject := rights.Subject{Account: "account", Program: "reader"}
	view, found, err := d.applicationV3Declaration(ctx, "native")
	if err != nil || !found {
		t.Fatal("internal declaration unavailable before rights", err)
	}
	view.Raw[0] = 'X'
	again, _, err := d.applicationV3Declaration(ctx, "native")
	if err != nil || again.Raw[0] == 'X' {
		t.Fatal("declaration exposed mutable store bytes")
	}
	d.decide = func(_ context.Context, _ rights.Subject, action, _ string) (bool, error) {
		return action == "abstraction.facade/command.read", nil
	}
	observed, _, _, out := d.applicationV3Snapshot(ctx, subject, "")
	if out != wire.ApplicationOutcomePage || len(observed) != 0 {
		t.Fatal("Observe bypassed application.read")
	}
	commands, _, _, out := d.applicationV3SnapshotForAction(ctx, subject, "", "abstraction.facade/command.read")
	if out != wire.ApplicationOutcomePage || len(commands) != 1 {
		t.Fatal("command.read-only caller lost declarations")
	}
	if _, _, _, out := d.applicationV3SnapshotForAction(ctx, subject, "", "abstraction.facade/command.write"); out != wire.ApplicationOutcomeForbidden {
		t.Fatal("arbitrary action admitted")
	}
}
