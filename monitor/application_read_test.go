package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
)

// readFilteredDirectory filters Observe the way the Applications service does
// (serve/applications.go): an entry is listed only when the rights policy
// permits application read on app:<name> for the reader.
type readFilteredDirectory struct {
	*applicationDirectoryFake
	policy *rights.DecisionPolicy
	reader rwire.Subject
}

func (d *readFilteredDirectory) Observe(ctx context.Context, cursor string, wait int64) (fwire.ApplicationPage, error) {
	page, err := d.applicationDirectoryFake.Observe(ctx, cursor, wait)
	visible := page.Applications[:0]
	for _, entry := range page.Applications {
		if d.policy.Decide(d.reader, applicationReadAction, applicationResource(entry.Descriptor.Name)).Outcome == rwire.DecisionOutcomePermitted {
			visible = append(visible, entry)
		}
	}
	page.Applications = visible
	return page, err
}

func (d *readFilteredDirectory) listed(t *testing.T) []string {
	t.Helper()
	page, err := d.Observe(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range page.Applications {
		names = append(names, entry.Descriptor.Name)
	}
	return names
}

// panelApplicationRuntime hosts a fresh rights policy that has application
// read in its catalogue and no rule; this test process is its operator, as
// the Panel is the installed runtime's.
func panelApplicationRuntime(t *testing.T) *rights.DecisionPolicy {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "decisions.json"), []string{applicationReadAction, applicationActivateAction})
	if err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.RightsPolicy, o.RightsEndpoint = policy, sideEndpoint(t, o, "rights-authorization-v1", "-rights")
		o.RightsOperator = func(_ context.Context, peer *identity.Peer) error {
			process, err := peer.Process.AtLeast(listen.Program.Process)
			if err != nil || process.PID != os.Getpid() {
				return rightsservice.ErrOperatorForbidden
			}
			return nil
		}
	})
	return policy
}

func TestInstallerRegistrationKeepsSavedPanelPermissions(t *testing.T) {
	// Each case seeds six audited rules and compares both policy snapshots around registration.
	const registrationFixtureBudget = 30 * time.Second
	own(t)
	policy := panelApplicationRuntime(t)
	self := exploreSelf()
	panel := rwire.Subject{Account: self.Account, Program: self.Program}
	other := rwire.Subject{Account: self.Account, Program: filepath.Join(t.TempDir(), "other.exe")}
	const name = "example"
	resource := applicationResource(name)
	for _, test := range []struct {
		name       string
		priorTitle string
		block      string
		foreign    bool
	}{
		{name: "new", block: applicationReadAction},
		{name: "existing", priorTitle: "Example", block: applicationActivateAction},
		{name: "conflict", priorTitle: "Other program", block: applicationReadAction, foreign: true},
		{name: "update", priorTitle: "Earlier example", block: applicationActivateAction},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), registrationFixtureBudget)
			defer cancel()
			for _, action := range []string{applicationReadAction, applicationActivateAction} {
				permit := action != test.block
				var ttl time.Duration
				if permit {
					ttl = time.Hour
				}
				edit, err := policy.ChangeRuleContext(ctx, revisionOf(t, policy), panel, action, resource,
					rights.RuleEdit{Permit: &permit, By: panel, TTL: ttl, Why: "saved person choice", Exact: true}, func() error { return nil })
				if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("seed %s: %+v %v", action, edit, err)
				}
				saved := policy.ReadRule(panel, action, resource)
				if saved.Outcome != rwire.RuleReadOutcomeFound || saved.Record == nil || saved.Record.Rule.Permit != permit || (saved.Record.Expires != "") != permit {
					t.Fatalf("saved Panel rule %s: %+v", action, saved)
				}
				if err := policy.Set(other, action, resource, !permit); err != nil {
					t.Fatal(err)
				}
				if err := policy.Set(panel, action, applicationResource("unrelated"), permit); err != nil {
					t.Fatal(err)
				}
			}
			before, err := policy.OperatorSnapshot()
			if err != nil {
				t.Fatal(err)
			}

			apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
			p, request := intakePanel(t, apps, manifestText(applicationTestProgram(t), "Example"))
			want := *request.register
			if test.priorTitle != "" {
				prior := *request.register
				prior.Title = test.priorTitle
				if test.foreign {
					prior.Program = other.Program
					want = prior
				}
				apps.entries[name] = prior
			}
			err = p.applyApplicationRequest(ctx, request)
			if (test.foreign && !errors.Is(err, errApplicationNotChanged)) || (!test.foreign && err != nil) {
				t.Fatalf("registration: %v", err)
			}
			if got, ok := apps.entries[name]; !ok || applicationDigest(&got) != applicationDigest(&want) || apps.registers != 1 || apps.removes != 0 {
				t.Fatalf("registration entry %+v, registers %d, removes %d", got, apps.registers, apps.removes)
			}
			after, err := policy.OperatorSnapshot()
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("installer registration changed the saved policy: revision %q became %q: %v", before.Revision, after.Revision, err)
			}
		})
	}
}
