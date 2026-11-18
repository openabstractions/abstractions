package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// installedIntegrationHelper and integrationManifestCheck find an installed
// integration's helper and refuse a Panel manifest any principal other than
// the administrators can change. Tests replace them.
var (
	installedIntegrationHelper = setup.InstalledAgentImagePath
	integrationManifestCheck   = func(path string) error { return trustedpath.CheckFile(path, trustedpath.MachineOwners()) }
)

// installedHostDescriptor is the registration of the host program the
// installed integration of party declares: the app manifest its installer
// placed for this account, whose program must be the agent_host the
// integration's administrator-only Panel manifest declares under this
// account's local application data. The runtime checks the declaration and
// the host's signer again before it grants anything and writes the rule by
// path. The app manifest, the host and its folder stay held, with no link
// followed, until release.
func installedHostDescriptor(ctx context.Context, party setup.AgentParty) (_ fwire.ApplicationDescriptor, release func() error, err error) {
	var zero fwire.ApplicationDescriptor
	if home, err := setup.CurrentHome(); err != nil || home.Isolated {
		return zero, nil, errors.Join(err, errors.New("the installed integration connects through the installed runtime only"))
	}
	helper, ok := installedIntegrationHelper(party)
	if !ok {
		return zero, nil, fmt.Errorf("this system has no integrations folder for %s", party)
	}
	beside := filepath.Join(filepath.Dir(helper), filepath.Base(filepath.Dir(helper))+".panel-manifest.json")
	if err := integrationManifestCheck(beside); err != nil {
		return zero, nil, fmt.Errorf("the integration's Panel manifest %s is not administrator-only: %w", beside, err)
	}
	file, err := os.Open(beside)
	if err != nil {
		return zero, nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, manifest.MaxPanelManifestBytes+1))
	file.Close()
	if err != nil || len(data) > manifest.MaxPanelManifestBytes {
		return zero, nil, errors.Join(err, fmt.Errorf("the integration's Panel manifest %s could not be read", beside))
	}
	local, _, err := manifestAccountFolders()
	if err != nil {
		return zero, nil, err
	}
	// The integration's app name is its catalogue name.
	name := string(party)
	panel, err := manifest.ParsePanelManifest(data, name, nil)
	if err != nil || panel.AgentHost == nil || panel.AgentHost.PackageFamily != "" || panel.AgentHost.BundleID != "" ||
		panel.AgentHost.Program == "" || panel.AgentHost.Signer == "" {
		return zero, nil, errors.Join(err, fmt.Errorf("the integration's Panel manifest %s declares no host for %s", beside, name))
	}
	host := filepath.Join(local, filepath.FromSlash(panel.AgentHost.Program))
	path := filepath.Join(local, "Programs", "OpenAbstractions", "apps", name, "openabstractions-application.json")
	release, err = holdInstalledHostFiles(ctx, path, host)
	if err != nil {
		return zero, nil, fmt.Errorf("the declared host %s or its app manifest is not on this PC: %w", host, err)
	}
	descriptor, err := readApplicationManifest(ctx, path)
	if err == nil && (descriptor.Name != name || descriptor.Activation != nil || !identity.SameSubjectProgram(descriptor.Program, host)) {
		err = fmt.Errorf("the installed %s app manifest names another program than its integration declares", name)
	}
	if err != nil {
		return zero, nil, errors.Join(err, release())
	}
	return descriptor, release, nil
}

// connectInstalledHostAtInstall registers the declared host program while
// the integration's installer runs: installing is the connection (owner
// rule 2026-12-19). The runtime gives the app its name with no question when
// the installed integration declares that program and the program carries
// the declared signer. When OpenAbstractions cannot take the registration
// now, or the host program is not on this PC, the installation goes on
// and the app connects at its next start.
func connectInstalledHostAtInstall(ctx context.Context, party setup.AgentParty, diagnostics io.Writer) {
	descriptor, release, err := installedHostDescriptor(ctx, party)
	if err != nil {
		fmt.Fprintln(diagnostics, "OA:", party, "connects at its next start; its host was not registered while installing:", err)
		return
	}
	defer func() {
		if err := release(); err != nil {
			fmt.Fprintln(diagnostics, "OpenAbstractions: the held host files could not be released:", err)
		}
	}()
	if _, err := (&servicePanel{}).connectApplication(ctx, descriptor); err != nil {
		fmt.Fprintln(diagnostics, "OA:", party, "connects at its next start; the registration while installing ended:", err)
		return
	}
	fmt.Fprintln(diagnostics, "OA:", party, "is connected.")
}
