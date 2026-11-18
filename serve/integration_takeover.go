package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// installedByAdministratorWhy is the reason recorded on rules an installed
// integration took over or was given by its administrator-only folder.
const installedByAdministratorWhy = "Installed by the administrator"

// installedInAccountWhy records the name permit discovery writes to an
// admitted account copy whose app nobody held.
const installedInAccountWhy = "Installed in this account"

// integrationMachineCheck refuses an image in the machine integrations root
// unless an administrator owns it and every folder above it, no other
// principal can change, add to or rename them, and none is a reparse point.
// Tests replace it.
var integrationMachineCheck = realIntegrationMachineCheck

func realIntegrationMachineCheck(image string) error {
	return trustedpath.CheckExecutable(image, trustedpath.MachineOwners())
}

// integrationTakeoverKey carries, through one registration, the program
// whose registration of name the installed image continues.
type integrationTakeoverKey struct{}

type integrationTakeover struct {
	name, from, to string
}

func withIntegrationTakeover(ctx context.Context, name, from, to string) context.Context {
	return context.WithValue(ctx, integrationTakeoverKey{}, integrationTakeover{name: name, from: from, to: to})
}

// integrationTookOver reports that this registration is the installed image
// to taking name over from the program from.
func integrationTookOver(ctx context.Context, name, from, to string) bool {
	t, ok := ctx.Value(integrationTakeoverKey{}).(integrationTakeover)
	return ok && t.name == name && identity.SameSubjectProgram(t.from, from) && identity.SameSubjectProgram(t.to, to)
}

// takeOverName gives the installed image to every rule of the subject that
// holds name's application.receive permit, in one locked rights edit. It
// returns the former holder's program, or "" when to already holds the
// name or nobody does.
func (r *runtimeRights) takeOverName(ctx context.Context, name string, to rwire.Subject) (string, error) {
	if r == nil || r.policy == nil {
		return "", errors.New("rights are not running")
	}
	holder, held, err := r.policy.ExclusiveHolder(ctx, to.Account, grants.ApplicationReceiveAction, "app:"+name)
	if err != nil || !held {
		return "", err
	}
	if holder.Account == to.Account && identity.SameSubjectProgram(holder.Program, to.Program) {
		return "", nil
	}
	// Earlier start answers naming the name are carried in the same edit
	// that moves the holder's rules. Their earlier forms are computed from
	// the holder's facts, which the move ends: a carry that cannot be
	// computed stops the takeover, and the next pass tries again.
	var carries []rights.RuleCarry
	if r.startCarries != nil {
		if carries, err = r.startCarries(ctx, name); err != nil {
			return "", errors.Join(errors.New("applications: earlier start answers could not be read"), err)
		}
	}
	// The rules arrive pinned to the image the takeover checked, held open
	// from its check to this write.
	pin, release, err := checkedImagePin(ctx, to.Program)
	if err != nil {
		return "", err
	}
	defer release()
	r.kept()
	moved, err := r.policy.MoveSubjectRulesWith(ctx, holder, to, carries, rights.SubjectMove{Pin: pin}, rights.RuleEdit{By: r.self(), Why: installedByAdministratorWhy}, ctx.Err)
	if err != nil {
		return "", err
	}
	slog.Info("applications: installed integration took over its name", "app", name, "from", holder.Program, "to", to.Program,
		"moved", moved.Moved, "carried", moved.Carried, "dropped", moved.Dropped, "answering right dropped", moved.Revoked, "setters", moved.Setters)
	r.writeActivity("application.integration.moved", name+" moved to its installed copy", map[string]string{
		"app": name, "from": holder.Program, "program": to.Program,
	})
	return holder.Program, nil
}

// grantUnheldName writes name's application.receive permit to to when
// nobody holds the name, and reports whether to holds it afterwards. A
// holder that cannot be read writes nothing and answers its error.
func (r *runtimeRights) grantUnheldName(ctx context.Context, name string, to rwire.Subject) (bool, error) {
	if r == nil || r.policy == nil {
		return false, errors.New("rights are not running")
	}
	holder, held, err := r.policy.ExclusiveHolder(ctx, to.Account, grants.ApplicationReceiveAction, "app:"+name)
	if err != nil {
		return false, err
	}
	if held {
		return holder.Account == to.Account && identity.SameSubjectProgram(holder.Program, to.Program), nil
	}
	if err := r.setRuleOnce(to, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:" + name}, installedInAccountWhy); err != nil {
		return false, err
	}
	r.writeActivity("application.integration.installed", name+" was installed in this account", map[string]string{
		"app": name, "program": to.Program,
	})
	return true, nil
}

// nameHeldBy reports whether exactly to's account and program hold name's
// application.receive.
func (r *runtimeRights) nameHeldBy(ctx context.Context, name string, to rwire.Subject) (bool, error) {
	if r == nil || r.policy == nil {
		return false, errors.New("rights are not running")
	}
	holder, held, err := r.policy.ExclusiveHolder(ctx, to.Account, grants.ApplicationReceiveAction, "app:"+name)
	if err != nil || !held {
		return false, err
	}
	return holder.Account == to.Account && identity.SameSubjectProgram(holder.Program, to.Program), nil
}

// nameHolder reads the subject that holds name's application.receive in
// account.
func (r *runtimeRights) nameHolder(ctx context.Context, name, account string) (rwire.Subject, bool, error) {
	if r == nil || r.policy == nil {
		return rwire.Subject{}, false, errors.New("rights are not running")
	}
	return r.policy.ExclusiveHolder(ctx, account, grants.ApplicationReceiveAction, "app:"+name)
}

// nameRefused reports whether the person answered Never allow to name's
// application.receive for account.
func (r *runtimeRights) nameRefused(ctx context.Context, name, account string) (bool, error) {
	if r == nil || r.policy == nil {
		return false, errors.New("rights are not running")
	}
	return r.policy.ExclusiveRefused(ctx, account, grants.ApplicationReceiveAction, "app:"+name)
}

// machineIntegrationAnswers reports a program that lies directly in the
// folder <machine integrations root>\<name> and passes the administrator-only
// check: the folder answers its name.
func machineIntegrationAnswers(program, name string) bool {
	root := oasetup.IntegrationMachineRoot()
	if root == "" || !filepath.IsAbs(program) {
		return false
	}
	folder := filepath.Dir(program)
	for _, base := range machineIntegrationFolders(name) {
		if same, err := identity.SameFile(folder, filepath.Join(root, base)); err == nil && same {
			return integrationMachineCheck(program) == nil
		}
	}
	return false
}

// machineIntegrationFolders are the folder names under the machine root that
// hold the helper registered as name: name itself and, on systems that
// publish versioned helper images, name without its "-" and 32 lowercase hex
// digits.
func machineIntegrationFolders(name string) []string {
	folders := []string{name}
	if n := len(name) - 33; nativecli.VersionedAgentImages() && n > 0 && name[n] == '-' && strings.Trim(name[n+1:], "0123456789abcdef") == "" {
		folders = append(folders, name[:n])
	}
	return folders
}
