package main

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// agentInstallKey carries, through one enrollment write of the runtime's
// own discovery pass, the install that write records.
type agentInstallKey struct{}

type agentInstallAct struct {
	application, install string
}

// installEvidence reports whether connect.json in program's integration
// folder names install and account as the account that ran its installer.
// Under the machine root the folder passes the administrator-only check;
// under the account root the record is the account's own. An IT tool's
// install names no account.
func installEvidence(program, install, account string) bool {
	if program == "" || install == "" || account == "" {
		return false
	}
	folder := filepath.Dir(program)
	machine := false
	if root := integrationMachineRoot(); root != "" {
		if same, err := identity.SameFile(filepath.Dir(folder), root); err == nil && same {
			machine = true
		}
	}
	if !machine {
		root := integrationAccountRoot()
		if root == "" {
			return false
		}
		if same, err := identity.SameFile(filepath.Dir(folder), root); err != nil || !same {
			return false
		}
	}
	r, ok := readIntegrationInstall(folder, machine)
	if !ok || r.Install != install || !r.installedBy(account) {
		return false
	}
	if !machine {
		return true
	}
	if err := integrationMachineCheck(program); err != nil {
		slog.Warn("applications: an install enrollment's folder failed the administrator-only check", "program", program, "error", err)
		return false
	}
	return true
}

// enrollByInstall enrolls name's agent with the install basis for this
// runtime's account, when found's connect.json names this account as the
// one that ran its installer. An enrollment that already rests on the
// person's question, Turn on or this install stays as it is.
func (d *applicationDirectory) enrollByInstall(ctx context.Context, name string, found integrationFound) {
	if found.install.Install == "" || !found.install.installedBy(d.owner) || !d.registeredName(name) {
		return
	}
	// A per-user folder grants nothing: the registered program connects by
	// its install only when its image is admitted as discovery admits it.
	if !found.machine {
		if !d.lock(ctx) {
			return
		}
		f, known := d.v3.files[name]
		d.unlock()
		if !known {
			return
		}
		held, ok := d.admitIntegrationImage(ctx, found, f.Source.Program)
		if !ok {
			slog.Warn("applications: an install in the account folder did not connect the app: its program is not admitted", "app", name, "program", f.Source.Program)
			return
		}
		held.Close()
	}
	// An app whose enrollment already rests on an earlier install is an
	// agent app whatever its registration declares; its reinstall moves on.
	moved := d.installMarkMovedOn(name, found.install.Install)
	if !moved && !d.declaresAgentSection(ctx, name) || d.turnedOff(ctx, name) {
		return
	}
	current := d.currentAgentEnrollment(ctx, name)
	revision := ""
	if current.Enrollment != nil {
		if current.Enrollment.State == applications.AgentEnrollmentStateEnrolled && !moved {
			return
		}
		revision = current.Enrollment.Revision
	}
	got := d.enrollInstall(ctx, name, found.install.Install, revision)
	if got.Outcome != applications.OutcomeApplied || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		slog.Warn("applications: installing did not connect the app", "app", name, "install", found.install.Install, "outcome", got.Outcome.String(), "reason", got.Reason)
		return
	}
	slog.Info("applications: connected because its OpenAbstractions installer ran in this account", "app", name, "install", found.install.Install)
}

// agentInstallRecheckKey marks the one admission that follows a discovery
// of a reinstalled app.
type agentInstallRecheckKey struct{}

// enrollReinstalled runs discovery's install enrollment for name alone and
// reports whether name is enrolled after it.
func (d *applicationDirectory) enrollReinstalled(ctx context.Context, name string) bool {
	found, ok := d.installedIntegrationFound(name)
	if !ok {
		return false
	}
	d.enrollByInstall(ctx, name, found)
	got := d.currentAgentEnrollment(ctx, name)
	enrolled := got.Enrollment != nil && got.Enrollment.State == applications.AgentEnrollmentStateEnrolled
	slog.Info("applications: an install enrollment no longer matched connect.json; its app was discovered again", "app", name, "enrolled", enrolled)
	return enrolled
}

// enrollInstall writes name's install enrollment for install at the
// enrollment revision. The write checks connect.json again.
func (d *applicationDirectory) enrollInstall(ctx context.Context, name, install, revision string) applications.AgentEnrollmentResult {
	ctx = context.WithValue(ctx, agentInstallKey{}, agentInstallAct{application: name, install: install})
	return d.setAgentEnrollmentChecked(ctx, rights.Subject{Account: d.owner}, applications.AgentEnrollmentRequest{Application: name, ExpectedRevision: revision, Enabled: true}, nil)
}

// installMarkMovedOn reports whether name's enrollment rests on an install
// other than install: a reinstall wrote a new id, and the enrollment
// records it.
func (d *applicationDirectory) installMarkMovedOn(name, install string) bool {
	d.mu.Lock()
	m := d.unconfirmed[name]
	d.unlock()
	return m.Agent != nil && m.Agent.basis() == agentBasisInstall && m.Agent.Install != install
}
