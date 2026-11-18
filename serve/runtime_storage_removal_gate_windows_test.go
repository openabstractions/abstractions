package main

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	facadehost "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// Rulings 2026-11-22, STORAGE-HOLDS-AND-QUOTA; storage STO-W16. The Panel's
// first removal asks the person once, on the account, and is refused until
// the answer writes the rule. The rule an earlier installation wrote
// without asking is withdrawn once; a rule the person wrote stays. Reading
// candidates never asks, and a store the person denied stays refused.
func TestPanelRemovalAsksOnceAndWithdrawsTheInstalledRule(t *testing.T) {
	ctx := t.Context()
	folder := t.TempDir()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(folder, "rights.json")
	policy, err := rightspolicy.LoadDecisionPolicy(policyPath, []string{contentRemoveAction})
	if err != nil {
		t.Fatal(err)
	}
	panel, err := openPanelImage(ctx, fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	rights := &runtimeRights{owner: account.Uid, operators: []string{program}, panels: panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{program}},
		policy: policy, path: policyPath, marker: filepath.Join(folder, "defaults-applied"),
		firstUse: func(_ context.Context, _ rwire.Subject, _ func() asks.Publisher, action, resource string) string {
			asked = append(asked, action+" "+resource)
			return "question"
		}}
	t.Cleanup(rights.close)
	subject := rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(program)}
	options := facadehost.Options{StorageRemoval: &storageservice.RemovalOptions{}}

	// An earlier installation's rule is withdrawn. A start that finds no
	// Panel checks nothing, so it leaves the one pass for a later start.
	if err := rights.setRuleOnce(subject, installationRule{contentRemoveAction, storageservice.RemovalAccount}, installationWhy); err != nil {
		t.Fatal(err)
	}
	noPanel := &runtimeRights{owner: account.Uid, operators: []string{filepath.Join(folder, "other.exe")}, policy: policy, path: policyPath, marker: rights.marker}
	if err := noPanel.withdrawInstalledRemovalRules(options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, "removal-rules-withdrawn")); !os.IsNotExist(err) {
		t.Fatalf("a pass that found no Panel was taken as the one pass: %v", err)
	}
	if err := rights.withdrawInstalledRemovalRules(options); err != nil {
		t.Fatal(err)
	}
	if read := policy.ReadRule(subject, contentRemoveAction, storageservice.RemovalAccount); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the installed rule stands: %+v", read)
	}

	// The first removal asks once and is refused.
	if err := rights.storageRemovalGateFor(ctx, subject, nil, storageservice.RemovalAccount, false); err == nil || len(asked) != 0 {
		t.Fatalf("a check that is no removal asked or went ahead: %v, %v", err, asked)
	}
	if err := rights.storageRemovalGateFor(ctx, subject, nil, storageservice.RemovalAccount, true); err == nil {
		t.Fatal("a removal with no answer went ahead")
	}
	if len(asked) != 1 || asked[0] != contentRemoveAction+" "+storageservice.RemovalAccount {
		t.Fatalf("asked %v", asked)
	}
	// A store's own rule never asks.
	if err := rights.storageRemovalGateFor(ctx, subject, nil, ResourceStore(packageStoreName), true); err != nil || len(asked) != 1 {
		t.Fatalf("store gate %v, asked %v", err, asked)
	}

	// The person's Allow writes the rule; removal goes ahead and asks no more.
	if err := policy.Set(subject, contentRemoveAction, storageservice.RemovalAccount, true); err != nil {
		t.Fatal(err)
	}
	if err := rights.storageRemovalGateFor(ctx, subject, nil, storageservice.RemovalAccount, true); err != nil || len(asked) != 1 {
		t.Fatalf("after Allow: %v, asked %v", err, asked)
	}
	// The person's rule is theirs: the withdrawal leaves it.
	if err := rights.withdrawInstalledRemovalRules(options); err != nil {
		t.Fatal(err)
	}
	if read := policy.ReadRule(subject, contentRemoveAction, storageservice.RemovalAccount); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the person's rule went: %+v", read)
	}
	// A rule an installation move carries later may be the person's answer:
	// the withdrawal ran once and takes nothing more.
	if err := rights.setRuleOnce(subject, installationRule{contentRemoveAction, ResourceStore(runtimeContentStore)}, installMovedWhy); err != nil {
		t.Fatal(err)
	}
	if err := rights.withdrawInstalledRemovalRules(options); err != nil {
		t.Fatal(err)
	}
	if read := policy.ReadRule(subject, contentRemoveAction, ResourceStore(runtimeContentStore)); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("a carried rule went after the one pass: %+v", read)
	}
	// A store the person denied stays refused.
	if err := policy.Set(subject, contentRemoveAction, ResourceStore(packageStoreName), false); err != nil {
		t.Fatal(err)
	}
	if err := rights.storageRemovalGateFor(ctx, subject, nil, ResourceStore(packageStoreName), true); err == nil {
		t.Fatal("a denied store was removed from")
	}
	// Another program is never the Panel.
	other := rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(filepath.Join(folder, "other.exe"))}
	if err := rights.storageRemovalGateFor(ctx, other, nil, storageservice.RemovalAccount, true); err == nil || len(asked) != 1 {
		t.Fatalf("another program: %v, asked %v", err, asked)
	}
}
