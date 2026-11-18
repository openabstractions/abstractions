package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestPanelRegistrationAuthorizationRechecksTheCapturedCall(t *testing.T) {
	disconnected := errors.New("fixture connection closed")
	peer, different := &identity.Peer{}, &identity.Peer{}
	for _, test := range []struct {
		name        string
		current     *identity.Peer
		currentErr  error
		cancelFirst bool
		cancelWhile bool
		wantErr     error
	}{
		{name: "same peer", current: peer},
		{name: "different peer", current: different},
		{name: "closed call", currentErr: disconnected, wantErr: disconnected},
		{name: "expired before recheck", current: peer, cancelFirst: true, wantErr: context.Canceled},
		{name: "expired during recheck", current: peer, cancelWhile: true, wantErr: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var rechecks int
			authorize := panelRegistrationAuthorization(ctx, func() (*identity.Peer, error) {
				rechecks++
				if test.cancelWhile {
					cancel()
				}
				return test.current, test.currentErr
			}, peer)
			if test.cancelFirst {
				cancel()
			}
			err := authorize()
			if test.current == different {
				if err == nil {
					t.Fatal("a different peer passed")
				}
			} else if !errors.Is(err, test.wantErr) {
				t.Fatalf("recheck error %v, want %v", err, test.wantErr)
			}
			want := 1
			if test.cancelFirst {
				want = 0
			}
			if rechecks != want {
				t.Fatalf("checked the connection %d times, want %d", rechecks, want)
			}
		})
	}
}

func TestNativePanelRegistrationKeepsPersonRulesAndRemovalReceipts(t *testing.T) {
	// The caller budget covers setup, framed registration and the saved receipt checks.
	const registrationFixtureBudget = 15 * time.Second
	if !statusTransportProvesProgram(t) {
		t.Skip("the local transport cannot prove the fixture program")
	}
	// This test binary is the Panel, and a Panel image needs a persistent file
	// identity. A binary that go test built on tmpfs, such as a tmpfs /tmp,
	// has none.
	if exe, err := os.Executable(); err == nil {
		if held, err := fileid.Open(t.Context(), fileid.Self, identity.NormalizeSubjectProgram(exe), fileid.Options{Links: fileid.RefuseLinks}); err == nil {
			durable := held.FileID().Durability() == fileid.Persistent
			held.Close()
			if !durable {
				t.Skip("the test binary is on a volume without persistent file identities")
			}
		}
	}
	for _, mode := range []string{"new", "prior without receipts", "operator without Panel proof"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), registrationFixtureBudget)
			defer cancel()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			panel := rwire.Subject{Account: r.owner, Program: identity.NormalizeSubjectProgram(exe)}
			r.panels.close()
			if mode != "operator without Panel proof" {
				image, err := openPanelImage(ctx, fileid.Self, panel.Program, fileid.RefuseLinks)
				if err != nil {
					t.Fatal(err)
				}
				r.panels = panelRoster{images: []fileid.Handle{image}, imagePaths: []string{panel.Program}}
			}
			r.operators = []string{filepath.Join(t.TempDir(), "runtime.exe"), panel.Program}
			if err := r.install([]string{ActionApplicationManage, ActionApplicationRead, ActionApplicationActivate}, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(panel, ActionApplicationManage, "account", true); err != nil {
				t.Fatal(err)
			}
			d, err := openTestApplications(t.TempDir(), r.owner, func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
				return r.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			entry := wire.ApplicationDescriptor{
				Name: "example", Title: "Example", Program: filepath.Join(t.TempDir(), "fixture.exe"),
			}
			if mode == "prior without receipts" {
				if got := d.addDescriptor(ctx, entry, nil); got.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(got)
				}
			}
			endpoint := fullEndpoint(t, "panel-rules-"+d.epoch[:12])
			h, err := listenApplications(endpoint, d, r.owner, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			h.registrationRights = r
			finished := make(chan error, 1)
			go func() { finished <- h.Serve(ctx) }()
			defer func() {
				cancel()
				if err := h.Close(); err != nil {
					t.Error(err)
				}
				// Close joins the listener. Allow one second for Serve's return to be scheduled.
				const fixtureJoinBudget = time.Second
				select {
				case err := <-finished:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(fixtureJoinBudget):
					t.Error("the fixture Applications host did not join")
				}
			}()
			expect := runtimeExpectation(t)
			c := wire.NewApplicationsClient(listen.FrameClient{Endpoint: endpoint, Server: &expect, Timeout: time.Second, MaxFrame: 1 << 20}.WithContext(ctx))
			readFile := func(path string) []byte {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			before, markerBefore := readFile(r.path), readFile(r.marker)
			if got, err := c.Register(entry); err != nil || got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got, err)
			}
			if mode != "new" {
				if !samePersonRules(before, readFile(r.path)) || !bytes.Equal(markerBefore, readFile(r.marker)) {
					t.Fatal("an existing entry or ordinary operator changed Panel permissions")
				}
				return
			}
			resource := "app:" + entry.Name
			for _, action := range []string{ActionApplicationRead, ActionApplicationActivate} {
				got := r.policy.ReadRule(panel, action, resource)
				if got.Record == nil || !got.Record.Rule.Permit || got.Record.SetBy != r.self() || got.Record.Why != registeredPanelWhy {
					t.Fatalf("%s after native Register: %+v", action, got.Record)
				}
				if !containsPermissionReceipt(readMarker(t, r).Applied, appliedRule{panel.Program, action, resource}) {
					t.Fatalf("%s has no automatic receipt", action)
				}
			}
			page, err := c.Observe("", 0)
			if err != nil || page.Outcome != wire.ApplicationOutcomePage || len(page.Applications) != 1 ||
				page.Applications[0].Descriptor.Name != entry.Name {
				t.Fatal(page, err)
			}
			if err := r.policy.Set(panel, ActionApplicationRead, resource, false); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Revoke(panel, ActionApplicationActivate, resource); err != nil {
				t.Fatal(err)
			}
			before, markerBefore = readFile(r.path), readFile(r.marker)
			entry.Title = "Updated example"
			if got, err := c.Register(entry); err != nil || got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got, err)
			}
			if !samePersonRules(before, readFile(r.path)) || !bytes.Equal(markerBefore, readFile(r.marker)) {
				t.Fatal("an update changed saved permissions or receipts")
			}
			if got, err := c.Remove(entry.Name); err != nil || got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got, err)
			}
			if !samePersonRules(before, readFile(r.path)) || !bytes.Equal(markerBefore, readFile(r.marker)) {
				t.Fatal("removal changed saved permissions or receipts without matched message permits")
			}
			if got, err := c.Register(entry); err != nil || got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got, err)
			}
			if !samePersonRules(before, readFile(r.path)) || !bytes.Equal(markerBefore, readFile(r.marker)) {
				t.Fatal("reinstall changed the person's Block or restored the removed permit")
			}
		})
	}
}

func TestPanelRegistrationExactReceiptAdmission(t *testing.T) {
	for _, mode := range []string{"saved receipt", "missing marker", "invalid marker", "incomplete marker", "marker at capacity", "move hold"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{ActionApplicationRead, ActionApplicationActivate}, nil); err != nil {
				t.Fatal(err)
			}
			rules := r.permissionRules(filepath.Join(t.TempDir(), "panel.exe"), []installationRule{
				{ActionApplicationRead, "app:example"},
				{ActionApplicationActivate, "app:example"},
			})
			read, activate := rules[0], rules[1]
			var rightsBefore []byte
			if mode != "saved receipt" {
				if err := r.policy.Set(read.Subject, read.Action, read.Resource, false); err != nil {
					t.Fatal(err)
				}
				var err error
				rightsBefore, err = os.ReadFile(r.path)
				if err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "saved receipt":
				if err := r.writeMarkerContext(ctx, defaultsMarker{Applied: []appliedRule{automaticPermissionTarget(read)}}); err != nil {
					t.Fatal(err)
				}
			case "missing marker":
				if err := os.Remove(r.marker); err != nil {
					t.Fatal(err)
				}
			case "invalid marker":
				if err := os.WriteFile(r.marker, []byte("fixture invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			case "incomplete marker":
				data := []byte(`{"profile":"` + defaultsMarkerProfile + `"}`)
				if err := os.WriteFile(r.marker, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "marker at capacity":
				data, err := markerBytes(nil)
				if err != nil {
					t.Fatal(err)
				}
				data = append(data, bytes.Repeat([]byte{' '}, maxDefaultsMarker-len(data))...)
				if err := os.WriteFile(r.marker, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "move hold":
				r.automaticReceipts.moveBlocked.Store(&installationReceiptHold{programs: []string{read.Subject.Program}})
			}
			before, markerErr := os.ReadFile(r.marker)
			markerInfo, statErr := os.Stat(r.marker)
			if statErr != nil && !os.IsNotExist(statErr) {
				t.Fatal(statErr)
			}
			available, err := r.ensureAutomaticPermissionState(ctx, rules, rights.RuleEdit{By: r.self(), Why: registeredPanelWhy, Exact: true}, ctx.Err)
			want := mode == "saved receipt"
			if err != nil || available != want {
				t.Fatalf("available %t, err %v, want %t", available, err, want)
			}
			gotRead := r.policy.ReadRule(read.Subject, read.Action, read.Resource)
			gotActivate := r.policy.ReadRule(activate.Subject, activate.Action, activate.Resource)
			if want {
				if gotRead.Outcome != rwire.RuleReadOutcomeUnknown || gotActivate.Record == nil || !gotActivate.Record.Rule.Permit {
					t.Fatalf("saved receipt did not skip just its target: read %+v activate %+v", gotRead, gotActivate)
				}
				return
			}
			if gotRead.Record == nil || gotRead.Record.Rule.Permit || gotActivate.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("marker refusal changed access: read %+v activate %+v", gotRead, gotActivate)
			}
			after, err := os.ReadFile(r.marker)
			if !bytes.Equal(before, after) || os.IsNotExist(markerErr) != os.IsNotExist(err) || err != nil && !os.IsNotExist(err) {
				t.Fatalf("receipt refusal changed marker: before %v after %v", markerErr, err)
			}
			if markerInfo != nil {
				finalInfo, err := os.Stat(r.marker)
				if err != nil || !os.SameFile(markerInfo, finalInfo) || !markerInfo.ModTime().Equal(finalInfo.ModTime()) {
					t.Fatalf("receipt refusal rewrote the marker: %v", err)
				}
			}
			rightsAfter, err := os.ReadFile(r.path)
			if err != nil || !bytes.Equal(rightsBefore, rightsAfter) || r.automaticReceipts.pending.Load() != nil {
				t.Fatalf("receipt refusal wrote Rights or kept an automatic result: %v", err)
			}
		})
	}
}

func TestRuntimeAutomaticPermissionAdoptionKeepsUnprovedLegacyTargetsHeld(t *testing.T) {
	for _, prior := range []bool{false, true} {
		name := "fresh"
		if prior {
			name = "unproved prior registrations"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			actions := []string{ActionInventoryProvide, resourceservice.ActionHold}
			if prior {
				if err := r.install(actions, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.beginAutomaticPermissionAdoption(ctx)
			if err := r.install(actions, nil); err != nil {
				t.Fatal(err)
			}
			rules := r.permissionRules(filepath.Join(t.TempDir(), "provider.exe"), []installationRule{
				{ActionInventoryProvide, ResourceStore("before-adoption")},
				{resourceservice.ActionHold, ResourceCard("0")},
				{resourceservice.ActionHold, resourceservice.ResourceAwake},
				{resourceservice.ActionHold, resourceMemory},
			})
			if err := r.ensureAutomaticPermissions(ctx, rules, rights.RuleEdit{By: r.self(), Why: providerAddWhy}); err != nil {
				t.Fatal(err)
			}
			for i, rule := range rules {
				want := rwire.RuleReadOutcomeFound
				if prior && i < 3 {
					want = rwire.RuleReadOutcomeUnknown
				}
				if read := r.policy.ReadRule(rule.Subject, rule.Action, rule.Resource); read.Outcome != want {
					t.Fatalf("automatic rule on %s: %v, want %v", rule.Resource, read.Outcome, want)
				}
			}
			if marker := readMarker(t, r); slices.Contains(marker.Applied, automaticPermissionAdoption) == prior {
				t.Fatal("the adoption marker did not distinguish the fresh and unproved state")
			}
		})
	}
}

func TestAutomaticRemovalSurvivesAMarkerSaveFailure(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{ActionInventoryProvide}, nil); err != nil {
		t.Fatal(err)
	}
	empty, err := os.ReadFile(r.marker)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "inventory.exe")
	rules := r.permissionRules(program, []installationRule{{ActionInventoryProvide, ResourceStore("removed")}})
	edit := rights.RuleEdit{By: r.self(), Why: providerAddWhy}
	if err := r.ensureAutomaticPermissions(ctx, rules, edit); err != nil {
		t.Fatal(err)
	}
	first := rules[0]
	if got := r.policy.ReadRule(first.Subject, first.Action, first.Resource); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("automatic permit was not written: %v", got.Outcome)
	}
	if err := os.Remove(r.marker); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Revoke(first.Subject, first.Action, first.Resource); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.ReadRule(first.Subject, first.Action, first.Resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("marker failure changed Remove's result: %v", got.Outcome)
	}
	control := first
	control.Resource = ResourceStore("new")
	if err := r.ensureAutomaticPermissions(ctx, append(rules, control), edit); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.marker); !os.IsNotExist(err) {
		t.Fatalf("automatic permission handling recreated the missing marker: %v", err)
	}
	if got := r.policy.ReadRule(control.Subject, control.Action, control.Resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("missing marker admitted a new permission: %v", got.Outcome)
	}
	if err := os.WriteFile(r.marker, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureAutomaticPermissions(ctx, append(rules, control), edit); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.ReadRule(first.Subject, first.Action, first.Resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("receipt retry restored the removed permission: %v", got.Outcome)
	}
	if got := r.policy.ReadRule(control.Subject, control.Action, control.Resource); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the supported new permission did not recover: %v", got.Outcome)
	}
	if marker := readMarker(t, r); !containsPermissionReceipt(marker.Applied, automaticPermissionTarget(first)) {
		t.Fatal("the removal receipt was not saved on retry")
	}
}

func TestMovedInstallCarriesRemovedPermissionReceiptBeforeRules(t *testing.T) {
	for _, markerMissing := range []bool{false, true} {
		name := "marker available"
		if markerMissing {
			name = "marker unavailable during move"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{ActionInventoryProvide}, nil); err != nil {
				t.Fatal(err)
			}
			before, after := t.TempDir(), t.TempDir()
			original := filepath.Join(before, "inventory.exe")
			destination := filepath.Join(after, "inventory.exe")
			if err := os.WriteFile(destination, []byte("inert moved tool"), 0o600); err != nil {
				t.Fatal(err)
			}
			fixed := []installationRule{{ActionInventoryProvide, ResourceStore("removed")}}
			edits := r.permissionRules(original, fixed)
			edit := rights.RuleEdit{By: r.self(), Why: providerAddWhy}
			if err := r.ensureAutomaticPermissions(ctx, edits, edit); err != nil {
				t.Fatal(err)
			}
			key := edits[0]
			if err := r.policy.Revoke(key.Subject, key.Action, key.Resource); err != nil {
				t.Fatal(err)
			}
			control := ResourceStore("kept")
			if err := r.policy.Set(key.Subject, key.Action, control, false); err != nil {
				t.Fatal(err)
			}
			var saved []byte
			if markerMissing {
				var err error
				saved, err = os.ReadFile(r.marker)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(r.marker); err != nil {
					t.Fatal(err)
				}
			}
			move := installMove{tools: after, folders: []string{before, after}, shipped: func(program string) bool {
				return program == destination
			}}
			if moved, ok := move.path(original); !ok || moved != destination {
				t.Fatalf("unsupported fixture move: %s %t", moved, ok)
			}
			r.repairMovedInstall(t.Context(), move, func(error) {})
			if markerMissing {
				if err := os.WriteFile(r.marker, saved, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			next := r.permissionRules(destination, fixed)
			if err := r.ensureAutomaticPermissions(ctx, next, edit); err != nil {
				t.Fatal(err)
			}
			if rule := r.policy.ReadRule(next[0].Subject, key.Action, key.Resource); rule.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("automatic grant restored removal at the destination: %v", rule.Outcome)
			}
			if rule := r.policy.ReadRule(next[0].Subject, key.Action, control); rule.Outcome != rwire.RuleReadOutcomeFound || rule.Record.Rule.Permit {
				t.Fatalf("the existing deny did not move: %+v", rule)
			}
			r.operators[0] = destination
			if err := r.install(nil, fixed); err != nil {
				t.Fatal(err)
			}
			if rule := r.policy.ReadRule(next[0].Subject, key.Action, key.Resource); rule.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("installation restored the removed operator permission: %v", rule.Outcome)
			}
			if receipts := readMarker(t, r).Applied; !containsPermissionReceipt(receipts, automaticPermissionTarget(key)) ||
				!markerMissing && !containsPermissionReceipt(receipts, automaticPermissionTarget(next[0])) {
				t.Fatal("moved target changed receipt custody")
			}
		})
	}
}

// Removed permissions ruling §5 test 10. A hosted declaration remains
// enabled while its credential is saved again. The fixture drives the
// actual post-Store observer and the policy's exact Remove effect without
// starting a server, applying the key, or making an upstream request.
func TestHostedCredentialSaveKeepsRemovedApplyRuleAbsent(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	if err := r.install([]string{credentials.ActionApply}, nil); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Error(err) }}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	const name = "hosted-save-fixture"
	const target = "hosted-save.invalid"
	entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://" + target,
		Credential: name, Profiles: []string{"chat"}}
	if added := p.add(revision, newHostFile(entry, declaredByOperator)); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("write inert hosted declaration: %s", added.Outcome)
	}
	const retiredAfter = time.Hour
	now := time.Date(2026, time.November, 30, 9, 0, 0, 0, time.UTC)
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}},
		Namespace: name, Now: func() time.Time { return now }, TombstoneRetention: retiredAfter})
	if err != nil {
		t.Fatal(err)
	}
	op := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r, holder: holder}, providers: p,
		report: func(err error) { t.Error(err) }}
	saver := cwire.Subject{Account: r.owner, Program: r.operators[1]}
	put := func() cwire.StoreResult {
		t.Helper()
		result := holder.Store(saver, "", cwire.Registration{Name: name, Kind: "bearer",
			Scope: cwire.Scope{Targets: []string{target}, Consumers: []string{router.CredentialConsumer}}, Secret: []byte("inert test value")})
		if result.Outcome != cwire.StoreOutcomeStored {
			t.Fatalf("save fixture credential: %s", result.Outcome)
		}
		if err := op.credentialStored(ctx, saver, name); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := put()
	subject := rwire.Subject{Account: r.owner, Program: r.operators[0]}
	resource := credentials.ResourceFor(name)
	current := r.policy.ReadRule(subject, credentials.ActionApply, resource)
	if current.Outcome != rwire.RuleReadOutcomeFound || current.Record == nil || !current.Record.Rule.Permit {
		t.Fatalf("first save did not write the current hosted apply permit: %s", current.Outcome)
	}
	removed, err := r.policy.ChangeRuleContext(ctx, current.Revision, subject, credentials.ActionApply, resource,
		rights.RuleEdit{By: rwire.Subject{Account: saver.Account, Program: saver.Program}, Exact: true}, ctx.Err)
	if err != nil || removed.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("remove exact hosted apply permit: %s, %v", removed.Outcome, err)
	}
	if current := r.policy.ReadRule(subject, credentials.ActionApply, resource); current.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("remove did not clear the exact policy target: %s", current.Outcome)
	}
	// The old credential's tombstone ages out in the holder. The declaration
	// and rights file survive, and the same name can be saved again.
	if revoked := holder.Revoke(saver, first.Revision, name); revoked.Outcome != cwire.RevokeOutcomeRevoked {
		t.Fatalf("retire the synthetic credential: %s", revoked.Outcome)
	}
	now = now.Add(retiredAfter)
	put()
	if current := r.policy.ReadRule(subject, credentials.ActionApply, resource); current.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("saving the same credential brought back its removed apply rule: %s", current.Outcome)
	}
}

// samePersonRules reports two Rights decision files equal apart from the
// image pins the platform records for unsigned programs on their first check
// and the audit head that record advances.
func samePersonRules(a, b []byte) bool {
	var x, y map[string]any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	delete(x, "image_pins")
	delete(y, "image_pins")
	delete(x, "audit_head")
	delete(y, "audit_head")
	return reflect.DeepEqual(x, y)
}
