//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// releasedHelper is a helper an earlier release shipped, kept beside the
// checkout under .forks/release. A checkout that keeps none skips.
func releasedHelper(t *testing.T, relative string) []byte {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for ; filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".forks" {
			raw, err := os.ReadFile(filepath.Join(dir, "release", relative))
			if err != nil {
				t.Skipf("%s is not kept here: %v", relative, err)
			}
			return raw
		}
	}
	t.Skipf("no .forks above the checkout for %s", relative)
	return nil
}

// A person connected Claude through the helper copy 0.9.0 or preview .4
// placed in the account, with that release's enrollment record. The
// integration package installs the helper; one discovery pass and its check
// carry the enrollment, write Claude's own entry for the installed helper
// with no question, and move the copy aside. The entry as written then starts
// the installed helper's file.
func TestPlacedCopyOfAnEarlierReleaseReachesTheInstalledHelper(t *testing.T) {
	releases := map[string]string{
		"0.9.0":      filepath.Join("published-packages-1222", "0.9.0", "windows-x64", "openabstractions-mcp.exe"),
		"preview .4": filepath.Join("0.9.1-preview.20261220.4", "build", "work", "core", "payload", "tools", "openabstractions-mcp.exe"),
	}
	for name, relative := range releases {
		t.Run(name, func(t *testing.T) {
			body := releasedHelper(t, relative)
			var old string
			run, root := discoverClaudeHelper(t, func(run *unsignedRun, helper string) {
				if helper != "oa-claude-integration" {
					return
				}
				for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage} {
					if err := run.f.a.rights.policy.RegisterAction(action); err != nil {
						t.Fatal(err)
					}
				}
				wireTakeoverRun(t, run)
				old = perAccountHelper(t, helper)
				if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(old, body, 0o600); err != nil {
					t.Fatal(err)
				}
				holder := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(old)}
				if err := run.f.a.rights.policy.Set(holder, grants.ApplicationReceiveAction, "app:"+helper, true); err != nil {
					t.Fatal(err)
				}
				agent1478Register(t, run.selfRegisteredRun, helper, old)
				agent1478Set(t, run.selfRegisteredRun, helper, "", true)
				answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
				agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
			}, func(*unsignedRun) {})
			installed := filepath.Join(root, "oa-claude-integration", "oa-claude-integration.exe")
			stand := &standInIntegration{helper: installed, settings: old}
			host := &applicationsHost{directory: run.d, integrationCalls: stand}
			host.checkApp(run.ctx, run.d.owner, "oa-claude-integration")
			if stand.updates != 1 {
				t.Fatalf("the check ran %d connects", stand.updates)
			}
			if _, err := os.Lstat(old); !os.IsNotExist(err) {
				t.Fatalf("the copy nothing starts stays: %v", err)
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Fatalf("a question opened: %s", open[0].Key)
			}
			started, err := fileid.Resolve(run.ctx, fileid.Self, stand.settings, fileid.Options{Links: fileid.RefuseLinks})
			if err != nil {
				t.Fatalf("Claude's entry starts nothing: %v", err)
			}
			helper, err := fileid.Resolve(run.ctx, fileid.Self, installed, fileid.Options{Links: fileid.RefuseLinks})
			if err != nil || started.Key() != helper.Key() {
				t.Fatalf("Claude's entry starts %s, the installed helper is %s (%v)", stand.settings, installed, err)
			}
		})
	}
}
