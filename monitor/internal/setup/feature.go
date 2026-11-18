package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// FeatureStatus is the installed core MSI's native provider feature state.
// Provider binaries and their engines and models have separate states.
type FeatureStatus struct {
	Available bool   `json:"available"`
	Installed bool   `json:"installed"`
	Reason    string `json:"reason,omitempty"`
	// Unsupported marks a refusal by this computer's platform. Any other
	// unavailable feature waits for the installed OpenAbstractions.
	Unsupported bool `json:"unsupported,omitempty"`
	// Download is the release page of the engine's own installer while its
	// adapter is missing; the Catalog row's "Get engine" opens it.
	Download string `json:"download,omitempty"`
}

// EngineInstaller is a catalog engine's own installer (installer/engines/
// engines.tsv, ruling 2026-11-28 engine installers): its title, the provider
// program it places beside the Panel, the release page that publishes it and
// the oldest core it installs on.
type EngineInstaller = product.EngineInstaller

// EngineInstallerOf is the engine's own installer, false for an engine with none.
func EngineInstallerOf(engine AppID) (EngineInstaller, bool) {
	return product.EngineInstallerOf(string(engine))
}

// LemonadeFeatureStatus inspects the core MSI feature for this Panel install.
// It never changes Windows Installer state or starts a provider.
func LemonadeFeatureStatus() (FeatureStatus, error) {
	status, _, err := queryLemonadeFeature()
	return withEngineDownload(Lemonade, status), err
}

// EngineFeatureStatus accepts only the release's closed engine identities.
func EngineFeatureStatus(engine AppID) (FeatureStatus, error) {
	status, _, err := queryEngineFeature(engine)
	return withEngineDownload(engine, status), err
}

// previewCore is linked by the Windows preview packagers for cores with
// no admitted public engine download.
var previewCore string

// withEngineDownload adds the release page of the engine's own installer to
// a status that names that installer.
func withEngineDownload(engine AppID, status FeatureStatus) FeatureStatus {
	if previewCore == "1" {
		status.Download = ""
		return status
	}
	if installer, ok := EngineInstallerOf(engine); ok && !status.Installed &&
		status.Reason == adapterRestoreSentence(installer.Title) {
		status.Download = installer.Download
	}
	return status
}

// AddEngineFeature makes the engine's provider feature present. Each
// engine's adapter installs from its own installer into the core's tools
// folder (installer/engines, owner 2026-11-28): the core carries no catalog
// component. Setup only reads the adapter program and never changes Windows
// Installer state; a missing adapter answers with the sentence that names
// its installer.
func (r Runner) AddEngineFeature(ctx context.Context, engine AppID) (FeatureStatus, error) {
	if engine != Lemonade && engine != TheNoise && engine != PyTorch {
		return FeatureStatus{}, errors.New("unknown installed engine feature")
	}
	if err := ctx.Err(); err != nil {
		return FeatureStatus{}, err
	}
	check := r.featureCheck
	if check == nil {
		check = func() (FeatureStatus, error) { return EngineFeatureStatus(engine) }
	}
	status, err := check()
	if err != nil || status.Installed {
		return status, err
	}
	if status.Reason == "" {
		status.Reason = adapterRestoreSentence(engineFeatureTitle(engine))
	}
	status = withEngineDownload(engine, status)
	return status, errors.New(status.Reason)
}

// engineFeatureTitle names an engine's provider feature to the person: the
// title of its own installer. An engine without an installer stays pending.
func engineFeatureTitle(engine AppID) string {
	if installer, ok := EngineInstallerOf(engine); ok {
		return installer.Title
	}
	return "TheNoise Image"
}

// engineProgram is the provider program an engine's adapter places beside
// the Panel.
func engineProgram(engine AppID) string {
	if installer, ok := EngineInstallerOf(engine); ok {
		return installer.Program
	}
	return "thenoise-provider.exe"
}

// adapterRestoreSentence names the installer that adds an engine's adapter,
// which is titled "<title> for OpenAbstractions" (installer/engines/engines.tsv).
// An upgrade from a core that carried the adapter removes it, and this
// sentence offers it as its own install.
func adapterRestoreSentence(title string) string {
	return product.EngineInstallerSentence(title)
}

// InstalledTools is the tools folder an installed OA program runs from. One
// installation's programs share it: the Panel, the Presenter and the
// providers beside them. ok is false for a program outside a folder named
// tools, such as a development build.
func InstalledTools(program string) (tools string, ok bool) {
	tools = filepath.Dir(program)
	return tools, filepath.IsAbs(program) && identity.SamePathName(filepath.Base(tools), "tools")
}

// adapterPresence reads an engine's adapter beside the OA program that asks:
// installed when its provider program is a regular file in the
// installation's tools folder. It reads no Windows Installer state.
func adapterPresence(program, providerBinary, title string) FeatureStatus {
	tools, ok := InstalledTools(program)
	if !ok {
		return FeatureStatus{Reason: "Open the installed OpenAbstractions Panel to use " + title}
	}
	info, err := os.Lstat(filepath.Join(tools, providerBinary))
	if err == nil && info.Mode().IsRegular() {
		return FeatureStatus{Available: true, Installed: true}
	}
	if errors.Is(err, os.ErrNotExist) {
		return FeatureStatus{Reason: adapterRestoreSentence(title)}
	}
	return FeatureStatus{Reason: "Couldn't check the installed " + title + " program."}
}

// ModelHostFeatureStatus inspects the core MSI's ModelHost feature. It never
// changes Windows Installer state or starts a provider.
func ModelHostFeatureStatus() (FeatureStatus, error) {
	status, _, err := queryModelHostFeature()
	return status, err
}

// CoreProduct reads the OA core product Windows Installer installed at root
// and the install state of one of its features. An empty product is none.
type CoreProduct func(root, feature string) (product string, state FeatureState, err error)

// FeatureState is a core product feature's Windows Installer state.
type FeatureState int

const (
	// FeatureUnknown is a feature the installed product does not carry.
	FeatureUnknown FeatureState = iota
	FeatureAbsent
	FeatureLocal
	// FeatureElsewhere is any other state, such as advertised.
	FeatureElsewhere
)

// ModelHostFeatureAt inspects the ModelHost feature of the installation
// program runs from: the Panel, the Presenter or another OA program in its
// tools folder. core reads Windows Installer; nil reads this computer's.
func ModelHostFeatureAt(program string, core CoreProduct) (FeatureStatus, error) {
	status, _, err := modelHostFeatureAt(program, core)
	return status, err
}

// AddModelHostFeature requests the fixed OA-owned model-host feature through
// normal Windows Installer maintenance. It is available only from an approved
// setup plan; engine and model choices remain separate approvals.
func (r Runner) AddModelHostFeature(ctx context.Context) (FeatureStatus, error) {
	if err := ctx.Err(); err != nil {
		return FeatureStatus{}, err
	}
	homeAllowed := r.modelHostHomeAllowed
	if homeAllowed == nil {
		homeAllowed = providerHomeAllowed
	}
	if err := homeAllowed(); err != nil {
		return FeatureStatus{}, err
	}
	state, err := r.Journal.Load(ctx)
	if err != nil {
		return FeatureStatus{}, err
	}
	if state.ApprovedPlanID == "" || state.ApprovedPlanID != state.Plan.ID {
		return FeatureStatus{}, errors.New("setup plan has not been approved")
	}
	if err := r.Journal.Authorize(state.Plan); err != nil {
		return FeatureStatus{}, err
	}
	if r.modelHostFeatureAdd != nil {
		return r.modelHostFeatureAdd(ctx)
	}
	return addModelHostFeature(ctx)
}

// requireEngineFeature refuses a package whose install declaration names an
// OA engine feature this computer lacks (engineInstall). A package without
// a declared feature needs none.
func (r Runner) requireEngineFeature(a Artifact) error {
	declared, ok := engineInstall(a)
	if !ok || declared.Feature == "" {
		return nil
	}
	engine := AppID(declared.Feature)
	check := r.featureCheck
	if check == nil {
		check = func() (FeatureStatus, error) { return EngineFeatureStatus(engine) }
	}
	status, err := check()
	if err != nil {
		return err
	}
	if !status.Installed {
		if status.Reason != "" {
			return errors.New(status.Reason)
		}
		return errors.New("install the optional OpenAbstractions engine feature first")
	}
	return nil
}
