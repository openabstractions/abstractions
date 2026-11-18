//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Setup installs the Claude package wherever a file stands at the place a
// core up to 0.9.0 put its per-account helper; the connection follows the
// enrollment record alone. A person who turned Claude off in 0.9.0 keeps it
// off, and a file of that name that no enrollment names connects nothing.
// Discovery registers the installed helper in both cases and asks nothing.
func TestInstalledPackageOverAnEarlierCopyConnectsOnlyAKeptEnrollment(t *testing.T) {
	for _, kind := range []string{"turned off in 0.9.0", "file without an enrollment"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			const claude = "oa-claude-integration"
			var once sync.Once
			run, root := discoverClaudeHelper(t, func(run *unsignedRun, helper string) {
				once.Do(func() {
					r := run.f.a.rights
					for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage, grants.ApplicationMessageFullToolsAction} {
						if err := r.policy.RegisterAction(action); err != nil {
							t.Fatal(err)
						}
					}
					wireTakeoverRun(t, run)
					if err := r.configureMessagePermits(run.d); err != nil {
						t.Fatal(err)
					}
				})
				if helper != claude {
					return
				}
				old := perAccountHelper(t, helper)
				if err := privatedir.Ensure(filepath.Dir(old)); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(old, []byte("0.9.0 per-account helper"), 0o600); err != nil {
					t.Fatal(err)
				}
				if kind != "turned off in 0.9.0" {
					return
				}
				holder := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(old)}
				if err := run.f.a.rights.policy.Set(holder, grants.ApplicationReceiveAction, "app:"+helper, true); err != nil {
					t.Fatal(err)
				}
				agent1478Register(t, run.selfRegisteredRun, helper, old)
				agent1478Set(t, run.selfRegisteredRun, helper, "", true)
				answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
				agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
				read := run.d.readAgentEnrollment(run.ctx, run.f.panel, helper)
				agent1478Set(t, run.selfRegisteredRun, helper, read.Enrollment.Revision, false)
			}, func(*unsignedRun) {})
			installed := filepath.Join(root, claude, claude+".exe")
			if _, f, ok := agentEntryAndFile(run, claude); !ok || !oasetup.SamePrograms(f.Source.Program, installed) {
				t.Fatalf("the installed helper is not registered: %v %+v", ok, f.Source)
			}
			if state := agentEnrollmentState(t, run, claude); state == applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("the package over an earlier copy connected Claude (%s)", kind)
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Fatalf("the install asked the person: %s", open[0].Key)
			}
		})
	}
}
