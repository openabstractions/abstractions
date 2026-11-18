package setup

import "context"

// providerSetupCLI runs one command of an installed provider's setup program
// and returns its standard output. The caller supplies process and package
// admission; the arguments are the fixed words below.
type providerSetupCLI func(context.Context, ...string) ([]byte, error)

// The setup program's words and exit codes. Setup and the installed program
// come from one release; the program's own parser reads the same words.
const (
	setupWordInfo           = "setup-info"
	setupWordVerify         = "verify-setup"
	setupWordConfigure      = "configure"
	setupWordPackage        = "package"
	setupWordModel          = "model"
	setupWordCheck          = "check"
	setupWordActivate       = "activate"
	setupWordAdd            = "add"
	setupFlagJSON           = "--json"
	setupFlagVersion        = "--version"
	setupFlagRoot           = "--root"
	setupFlagBackend        = "--vulkan-backend-archive"
	setupFlagReviewed       = "--activate-reviewed-package"
	setupFlagEngineFiles    = "--engine-files-only"
	setupFlagReplaceBackend = "--replace-backend"
	setupFlagReplaceModel   = "--replace-private-model"
	setupFlagMain           = "--bf16-main"
	setupFlagEncoder        = "--bf16-encoder"
	setupFlagVAE            = "--bf16-vae"
	setupFlagModelID        = "--id"
	setupFlagModelFile      = "--file"
	// setupRefusedExit is the exit code of a refused package or input.
	setupRefusedExit = 2
)

// setupModelRoles are the file roles a picture model add passes, in order.
var setupModelRoles = [...]string{"main", "text_encoder", "vae"}

// pictureFiles are the three verified starter model downloads.
type pictureFiles struct{ Main, Encoder, VAE string }

func (run providerSetupCLI) readSetupInfo(ctx context.Context) ([]byte, error) {
	return run(ctx, setupWordInfo, setupFlagJSON)
}

func (run providerSetupCLI) verifySetup(ctx context.Context) ([]byte, error) {
	return run(ctx, setupWordVerify, setupFlagJSON)
}

func (run providerSetupCLI) installReviewedEngineFiles(ctx context.Context, archive string) ([]byte, error) {
	return run(ctx, setupWordConfigure, setupFlagReviewed, setupFlagEngineFiles, setupFlagBackend, archive)
}

func (run providerSetupCLI) configureReviewedPicture(ctx context.Context, version string, paths pictureFiles, archive string, replace bool) ([]byte, error) {
	args := []string{setupWordConfigure, setupFlagReviewed, "--" + setupWordPackage, version, setupFlagMain,
		paths.Main, setupFlagEncoder, paths.Encoder, setupFlagVAE, paths.VAE, setupFlagBackend, archive}
	if replace {
		args = append(args, setupFlagReplaceBackend, setupFlagReplaceModel)
	}
	return run(ctx, args...)
}

func (run providerSetupCLI) addPictureModel(ctx context.Context, model string, files map[string]string) ([]byte, error) {
	args := []string{setupWordModel, setupWordAdd, setupFlagModelID, model}
	for _, role := range setupModelRoles {
		if path, ok := files[role]; ok {
			args = append(args, setupFlagModelFile, role+"="+path)
		}
	}
	return run(ctx, args...)
}

func (run providerSetupCLI) checkPackage(ctx context.Context, version, root string) ([]byte, error) {
	return run(ctx, setupWordPackage, setupWordCheck, setupFlagVersion, version, setupFlagRoot, root, setupFlagJSON)
}

func (run providerSetupCLI) activatePackage(ctx context.Context, version, archive string) ([]byte, error) {
	args := []string{setupWordPackage, setupWordActivate, setupFlagVersion, version}
	if archive != "" {
		args = append(args, setupFlagBackend, archive)
	}
	return run(ctx, args...)
}

// setupInfoReply is the reply of setup-info --json, version 2: the provider's
// private root and identity, the package the selection binds, every package
// the program can run, the picture models it serves and the download folder.
type setupInfoReply struct {
	Version          int                `json:"version"`
	ProviderRoot     string             `json:"provider_root"`
	ProviderID       string             `json:"provider_id"`
	SelectionPresent bool               `json:"selection_present"`
	ActivePackage    *activePackageInfo `json:"active_package,omitempty"`
	KnownPackages    []knownPackageInfo `json:"known_packages"`
	StagedModels     []string           `json:"staged_models"`
	DownloadDir      string             `json:"download_dir"`
}

// activePackageInfo names the selected package and its program.
type activePackageInfo struct {
	Version string `json:"version"`
	Program string `json:"program"`
}

// knownPackageInfo is one reviewed package and its runtime pairing pins.
type knownPackageInfo struct {
	Version              string `json:"version"`
	ArchiveSHA256        string `json:"archive_sha256"`
	ProgramSHA256        string `json:"program_sha256"`
	BackendArchiveSHA256 string `json:"backend_archive_sha256"`
	ModelRevision        string `json:"model_revision"`
}

// packageCheckReply is the reply of package check --json.
type packageCheckReply struct {
	Version              int    `json:"version"`
	OK                   bool   `json:"ok"`
	BackendArchiveSHA256 string `json:"backend_archive_sha256"`
	ModelRevision        string `json:"model_revision"`
}

// packageActivationReply is the reply of package activate.
type packageActivationReply struct {
	Version       int    `json:"version"`
	OK            bool   `json:"ok"`
	ActiveVersion string `json:"active_version"`
}

// verificationReply is the reply of verify-setup --json.
type verificationReply struct {
	Version  int  `json:"version"`
	Verified bool `json:"verified"`
}
