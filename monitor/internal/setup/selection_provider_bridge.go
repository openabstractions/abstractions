package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The Setup engine whose provider holds its package
// selection and picture models (product.EngineInstall Selection).
var selectionProviderID, _ = product.SetupSelectionHeld()

// selectionProgram is that provider's program and selectionPackageProgram the
// program inside its engine package, both from the component table.
var (
	selectionProgram, _        = product.SetupProgram(selectionProviderID)
	selectionPackageProgram, _ = product.SetupPackageProgram(selectionProviderID)
)

// defaultSelectionProviderFolders asks the installed provider for its private state
// path and the folder Setup downloads model files into, within the caller's
// ctx. An answer ctx ended before is unavailable, which says nothing about
// whether the provider is installed.
func defaultSelectionProviderFolders(ctx context.Context) (root, downloads string, err error) {
	info, err := readSelectionProviderInfo(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", fmt.Errorf("%s's answer is unavailable: %w", portableProviderTitle, err)
		}
		return "", "", err
	}
	return info.ProviderRoot, info.DownloadDir, nil
}

// SelectionProviderID reads the installed provider's fixed declaration identity
// without a deep model hash. A current public registry candidate must still be
// checked before saving or using a selection policy.
func SelectionProviderID(ctx context.Context) (string, error) {
	info, err := readSelectionProviderInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.ProviderID, nil
}

// ProbeSelectionProvider is a deep recovery check. It may hash the large private model
// snapshot; ordinary setup Status must not call it on every progress poll.
func ProbeSelectionProvider(ctx context.Context, providerRoot string) (bool, error) {
	info, err := readSelectionProviderInfo(ctx)
	if err != nil {
		return false, err
	}
	if !samePrivatePath(info.ProviderRoot, providerRoot) {
		return false, fmt.Errorf("%s provider root changed", portableProviderTitle)
	}
	return verifySelectionProvider(ctx)
}

// ConfigureSelectionProvider passes four already staged fixed artifacts to the installed
// OA provider CLI. Its private setup code verifies the backend and model pins.
// The provider moves each model download into its models folder by rename;
// progress is indeterminate during that step, then complete only after a
// fresh deep verification. No engine process or shell is launched here.
func ConfigureSelectionProvider(ctx context.Context, providerRoot, mainPath, encoderPath, vaePath, backendArchivePath string,
	progress func(int64, int64) error, replace bool) error {
	info, active, err := readProviderBinding(ctx)
	if err != nil {
		return err
	}
	if active == nil {
		return fmt.Errorf("Setup has no installed %s version to configure", portableProviderTitle)
	}
	if !samePrivatePath(info.ProviderRoot, providerRoot) {
		return fmt.Errorf("%s provider root changed", portableProviderTitle)
	}
	for _, path := range []string{mainPath, encoderPath, vaePath, backendArchivePath} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%s setup needs absolute verified staging paths", portableProviderTitle)
		}
		stat, err := os.Lstat(path)
		if err != nil || !stat.Mode().IsRegular() {
			return fmt.Errorf("%s setup input is missing or is not a regular file", portableProviderTitle)
		}
	}
	if err := selectionProviderAppInstalled(*active); err != nil {
		return err
	}
	if info.SelectionPresent && !replace {
		verified, err := verifySelectionProvider(ctx)
		if err != nil {
			return err
		}
		if verified {
			return nil
		}
		// A verified model and selection whose engine files lack the
		// read-only folder ACL (inference CONTRACT.md INF-F3) verify
		// incomplete. The engine-files step installs them and leaves the
		// private model as it is.
		if _, err := providerSetupCLI(selectionProviderCLI).installReviewedEngineFiles(ctx, backendArchivePath); err != nil {
			return err
		}
		verified, err = verifySelectionProvider(ctx)
		if err != nil {
			return err
		}
		if !verified {
			return fmt.Errorf("existing %s selection is incomplete after its engine files were installed (%s configure --activate-reviewed-package --engine-files-only); it needs explicit recovery or replacement", portableProviderTitle, selectionProgram)
		}
		if progress != nil {
			return progress(1, 1)
		}
		return nil
	}
	if progress != nil {
		if err := progress(0, 0); err != nil {
			return err
		}
	}
	paths := pictureFiles{Main: mainPath, Encoder: encoderPath, VAE: vaePath}
	if _, err := providerSetupCLI(selectionProviderCLI).configureReviewedPicture(ctx, active.Version, paths, backendArchivePath, replace); err != nil {
		return err
	}
	verified, err := verifySelectionProvider(ctx)
	if err != nil {
		return err
	}
	if !verified {
		return fmt.Errorf("%s configure returned without a verified provider setup", portableProviderTitle)
	}
	if progress != nil {
		return progress(1, 1)
	}
	return nil
}

// PictureModelIDs are the models Setup can stage on this machine: the
// starter model and each offered plan's model.
func PictureModelIDs() []string { return pictureModelIDs() }

func pictureModelIDs() []string {
	ids := []string{BF16ModelID}
	for _, plan := range PictureModelChoices() {
		ids = append(ids, plan.Model)
	}
	return ids
}

// SelectionProviderStagedModels reads the picture models the installed provider has
// staged on this machine, from its setup-info. The provider is the authority
// for that list: a model this Setup does not know, such as one a newer
// provider staged, is left out and logged once per process.
func SelectionProviderStagedModels(ctx context.Context) ([]string, error) {
	info, err := readSelectionProviderInfo(ctx)
	if err != nil {
		return nil, err
	}
	known := pictureModelIDs()
	var staged []string
	for _, id := range info.StagedModels {
		if slices.Contains(known, id) {
			staged = append(staged, id)
			continue
		}
		if _, logged := unknownStagedModels.LoadOrStore(id, true); !logged {
			logUnknownModel("Setup leaves out picture model %q, which the %s provider staged and this Setup does not know", id, portableProviderTitle)
		}
	}
	return staged, nil
}

// unknownStagedModels are the unknown staged models already logged.
var unknownStagedModels sync.Map

// logUnknownModel writes one log line; tests replace it.
var logUnknownModel = func(format string, args ...any) {
	slog.Info(fmt.Sprintf(format, args...), "component", "setup")
}

// StageSelectionProviderModel adds one offered model to the configured provider with
// its verified downloads (role to absolute path); a role the provider
// already holds by digest passes no file. The provider verifies every pin
// and publishes the model last; a fresh deep verification follows.
func StageSelectionProviderModel(ctx context.Context, providerRoot, model string, files map[string]string, progress func(int64, int64) error) error {
	info, err := readSelectionProviderInfo(ctx)
	if err != nil {
		return err
	}
	if !samePrivatePath(info.ProviderRoot, providerRoot) {
		return fmt.Errorf("%s provider root changed", portableProviderTitle)
	}
	if !slices.Contains(pictureModelIDs()[1:], model) {
		return fmt.Errorf("%q is no offered picture model", model)
	}
	paths := make(map[string]string, len(files))
	for _, role := range setupModelRoles {
		path, ok := files[role]
		if !ok {
			continue
		}
		stat, err := os.Lstat(path)
		if !filepath.IsAbs(path) || err != nil || !stat.Mode().IsRegular() {
			return fmt.Errorf("%s model setup needs absolute verified staging paths", portableProviderTitle)
		}
		paths[role] = path
	}
	if len(paths) != len(files) {
		return fmt.Errorf("%s model setup names an unknown file role", portableProviderTitle)
	}
	if progress != nil {
		if err := progress(0, 0); err != nil {
			return err
		}
	}
	if _, err := providerSetupCLI(selectionProviderCLI).addPictureModel(ctx, model, paths); err != nil {
		return err
	}
	verified, err := verifySelectionProvider(ctx)
	if err != nil {
		return err
	}
	if !verified {
		return fmt.Errorf("%s model add returned without a verified provider setup", portableProviderTitle)
	}
	if progress != nil {
		return progress(1, 1)
	}
	return nil
}

// reviewedSelectionProviderArchive checks the receipt and files of the selection provider
// version Setup's journal names as the one in use.
func reviewedSelectionProviderArchive(active Artifact) error {
	destination, err := installPath(active)
	if err != nil {
		return err
	}
	installed, err := ArchiveInstalled(active, destination)
	if err != nil {
		return err
	}
	if !installed {
		return fmt.Errorf("reviewed %s app archive is not installed", portableProviderTitle)
	}
	return nil
}

// selectionProviderJournal is Setup's plan journal; tests replace it.
var selectionProviderJournal = DefaultJournal

// activeSelectionProvider is the selection provider version Setup's journal names as the one in
// use (journal.go activeArtifact): the plan's package once installed, the
// retained version while an update proceeds. Nil when none is installed.
func activeSelectionProvider(ctx context.Context) (*Artifact, error) {
	journal, err := selectionProviderJournal()
	if err != nil {
		return nil, err
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return nil, err
	}
	active, err := journal.cataloguedActiveArtifact(state, firstPortableEngine.Component)
	if errors.Is(err, errUnknownInstalledPin) {
		return nil, fmt.Errorf("the installed %s pin is not known to this release", portableProviderTitle)
	}
	if err != nil {
		return nil, nil
	}
	return &active, nil
}

func portablePictureRuntime() starterPictureRecipe {
	return starterPictureRecipe{
		engine: SelectionEngine, plan: func(Journal) ModelPlan { return ApprovedBF16Plan() }, fixedController: panelPictureController,
		installedFallback: true, accountDefault: true,
		starterJournal: portableStarterModelJournal, providerChoices: PictureModelChoices, recordInstalled: RecordInstalledSelectionProvider,
		catalog: catalogPictureRecipe{packageProof: portablePicturePackageProof, installedDeclaration: true},
	}
}

func portablePicturePackageProof(ctx context.Context, journal Journal, state State, _ fwire.DeclarationWithExtensions, plan ModelPlan) (catalogPicturePackage, error) {
	component := firstPortableEngine.Component
	artifact, err := journal.cataloguedActiveArtifact(state, component)
	if err != nil || state.Effects[component].Removing {
		return catalogPicturePackage{}, fmt.Errorf("The current %s package is unavailable in the approved Setup record.", portableProviderTitle)
	}
	destination, err := installPath(artifact)
	if err != nil {
		return catalogPicturePackage{}, fmt.Errorf("The current %s package path could not be checked.", portableProviderTitle)
	}
	receipt, err := ArchiveReceiptMatches(artifact, destination)
	if err != nil || !receipt {
		return catalogPicturePackage{}, fmt.Errorf("The current %s package receipt could not be checked.", portableProviderTitle)
	}
	installed, err := fileid.Resolve(ctx, fileid.Self, destination, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil || !installed.IsDir() {
		return catalogPicturePackage{}, fmt.Errorf("The current %s package folder could not be checked.", portableProviderTitle)
	}
	// The provider reads its own selection; its setup-info names the
	// selected version, checked against this artifact's pins, and the
	// models it serves.
	selected, active, err := readProviderBinding(ctx)
	if err != nil || active == nil || selected.ActivePackage == nil {
		return catalogPicturePackage{}, fmt.Errorf("The account's %s selection could not be read.", portableProviderTitle)
	}
	if active.Version != artifact.Version || !slices.Contains(selected.StagedModels, plan.Model) {
		return catalogPicturePackage{}, fmt.Errorf("The exact model and released package do not match the account's %s selection.", portableProviderTitle)
	}
	return catalogPicturePackage{artifact: artifact, rootKey: installed.Key(), selection: selected}, nil
}

// One successful setup-info settles the backfill for this process.
var selectionProviderRecord struct {
	sync.Mutex
	done, running bool
	failed        time.Time
}

// Backfill failures wait for the next retry window. Tests can advance the clock.
var (
	selectionProviderRecordRetry = time.Minute
	selectionProviderNow         = time.Now
)

// RecordInstalledSelectionProvider runs the installed selection provider's setup-info
// once per process. A provider whose state folder has no installed.json
// writes one before it exits 0 (its writeSetupInfo), and the runtime
// lists that folder's models from it. Without an installed provider, or
// while another call runs, it does nothing. After a failure it waits at
// least a minute before it runs the provider again.
func RecordInstalledSelectionProvider(ctx context.Context) error {
	if providerHomeAllowed() != nil {
		return nil
	}
	selectionProviderRecord.Lock()
	if selectionProviderRecord.done || selectionProviderRecord.running ||
		!selectionProviderRecord.failed.IsZero() && selectionProviderNow().Sub(selectionProviderRecord.failed) < selectionProviderRecordRetry {
		selectionProviderRecord.Unlock()
		return nil
	}
	selectionProviderRecord.running = true
	selectionProviderRecord.Unlock()
	err := runSelectionProviderSetupInfo(ctx)
	selectionProviderRecord.Lock()
	defer selectionProviderRecord.Unlock()
	selectionProviderRecord.running = false
	if err != nil {
		selectionProviderRecord.failed = selectionProviderNow()
	}
	return err
}

// runSelectionProviderSetupInfo runs setup-info when Setup's journal names an
// installed selection provider, and marks the record done when it exits 0.
func runSelectionProviderSetupInfo(ctx context.Context) error {
	active, err := activeSelectionProvider(ctx)
	if err != nil || active == nil {
		return err
	}
	if _, err := providerSetupCLI(selectionProviderCLI).readSetupInfo(ctx); err != nil {
		return err
	}
	selectionProviderRecord.Lock()
	selectionProviderRecord.done = true
	selectionProviderRecord.Unlock()
	return nil
}

func readSelectionProviderInfo(ctx context.Context) (setupInfoReply, error) {
	info, _, err := readProviderBinding(ctx)
	return info, err
}

// readProviderBinding reads the provider's setup-info and checks the version
// its selection binds against the one Setup's journal names.
func readProviderBinding(ctx context.Context) (setupInfoReply, *Artifact, error) {
	raw, err := providerSetupCLI(selectionProviderCLI).readSetupInfo(ctx)
	if err != nil {
		return setupInfoReply{}, nil, err
	}
	active, err := activeSelectionProvider(ctx)
	if err != nil {
		return setupInfoReply{}, nil, err
	}
	info, err := parseSelectionProviderInfo(raw, active)
	if err != nil {
		return setupInfoReply{}, nil, err
	}
	return info, active, nil
}

// parseSelectionProviderInfo accepts a reply version 2 whose active package is the
// version Setup's journal names as in use: its program lies inside that
// version's install folder, and the provider's table entry for it carries the
// pin's archive and pairing. The provider and the bridge come from one
// release (DECISION 2026-10-01, point 6), so no other reply version is read.
func parseSelectionProviderInfo(raw []byte, active *Artifact) (setupInfoReply, error) {
	var info setupInfoReply
	if err := decodeProviderReply(raw, &info); err != nil {
		return setupInfoReply{}, err
	}
	if info.Version != 2 || info.ProviderID != selectionProviderID ||
		!filepath.IsAbs(info.ProviderRoot) || len(info.ProviderRoot) > 4096 || len(info.KnownPackages) == 0 ||
		info.SelectionPresent != (info.ActivePackage != nil) {
		return setupInfoReply{}, fmt.Errorf("installed %s provider returned invalid setup identity", portableProviderTitle)
	}
	data, err := layout.AccountData()
	if err != nil {
		return setupInfoReply{}, err
	}
	if !insidePath(data, info.ProviderRoot) {
		return setupInfoReply{}, fmt.Errorf("installed %s provider root is outside this account's data folder", portableProviderTitle)
	}
	if !filepath.IsAbs(info.DownloadDir) || !insidePath(info.ProviderRoot, info.DownloadDir) {
		return setupInfoReply{}, fmt.Errorf("installed %s provider names no download folder inside its root", portableProviderTitle)
	}
	if info.ActivePackage == nil {
		return info, nil
	}
	if active == nil {
		return setupInfoReply{}, fmt.Errorf("the %s provider runs a version Setup has not installed", portableProviderTitle)
	}
	program := info.ActivePackage.Program
	if !filepath.IsAbs(program) || len(program) > 4096 || info.ActivePackage.Version != active.Version {
		return setupInfoReply{}, fmt.Errorf("the %s provider runs version %s and Setup's installed version is %s", portableProviderTitle, info.ActivePackage.Version, active.Version)
	}
	destination, err := installPath(*active)
	if err != nil {
		return setupInfoReply{}, err
	}
	if !insidePath(destination, program) || !identity.SamePathName(filepath.Base(program), selectionPackageProgram) {
		return setupInfoReply{}, fmt.Errorf("installed %s provider package path differs from Setup's installed version", portableProviderTitle)
	}
	if err := knownSelectionProviderPackage(info, *active); err != nil {
		return setupInfoReply{}, err
	}
	return info, nil
}

// knownSelectionProviderPackage compares a selection provider pin with the provider's table
// entry of the same version: the archive SHA-256 and, where the pin carries
// them, the tested backend archive and model revision.
func knownSelectionProviderPackage(info setupInfoReply, a Artifact) error {
	for _, known := range info.KnownPackages {
		if known.Version != a.Version {
			continue
		}
		if !strings.EqualFold(known.ArchiveSHA256, a.SHA256) {
			return fmt.Errorf("the %s provider's %s is another archive than Setup's pin", portableProviderTitle, a.Version)
		}
		if a.TestedBackendSHA256 != "" && !strings.EqualFold(known.BackendArchiveSHA256, a.TestedBackendSHA256) ||
			a.TestedModelRevision != "" && known.ModelRevision != a.TestedModelRevision {
			return fmt.Errorf("the %s provider pairs %s with another backend or model than Setup's pin", portableProviderTitle, a.Version)
		}
		return nil
	}
	return fmt.Errorf("the installed %s provider cannot run version %s", portableProviderTitle, a.Version)
}

func verifySelectionProvider(ctx context.Context) (bool, error) {
	raw, err := providerSetupCLI(selectionProviderCLI).verifySetup(ctx)
	if err != nil {
		return false, err
	}
	var proof verificationReply
	if err := decodeProviderReply(raw, &proof); err != nil {
		return false, err
	}
	if proof.Version != 1 {
		return false, fmt.Errorf("installed %s provider returned unknown verification version", portableProviderTitle)
	}
	return proof.Verified, nil
}

func decodeProviderReply(raw []byte, target any) error {
	if len(raw) == 0 || len(raw) > maxProviderReply {
		return fmt.Errorf("installed %s reply has invalid size", portableProviderTitle)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("installed %s reply: %w", portableProviderTitle, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("installed %s returned trailing data", portableProviderTitle)
	}
	return nil
}

// selectionProviderCLI and selectionProviderAppInstalled are the installed provider and the
// reviewed app check; tests replace them.
var (
	selectionProviderCLI          = runSelectionProviderCLI
	selectionProviderAppInstalled = reviewedSelectionProviderArchive
)

func runSelectionProviderCLI(ctx context.Context, args ...string) ([]byte, error) {
	if err := providerHomeAllowed(); err != nil {
		return nil, err
	}
	status, err := SelectionProviderFeatureStatus()
	if err != nil {
		return nil, err
	}
	if !status.Installed {
		return nil, errors.New(status.Reason)
	}
	panel, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if selectionProgram == "" {
		return nil, fmt.Errorf("no installed component ships the %s provider", portableProviderTitle)
	}
	program := filepath.Join(filepath.Dir(panel), selectionProgram+".exe")
	command := childproc.Hidden(exec.CommandContext(ctx, program, args...))
	var output, failure cappedReply
	command.Stdout = &output
	command.Stderr = &failure
	if err := command.Run(); err != nil {
		return nil, providerFailure(portableProviderTitle, failure.String(), err)
	}
	return output.Bytes(), nil
}

// samePrivatePath reports whether two folders are one: by file identity
// (identity.SameFile) when both exist, else by their exact cleaned spelling.
func samePrivatePath(first, second string) bool {
	if first == "" || second == "" {
		return false
	}
	if same, err := identity.SameFile(first, second); err == nil {
		return same
	}
	return filepath.Clean(first) == filepath.Clean(second)
}

// insidePath reports whether child lies inside root.
func insidePath(root, child string) bool { return identity.Inside(child, root) }

var portableProviderTitle, _ = product.EngineName(selectionProviderID)

const portableStarterModelJournal = "model.json"

var selectionProviderPackageLifecycle = packageLifecycle{
	health:        checkPortablePicturePackage,
	activate:      activatePortablePicturePackage,
	afterActivate: "selection-activate",
}

func checkPortablePicturePackage(ctx context.Context, a Artifact, root string) error {
	raw, err := providerSetupCLI(selectionProviderCLI).checkPackage(ctx, a.Version, root)
	if providerExitCode(err) == setupRefusedExit {
		return unhealthy("the OpenAbstractions %s refused the staged version: %v", portableProviderTitle, err)
	}
	if err != nil {
		return err
	}
	var reply packageCheckReply
	if err := decodeProviderReply(raw, &reply); err != nil {
		return err
	}
	if reply.Version != 1 || !reply.OK {
		return fmt.Errorf("installed %s returned an unknown package check reply", portableProviderTitle)
	}
	if a.TestedBackendSHA256 == "" || !strings.EqualFold(reply.BackendArchiveSHA256, a.TestedBackendSHA256) || reply.ModelRevision != a.TestedModelRevision {
		return unhealthy("the OpenAbstractions %s pairs %s with engine archive %s and model %s; the catalog's pin was tested with %s and %s",
			portableProviderTitle, a.Version, reply.BackendArchiveSHA256, reply.ModelRevision, a.TestedBackendSHA256, a.TestedModelRevision)
	}
	return nil
}

func selectPortablePicturePackage(ctx context.Context, r Runner, a Artifact) error {
	archive := stagedPortableBackendArchive(ctx, filepath.Join(filepath.Dir(r.Journal.Path), portableStarterModelJournal))
	raw, err := providerSetupCLI(selectionProviderCLI).activatePackage(ctx, a.Version, archive)
	if err != nil {
		return err
	}
	var reply packageActivationReply
	if err := decodeProviderReply(raw, &reply); err != nil {
		return err
	}
	if reply.Version != 1 || !reply.OK || reply.ActiveVersion != a.Version {
		return fmt.Errorf("installed %s did not confirm the activation", portableProviderTitle)
	}
	return nil
}

func activatePortablePicturePackage(ctx context.Context, r Runner, a Artifact, _ Effect) error {
	err := selectPortablePicturePackage(ctx, r, a)
	if providerExitCode(err) == setupRefusedExit {
		return unhealthy("the %s refused to activate %s: %v", portableProviderTitle, a.Version, err)
	}
	if err != nil {
		return fmt.Errorf("the %s did not confirm activation of %s: %w", portableProviderTitle, a.Version, err)
	}
	// Activation marks its model records for a fresh provider check.
	if err := clearPortableModelRecords(ctx, filepath.Dir(r.Journal.Path)); err != nil {
		return fmt.Errorf("the %s activated %s; its picture model record could not be updated: %w", portableProviderTitle, a.Version, err)
	}
	return nil
}

func stagedPortableBackendArchive(ctx context.Context, journal string) string {
	plan := ApprovedBF16Plan()
	controller := ModelController{Plan: &plan, JournalPath: journal}
	state, err := controller.load(ctx)
	if err != nil {
		return ""
	}
	backend, ok := controller.asset(pictureBackendAssetID)
	effect := state.Effects[pictureBackendAssetID]
	if !ok || effect.Phase != Verified || effect.StagedPath == "" || checkModelStage(ctx, effect.StagedPath, backend.Download) != nil {
		return ""
	}
	return effect.StagedPath
}

func clearPortableModelRecords(ctx context.Context, dir string) error {
	starter := ApprovedBF16Plan()
	controllers := []ModelController{{Plan: &starter, JournalPath: filepath.Join(dir, portableStarterModelJournal)}}
	for _, plan := range PictureModelChoices() {
		controllers = append(controllers, ModelController{Plan: &plan, JournalPath: filepath.Join(dir, "model-"+strings.TrimPrefix(plan.Model, "user.")+".json")})
	}
	for _, c := range controllers {
		if _, err := os.Stat(c.JournalPath); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := c.withProviderOperation(ctx, func() error { return c.clearConfigured(ctx) }); err != nil {
			return err
		}
	}
	return nil
}
