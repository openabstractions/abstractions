package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
)

// installedIntegrationHostWhy is the reason recorded on a receiver name an
// installed integration's declaration answered: installing the integration
// is the person's consent (owner rule 2026-12-19, "installing is connecting").
const installedIntegrationHostWhy = "Installed with its OpenAbstractions integration"

// integrationPanelManifestSuffix names the Panel manifest an integration
// installer places beside its helper: <root>\<folder>\<folder>.panel-manifest.json.
const integrationPanelManifestSuffix = ".panel-manifest.json"

// declaredHost is the program an installed integration declares as the host
// of its app: the file under this account's local application data. Key is
// that file's identity, in FileKey's form, when it was held once with a
// valid signature of the declared signer.
type declaredHost struct {
	Integration string
	Program     string
	Key         string
	// Title names the host in Activity: its signed image's description or
	// signer, cleaned of control characters.
	Title string
}

// integrationDeclaration is one administrator-installed integration's
// declaration of name's host, read from its administrator-only Panel
// manifest.
type integrationDeclaration struct {
	Integration string
	Program     string
	Signer      string
}

// integrationDeclarations reports, in directory order, every
// machine-installed integration whose Panel manifest declares app name with
// an agent host, the host resolved under this account's local application
// data. unreadable lists the integration folders that hold files and could
// not be read as a whole integration, as while an installer replaces one:
// what they declare is unknown. An integrations folder that cannot be read
// is listed as "*". Tests replace it.
var integrationDeclarations = realIntegrationDeclarations

func realIntegrationDeclarations(name string) (out []integrationDeclaration, unreadable []string) {
	root := oasetup.IntegrationMachineRoot()
	if root == "" || name == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		slog.Warn("applications: the integrations folder could not be read", "folder", root, "error", err)
		return nil, []string{"*"}
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		incomplete := func(why string, err error) {
			if files, readErr := os.ReadDir(dir); readErr != nil || len(files) > 0 {
				slog.Warn("applications: an installed integration could not be read; the names it granted stay", "integration", dir, "part", why, "error", err)
				unreadable = append(unreadable, entry.Name())
			}
		}
		helper := filepath.Join(dir, entry.Name()+".exe")
		if !machineIntegrationAnswers(helper, entry.Name()) {
			incomplete("helper", nil)
			continue
		}
		data, ok := readMachineIntegrationManifest(filepath.Join(dir, entry.Name()+integrationPanelManifestSuffix))
		if !ok {
			incomplete("panel manifest", nil)
			continue
		}
		// Only the manifest's name is read here; ParsePanelManifest reads
		// the whole record of the matching one.
		var fields map[string]json.RawMessage
		var named string
		err := json.Unmarshal(data, &fields)
		if raw, ok := fields["name"]; err == nil && ok {
			err = json.Unmarshal(raw, &named)
		}
		if err != nil {
			incomplete("panel manifest", err)
			continue
		}
		if named != name {
			// Another app's declaration: this folder answers nothing for name.
			continue
		}
		panel, err := manifest.ParsePanelManifest(data, name, nil)
		if err != nil {
			incomplete("panel manifest", err)
			continue
		}
		if !pathAgentHost(panel.AgentHost) || panel.AgentHost.Program == "" || panel.AgentHost.Signer == "" {
			continue
		}
		program, ok := declaredHostPath(panel.AgentHost.Program)
		if !ok {
			continue
		}
		out = append(out, integrationDeclaration{Integration: dir, Program: program, Signer: panel.AgentHost.Signer})
	}
	return out, unreadable
}

// integrationDeclaredHost reports the host program of the first installed
// integration that declares app name, when that file carries a valid
// signature of the declared signer. Two integrations that declare one name:
// the first folder in directory order answers. With no machine integration
// declaring name, the account's own package of name may declare it. Tests
// replace it.
var integrationDeclaredHost = realIntegrationDeclaredHost

func realIntegrationDeclaredHost(ctx context.Context, name string) (declaredHost, bool) {
	declarations, _ := hostDeclarations(ctx, name)
	if len(declarations) == 0 {
		return declaredHost{}, false
	}
	d := declarations[0]
	program, key, title, ok := declaredHostFile(ctx, d.Program, d.Signer)
	if !ok {
		slog.Info("applications: the installed integration's declared host is absent or not signed by its declared signer", "app", name, "integration", d.Integration, "program", d.Program)
		return declaredHost{}, false
	}
	return declaredHost{Integration: d.Integration, Program: program, Key: key, Title: asks.CleanChatTitle(title)}, true
}

// hostDeclarations reports the declarations of app name's host: the
// machine integrations' first, and only when they declare nothing and none
// is unreadable, the account's own package of name. An unreadable package
// is listed as "*": what name's host is stays unknown.
func hostDeclarations(ctx context.Context, name string) (declarations []integrationDeclaration, unreadable []string) {
	declarations, unreadable = integrationDeclarations(name)
	if len(declarations) > 0 || len(unreadable) > 0 {
		return declarations, unreadable
	}
	d, ok, packageUnreadable := accountPackageDeclaration(ctx, name)
	if packageUnreadable {
		return nil, []string{"*"}
	}
	if ok {
		return []integrationDeclaration{d}, nil
	}
	return nil, nil
}

type declaredHostCallerKey struct{}

// withDeclaredHostCaller marks a registration's name check with who
// registers: the program itself (own) or an operator registering it. An
// unmarked check is answered by no declaration.
func withDeclaredHostCaller(ctx context.Context, own bool) context.Context {
	return context.WithValue(ctx, declaredHostCallerKey{}, own)
}

// callerImageKey is the file identity of the image the bound caller's
// process was captured running. Tests replace it.
var callerImageKey = func(ctx context.Context) (string, bool) {
	return rightspolicy.BoundPeer(ctx).ImageFileKey()
}

// declaredHostRegisters reports whether this registration of program is the
// declared host's. An operator's registration names the program, and the
// held file is the program. A program registering itself must run the held
// file: the image its process runs has the held file's identity, so a
// program that stood in the declared place only while it started gains
// nothing.
func declaredHostRegisters(ctx context.Context, host declaredHost, program string) bool {
	own, marked := ctx.Value(declaredHostCallerKey{}).(bool)
	if !marked || !identity.SameSubjectProgram(host.Program, program) {
		return false
	}
	if !own {
		return true
	}
	key, ok := callerImageKey(ctx)
	if !ok || key == "" || key != host.Key {
		slog.Info("applications: the caller does not run the installed integration's declared host image", "program", program, "integration", host.Integration)
		return false
	}
	return true
}

// readMachineIntegrationManifest reads a Panel manifest only an administrator
// can change. A file any other principal can change declares nothing.
func readMachineIntegrationManifest(path string) ([]byte, bool) {
	if _, err := os.Lstat(path); err != nil {
		return nil, false
	}
	if err := trustedpath.CheckFile(path, trustedpath.MachineOwners()); err != nil {
		slog.Info("applications: an integration Panel manifest is not administrator-only", "path", path, "error", err)
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > manifest.MaxPanelManifestBytes {
		return nil, false
	}
	return data, true
}
