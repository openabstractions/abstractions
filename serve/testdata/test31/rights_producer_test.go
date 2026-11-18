package main

// Place this file in an isolated source tree at the exact 0.8.0 (bf142588e9)
// or 0.8.1 (fecc3256e4) release source, in serve, and run
// TestTest31ProduceOldStoreRights with OA_TEST31_OUT set to an absolute
// empty folder and OA_TEST31_VERSION to that version. That version's own
// runtime registry adds Setup's picture-store declaration, its own store
// rule step writes inventory.provide, and its own policy edits make each
// variant. The fixture home is below the Public folder, which it creates
// and removes. Run it with GOTMPDIR below the Public folder too, so the
// operator programs' test paths name no person's folder.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestTest31ProduceOldStoreRights(t *testing.T) {
	out, version, public := os.Getenv("OA_TEST31_OUT"), os.Getenv("OA_TEST31_VERSION"), os.Getenv("PUBLIC")
	if out == "" || !filepath.IsAbs(out) || version == "" || public == "" {
		t.Skip("set OA_TEST31_OUT to an absolute folder and OA_TEST31_VERSION; the Public folder is required")
	}
	base := filepath.Join(public, "Documents", "oa-test31-rights")
	if _, err := os.Lstat(base); err == nil {
		t.Fatalf("%s already exists", base)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	for _, variant := range []string{"allowed", "denied", "removed", "expired", "other-program"} {
		t.Run(variant, func(t *testing.T) {
			temp := filepath.Join(base, version, variant)
			if err := os.MkdirAll(temp, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"TMP", "TEMP", "GOTMPDIR"} {
				t.Setenv(name, temp)
			}
			r, p, o := storeRulesFixture(t)
			program := filepath.Join(temp, "program", "inventoryd.exe")
			if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(program, []byte("inert image"), 0o600); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(temp, "home", "c", "picture-store", "inventoryd.json")
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			decl := declarationOf(wire.Declaration{Name: "oa-setup-picture", Program: program, Endpoint: "oa_setup_picture",
				Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", config, "--config-roots-only"},
				Transport: wire.DeclarationTransportNative, Activation: wire.ActivationOnDemand,
				Contracts: []string{storageInventorySource}, Resources: []string{ResourceStore("oa-picture")}})
			if change := p.add(revision, providerFile{Version: providerFileVersion, Declaration: decl, DeclaredBy: r.operators[1]}); change.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("add: %+v", change)
			}
			writeStoreRules(o, p)()
			subject := rwire.Subject{Account: r.owner, Program: program}
			resource := ResourceStore("oa-picture")
			panel, err := rights.NormalizeDecisionSubject(rwire.Subject{Account: r.owner, Program: r.operators[1]})
			if err != nil {
				t.Fatal(err)
			}
			edit := func(target rwire.Subject, e rights.RuleEdit) {
				read := r.policy.ReadRule(target, ActionInventoryProvide, resource)
				change, err := r.policy.ChangeRuleContext(t.Context(), read.Revision, target, ActionInventoryProvide, resource, e, func() error { return nil })
				if err != nil || change.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("%s edit: %+v %v", variant, change, err)
				}
			}
			deny, permit := false, true
			other := filepath.Join(temp, "program", "other.exe")
			switch variant {
			case "denied":
				edit(subject, rights.RuleEdit{Permit: &deny, By: panel})
			case "removed":
				edit(subject, rights.RuleEdit{Permit: nil, By: panel})
			case "expired":
				edit(subject, rights.RuleEdit{Permit: &permit, By: panel, TTL: time.Millisecond})
			case "other-program":
				edit(rwire.Subject{Account: r.owner, Program: other}, rights.RuleEdit{Permit: &permit, By: panel})
			}
			read := r.policy.ReadRule(subject, ActionInventoryProvide, resource)
			r.close()
			folder := filepath.Join(out, version, variant)
			for _, copy := range []struct{ from, to string }{
				{filepath.Dir(filepath.Dir(r.path)), "state"}, {p.dir, "providers"},
			} {
				if err := os.CopyFS(filepath.Join(folder, copy.to), os.DirFS(copy.from)); err != nil {
					t.Fatal(err)
				}
			}
			receipt, err := json.MarshalIndent(map[string]any{"version": version, "root": temp, "account": r.owner,
				"program": program, "other": other, "state": filepath.Dir(filepath.Dir(r.path)), "providers": p.dir,
				"policy": r.path, "operators": filepath.Dir(r.operators[0]), "read": read.Outcome.String()}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "receipt.json"), append(receipt, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}
