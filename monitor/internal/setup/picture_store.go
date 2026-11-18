package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/modelpack"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	"github.com/openabstractions/abstraction-resource/go/wake"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// OA's picture store is OA's own picture model folder, <LocalAppData>\OA\m\pt,
// read as the reserved inventory store oa-picture by one inventoryd provider
// Setup registers (local-stores setup_root.go). Its configuration names that
// folder alone and the catalogue digest of every picture model file Setup
// offers, so the storage inventory reports each staged file by the digest
// Setup verified, without hashing it again. The router lists an engine's
// picture model while the store holds every file of it (router ROUTE-E1).
const (
	pictureStoreProvider = "oa-setup-picture"
	pictureStoreEndpoint = "oa_setup_picture"
	pictureStoreContract = "abstraction.storage/inventory-source@1"
)

// pictureStoreRecord is Setup's exact picture-store declaration. A
// confirmed registration the registry no longer lists stays absent.
// DeclareUnresolved records an attempt that may have reached Registry.
// An older unconfirmed record without this marker can still be declared.
type pictureStoreRecord struct {
	Declaration       fwire.DeclarationWithExtensions `json:"declaration"`
	Confirmed         bool                            `json:"confirmed,omitempty"`
	DeclareUnresolved bool                            `json:"declare_unresolved,omitempty"`
	// Restoring marks a store a Presenter start declares again after the
	// registry lost it; a start that stopped goes on from it.
	Restoring bool `json:"restoring,omitempty"`
}

// pictureStoreRoot is OA's picture model folder, the parent of every set
// folder Setup stages picture models in (stagedRuntime.modelStage).
func pictureStoreRoot(home Home) string { return filepath.Join(home.Data, "OA", "m", "pt") }

// pictureStoreConfig is the inventoryd configuration Setup writes for it.
func pictureStoreConfig(home Home) string {
	return filepath.Join(home.Config, "picture-store", "inventoryd.json")
}

// pictureStoreCatalogue is the picture store's catalogue: every file of
// every image set a staged engine offers and of every model host picture
// set, at the path it is staged at below the store root, with the engine
// table's size, SHA-256 and role, and each set as a model made of its files.
func pictureStoreCatalogue() ([]storeconfig.PinnedFile, []storeconfig.PinnedModel) {
	var files []storeconfig.PinnedFile
	var models []storeconfig.PinnedModel
	seen := map[string]bool{}
	rt, _ := pictureStoreRuntime()
	stage := filepath.Base(rt.modelStage(Home{}))
	for _, offer := range PictureModelOffers(Journal{}, rt.engine) {
		set, ok := catalogOffer(rt.pkg, offer.Plan.Model)
		if !ok || !slices.Contains(set.Modalities, "image") {
			continue
		}
		model := storeconfig.PinnedModel{Name: set.Model}
		for _, f := range set.Files {
			p := path.Join(stage, f.Path)
			model.Files = append(model.Files, p)
			if seen[p] {
				continue
			}
			seen[p] = true
			files = append(files, storeconfig.PinnedFile{Path: p, Size: f.Artifact.Size, SHA256: strings.TrimPrefix(f.Artifact.Digest, "sha256:"), Role: f.Role})
		}
		models = append(models, model)
	}
	for _, set := range MediaSets() {
		setFiles, model := mediaCatalogue(set)
		for _, f := range setFiles {
			if !seen[f.Path] {
				seen[f.Path] = true
				files = append(files, f)
			}
		}
		models = append(models, model)
	}
	return files, models
}

// pictureStoreDeclaration is the inventoryd provider reading the store's
// configuration and nothing else.
func pictureStoreDeclaration(program, config string) fwire.DeclarationWithExtensions {
	return fwire.DeclarationWithExtensions{Declaration: fwire.Declaration{Name: pictureStoreProvider, Program: program,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", config, "--config-roots-only"},
		Endpoint:  pictureStoreEndpoint, Transport: fwire.DeclarationTransportNative,
		Contracts: []string{pictureStoreContract}, Resources: []string{"store:" + storeconfig.SetupPictureStore},
		Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}, SupportedExtensions: []fwire.DeclarationExtension{}}
}

// installedPictureStoreProgram finds inventoryd beside the Panel. Tests supply
// the sibling path from their isolated installation.
var installedPictureStoreProgram = func() (string, error) {
	panel, err := os.Executable()
	if err != nil {
		return "", err
	}
	program := filepath.Join(filepath.Dir(panel), "inventoryd.exe")
	if info, err := os.Lstat(program); err != nil || !info.Mode().IsRegular() {
		return "", nil
	}
	return program, nil
}

// installedPictureStoreDeclaration is the exact store declaration for the
// installed inventoryd beside this Panel.
func installedPictureStoreDeclaration(home Home) (fwire.DeclarationWithExtensions, error) {
	program, err := installedPictureStoreProgram()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	if program == "" {
		return fwire.DeclarationWithExtensions{}, errPictureStoreProgramUnavailable
	}
	return pictureStoreDeclaration(program, pictureStoreConfig(home)), nil
}

// registerPictureStoreAt refreshes the catalogue during Configure, finishes a
// first registration and confirms Setup's record only after the accepted
// inventory read. Use the same Registry snapshot for checking the engine and
// for the store registration revision.
func registerPictureStoreAt(ctx context.Context, journal Journal, home Home, program string, checkEngine func(fwire.DeclarationListV2, State) error) error {
	state, err := journal.Load(ctx)
	if err != nil {
		return err
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return errors.New("the app registry is unavailable")
	}
	page, err := pictureSetupDeclarations(ctx, registry)
	if err != nil {
		return err
	}
	if checkEngine != nil {
		if err := checkEngine(page, state); err != nil {
			return err
		}
	}
	if program == "" {
		return errPictureStoreProgramUnavailable
	}
	if _, err := os.Stat(pictureStoreRoot(home)); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the verified picture folder is missing", errPictureStoreInventory)
	}
	declaration := wireEmptyLists(pictureStoreDeclaration(program, pictureStoreConfig(home)))
	row, err := registryRow(page, pictureStoreProvider)
	if err != nil {
		return err
	}
	prior := state.PictureStore
	if row == nil && prior != nil && prior.DeclareUnresolved {
		return fmt.Errorf("%w: an earlier declaration has no exact registry readback", errPictureStoreInventory)
	}
	if row != nil || prior != nil && prior.Confirmed {
		if err := checkListedPictureStore(row, declaration); err != nil {
			return err
		}
	}
	if config, err := refreshPictureStoreConfig(ctx, home); err != nil || config == "" {
		if err != nil && !errors.Is(err, errPictureStoreConfigWrite) {
			return err
		}
		return errors.Join(errPictureStoreConfigWrite, diagnoseListedPictureStore(page, declaration))
	}
	if row == nil {
		prior, err = declarePictureStore(ctx, journal, registry, page.Revision, prior, declaration, func(readback fwire.DeclarationListV2) error {
			if checkEngine != nil {
				return checkEngine(readback, state)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	// The catalogue CAS and a cold store start can take time. Recheck both
	// registrations at the accepted inventory read before confirming.
	page, err = waitPictureStoreRead(ctx, registry, declaration, pictureStoreWait)
	if err != nil {
		return err
	}
	if checkEngine != nil {
		if err := checkEngine(page, state); err != nil {
			return err
		}
	}
	KeepStoreConfigKeys(ctx, program, pictureStoreProvider)
	return journal.changePictureStore(ctx, prior, &pictureStoreRecord{Declaration: declaration, Confirmed: true})
}

// KeepStoreConfigKeys lists inventoryd's configuration keys on its store
// registration. A failure leaves the store served from its configuration
// file, writes a log line, and is tried again on Setup's next run.
func KeepStoreConfigKeys(ctx context.Context, program, facet string) {
	registry, err := SetupStoreRegistry(ctx)
	if err == nil {
		err = EnsureStoreConfigKeys(ctx, registry, program, facet)
	}
	if err != nil {
		slog.Warn("{facet} settings keys not registered: {cause}", "component", "setup", "facet", facet, "cause", err)
	}
}

// declarePictureStore saves an unresolved mark before its one Declare
// (engine ruling, question 57). Only a clear conflict or invalid reply
// clears the mark; every other outcome keeps it.
func declarePictureStore(ctx context.Context, journal Journal, registry engineRegistry, revision string, prior *pictureStoreRecord, declaration fwire.DeclarationWithExtensions, checkEngine func(fwire.DeclarationListV2) error) (*pictureStoreRecord, error) {
	intent := &pictureStoreRecord{Declaration: declaration, DeclareUnresolved: true, Restoring: prior != nil && prior.Restoring}
	if err := journal.changePictureStore(ctx, prior, intent); err != nil {
		return nil, err
	}
	change, declareErr := registry.Declare(ctx, revision, declaration)
	var refused error
	if declareErr == nil && change.Outcome != fwire.DeclarationEditOutcomeApplied {
		refused = errors.New("the registry did not confirm OA's picture store: " + change.Outcome.String())
	}
	readback, err := pictureSetupDeclarations(ctx, registry)
	if err == nil {
		err = diagnoseListedPictureStore(readback, declaration)
	}
	if err == nil {
		err = checkEngine(readback)
	}
	if declareErr == nil && (change.Outcome == fwire.DeclarationEditOutcomeConflict || change.Outcome == fwire.DeclarationEditOutcomeInvalid) {
		// Registry explicitly rejected this edit. A later Configure can
		// retry from the unconfirmed record and a fresh absence read.
		declined := &pictureStoreRecord{Declaration: declaration, Restoring: intent.Restoring}
		refused = errors.Join(refused, journal.changePictureStore(ctx, intent, declined))
	}
	if err != nil || refused != nil {
		return nil, errors.Join(declareErr, refused, err)
	}
	return intent, nil
}

var errPictureStoreConfigWrite = errors.New("the picture store settings could not be updated")

// refreshPictureStoreConfig writes Setup's fixed catalogue after validating
// its model folder and pins. Configuration errors use one path-free result.
func refreshPictureStoreConfig(ctx context.Context, home Home) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root := pictureStoreRoot(home)
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.IsDir() {
		return "", errPictureStoreConfigWrite
	}
	selected, err := setupStoreFolder(root, storeconfig.SetupPictureStore)
	if err != nil {
		return "", errPictureStoreConfigWrite
	}
	selected.Files, selected.Models = pictureStoreCatalogue()
	config, err := setupStoreDocument(selected)
	if err != nil {
		return "", errPictureStoreConfigWrite
	}
	file := pictureStoreConfig(home)
	if err := writePictureStoreConfig(ctx, file, config); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errPictureStoreConfigWrite
	}
	KeepStoreRoot(ctx, storeconfig.SetupPictureStore, selected.Path)
	return file, nil
}

// writePictureStoreConfig writes Setup's fixed private catalogue through
// the same CAS as its other records. Repairing an unreadable old value does
// not read it. A bounded readback can reconcile a completed replacement
// whose final filesystem operation returned an error.
func writePictureStoreConfig(ctx context.Context, file string, config []byte) error {
	const limit = 1 << 20
	if len(config) > limit {
		return cas.ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := cas.ChangeLimitContext(ctx, file, limit, func([]byte) ([]byte, error) { return config, nil })
	if err != nil && ctx.Err() == nil {
		// An old value Setup cannot read, such as an oversized file or a link
		// a confined read refuses, is replaced in place without reading it.
		err = cas.ReplaceLimit(file, limit, config)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		current, readErr := cas.ReadLimitContext(ctx, file, limit)
		if readErr == nil && bytes.Equal(current, config) {
			return nil
		}
	}
	return err
}

// changePictureStore records a registration against the loaded journal row.
func (j Journal) changePictureStore(ctx context.Context, prior, record *pictureStoreRecord) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(state.PictureStore, prior) {
			return nil, errors.New("the picture store record changed during registration")
		}
		if reflect.DeepEqual(state.PictureStore, record) {
			return raw, nil
		}
		state.PictureStore = record
		return json.Marshal(state)
	})
}

var (
	errPictureStoreRegistrationMissing = errors.New("the picture store registration is missing")
	errPictureStoreRegistrationChanged = errors.New("the listed picture store differs from the approved declaration")
	errPictureStoreProgramUnavailable  = errors.New("the installed picture store program is unavailable")
	errPictureStoreStarting            = errors.New("Waiting for the picture model to become ready")
	errPictureStoreInventory           = errors.New("Couldn't check OpenAbstractions' picture store inventory")
)

func readPictureSetupDeclarations(ctx context.Context) (fwire.DeclarationListV2, error) {
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return fwire.DeclarationListV2{}, errors.New("the app registry is unavailable")
	}
	return pictureSetupDeclarations(ctx, registry)
}

func pictureSetupDeclarations(ctx context.Context, registry engineRegistry) (fwire.DeclarationListV2, error) {
	page, err := registry.Declarations(ctx)
	if err != nil || page.Outcome != fwire.DeclarationListOutcomePage || page.Revision == "" {
		return fwire.DeclarationListV2{}, errors.New("the app registry refused its current declarations")
	}
	return page, nil
}

func registryRow(page fwire.DeclarationListV2, name string) (*fwire.DeclarationStateV2, error) {
	var found *fwire.DeclarationStateV2
	for _, row := range page.Declarations {
		if row.State.Declaration.Name != name {
			continue
		}
		if found != nil {
			return nil, errors.New("the app registry returned an ambiguous picture registration")
		}
		found = &row
	}
	return found, nil
}

func registrationBlocked(row fwire.DeclarationState) error {
	if (row.Readiness == fwire.DeclarationReadinessReady || row.Readiness == fwire.DeclarationReadinessIdle) && row.Why == "" {
		return nil
	}
	if row.Why != "" {
		return fmt.Errorf("registration %s (%s)", row.Readiness, row.Why)
	}
	return fmt.Errorf("registration %s", row.Readiness)
}

func diagnoseListedPictureStore(page fwire.DeclarationListV2, wanted fwire.DeclarationWithExtensions) error {
	row, err := registryRow(page, pictureStoreProvider)
	if err != nil {
		return err
	}
	return checkListedPictureStore(row, wanted)
}

func checkListedPictureStore(row *fwire.DeclarationStateV2, wanted fwire.DeclarationWithExtensions) error {
	if row == nil {
		return errPictureStoreRegistrationMissing
	}
	if err := registrationBlocked(row.State); err != nil {
		if !startingPictureStore(row.State.Readiness) || row.State.Readiness == fwire.DeclarationReadinessIdle {
			return err
		}
	}
	// This rejects named origins early. Only the runtime's accepted store
	// observation establishes canonical facet ownership.
	if !filepath.IsAbs(row.State.DeclaredBy) {
		return errors.New("the listed picture store names a non-operator origin")
	}
	actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
	if !samePictureStoreDeclaration(actual, wanted) {
		return errPictureStoreRegistrationChanged
	}
	if row.State.Readiness != fwire.DeclarationReadinessReady && len(row.State.Accepted) != 0 {
		return errPictureStoreInventory
	}
	return nil
}

func startingPictureStore(readiness fwire.DeclarationReadiness) bool {
	switch readiness {
	case fwire.DeclarationReadinessIdle, fwire.DeclarationReadinessStarting, fwire.DeclarationReadinessRestarting:
		return true
	}
	return false
}

func samePictureStoreDeclaration(actual, wanted fwire.DeclarationWithExtensions) bool {
	if !filepath.IsAbs(actual.Declaration.Program) || !filepath.IsAbs(wanted.Declaration.Program) {
		return false
	}
	if actual.Declaration.Program != wanted.Declaration.Program {
		same, err := identity.SameFile(actual.Declaration.Program, wanted.Declaration.Program)
		if err != nil || !same {
			return false
		}
		actual.Declaration.Program = wanted.Declaration.Program
	}
	return reflect.DeepEqual(wireEmptyLists(actual), wireEmptyLists(wanted))
}

func acceptedPictureStore(page fwire.DeclarationListV2, wanted fwire.DeclarationWithExtensions) (*fwire.DeclarationStateV2, error) {
	row, err := registryRow(page, pictureStoreProvider)
	if err != nil {
		return nil, err
	}
	if err := checkListedPictureStore(row, wanted); err != nil {
		return nil, err
	}
	if startingPictureStore(row.State.Readiness) {
		return nil, errPictureStoreStarting
	}
	if !slices.Equal(row.State.Accepted, []string{"store:" + storeconfig.SetupPictureStore}) {
		return nil, errPictureStoreInventory
	}
	return row, nil
}

// checkCurrentPictureStore brackets one full inventory snapshot with the
// same accepted registry revision and exact declaration. Retry once when
// the observation changes, then keep the previous registration intact.
func checkCurrentPictureStore(ctx context.Context, registry engineRegistry, wanted fwire.DeclarationWithExtensions) (fwire.DeclarationListV2, error) {
	for attempt := range 2 {
		before, err := pictureSetupDeclarations(ctx, registry)
		if err != nil {
			return before, errors.Join(errPictureStoreInventory, err)
		}
		original, err := acceptedPictureStore(before, wanted)
		if err != nil {
			return before, err
		}
		read, readErr := pictureStoreRead(ctx)
		after, err := pictureSetupDeclarations(ctx, registry)
		if err != nil {
			return after, errors.Join(errPictureStoreInventory, err)
		}
		current, err := acceptedPictureStore(after, wanted)
		if err == nil && readErr == nil && read && before.Revision == after.Revision && reflect.DeepEqual(original, current) {
			return after, nil
		}
		if attempt == 1 && err != nil {
			return after, err
		}
	}
	return fwire.DeclarationListV2{}, errors.Join(errPictureStoreInventory, errPictureStoreUnread)
}

func confirmPictureStoreForWrite(ctx context.Context, registry engineRegistry, wanted fwire.DeclarationWithExtensions, revision string) error {
	page, err := checkCurrentPictureStore(ctx, registry, wanted)
	if err != nil {
		return err
	}
	if page.Revision != revision {
		return fmt.Errorf("%w: the registry changed before the engine write", errPictureStoreInventory)
	}
	return nil
}

func waitPictureStoreRead(ctx context.Context, registry engineRegistry, wanted fwire.DeclarationWithExtensions, wait time.Duration) (fwire.DeclarationListV2, error) {
	if wait <= 0 {
		return checkCurrentPictureStore(ctx, registry, wanted)
	}
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var cursor string
	if observer, ok := registry.(registryObserver); ok {
		if first, err := observer.Observe(bounded, ""); err == nil {
			cursor = first
		}
	}
	for {
		page, err := checkCurrentPictureStore(bounded, registry, wanted)
		if !errors.Is(err, errPictureStoreStarting) {
			if ctx.Err() != nil {
				return page, ctx.Err()
			}
			return page, err
		}
		// The next read follows the registry's own change signal, or the
		// end of the bounded wait when the registry offers none.
		observer, ok := registry.(registryObserver)
		if ok {
			cursor, err = observer.Observe(bounded, cursor)
		}
		if !ok || err != nil || bounded.Err() != nil {
			<-bounded.Done()
			if ctx.Err() != nil {
				return page, ctx.Err()
			}
			return page, errors.Join(errPictureStoreStarting, errPictureStoreUnread)
		}
	}
}

// registryObserver waits for the engine registry to change after cursor
// and answers the new cursor. An empty cursor answers at once.
type registryObserver interface {
	Observe(ctx context.Context, cursor string) (string, error)
}

// ReconcilePictureEngine refreshes the private catalogue at Presenter start
// and checks the accepted inventory. Configure owns record confirmation.
func ReconcilePictureEngine(ctx context.Context, journal Journal) error {
	if home, err := CurrentHome(); err == nil && !home.Isolated {
		if program, err := presenterStoreProgram(); err == nil {
			if err := restorePictureStoreAt(ctx, journal, home, program); err != nil {
				slog.Warn("OpenAbstractions' picture store was not declared again: {cause}", "component", "picture engine", "cause", err)
			}
		}
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return err
	}
	rt, ok := pictureStoreRuntime()
	if !ok {
		return nil
	}
	if state.Effects[rt.component].Removing {
		return errors.New(rt.title + " removal is in progress")
	}
	if !presenterPictureInstalled(rt, state) {
		return nil
	}
	home, err := CurrentHome()
	if err != nil {
		return err
	}
	if home.Isolated {
		return errIsolatedProvider
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	program := filepath.Join(filepath.Dir(executable), "inventoryd.exe")
	return reconcilePresenterPictureEngineAt(ctx, journal, home, program)
}

// pictureStoreRuntime is the staged engine whose picture sets OA's picture
// store holds: the one whose sets are separate offers.
func pictureStoreRuntime() (stagedRuntime, bool) {
	for _, choice := range compiledCatalog().Choices {
		if rt, ok := stagedEngineRuntime(choice.ID); ok && SeparatePictureOffers(choice.ID) {
			return rt, true
		}
	}
	return stagedRuntime{}, false
}

func presenterPictureInstalled(rt stagedRuntime, state State) bool {
	_, planned := planComponent(state.Plan, rt.component)
	return state.Plan.ID != "" && planned && rt.installedEffect(state)
}

func reconcilePresenterPictureEngineAt(ctx context.Context, journal Journal, home Home, program string) error {
	rt, ok := pictureStoreRuntime()
	if !ok {
		return nil
	}
	// Configure and removal use the same native CAS lock. Presenter only
	// takes the lock and leaves the operation's state record untouched.
	unlock, err := cas.LockContext(ctx, rt.operationLock(journal), false)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := journal.Load(ctx)
	if err != nil {
		return err
	}
	if !presenterPictureInstalled(rt, state) {
		return errors.New("picture Setup state changed before Presenter startup")
	}

	file, configErr := refreshPictureStoreConfig(ctx, home)
	page, err := readPictureSetupDeclarations(ctx)
	if err != nil {
		return errors.Join(configErr, err)
	}
	wanted := pictureStoreDeclaration(program, pictureStoreConfig(home))
	storeErr := diagnoseListedPictureStore(page, wanted)
	if configErr == nil && file == "" {
		storeErr = errors.Join(storeErr, errors.New("the picture store has no staged model folder"))
	}
	if info, err := os.Lstat(program); err != nil || !info.Mode().IsRegular() {
		storeErr = errors.Join(storeErr, errPictureStoreProgramUnavailable)
	}
	if configErr == nil && storeErr == nil {
		// Presenter only reads: Configure owns record confirmation.
		registry, err := setupEngineRegistry(ctx)
		if err == nil {
			_, err = checkCurrentPictureStore(ctx, registry, wanted)
		}
		storeErr = err
	}
	engineErr := rt.diagnoseListed(page, state, state.EngineDeclarations[rt.engine])
	return errors.Join(configErr, storeErr, engineErr)
}

// picturesComplete is the pinned models every file of which lies beneath
// root at its pinned size, or whose digest packaged holds.
func picturesComplete(pinned pictureCatalogue, root string, packaged map[string]bool) []string {
	placed := pinned.completeAt(root)
	if len(packaged) == 0 {
		return placed
	}
	dir, err := fileid.Open(context.Background(), fileid.Self, root, fileid.Options{})
	opened := err == nil
	if opened {
		defer dir.Close()
	}
	return pinned.complete(func(p string) (int64, bool) {
		if opened {
			if file, err := dir.Beneath(p, fileid.Options{}); err == nil {
				info, err := file.File().Stat()
				//unchecked: closing a file opened only to read its size
				file.Close()
				if err == nil && info.Mode().IsRegular() {
					return info.Size(), true
				}
			}
		}
		if f, ok := pinned.files[p]; ok && packaged["sha256:"+f.SHA256] {
			return f.Size, true
		}
		return 0, false
	})
}

// picturePackaged is the digests OA's model store holds as admitted,
// fill-proven packages a loader fills from: a picture model file whose
// plain copy the runtime removed (provider kit INF-MP16). A machine with no
// store yet holds none; a store that cannot be read is the error. Tests
// replace it.
var picturePackaged = func(ctx context.Context) (map[string]bool, error) {
	store := modelplace.DefaultModelStore(os.Getenv)
	if store == "" {
		return nil, nil
	}
	loader, err := modelpack.OpenLoader(store, modelpack.LoaderOptions{Context: ctx, Name: "setup", Logf: func(string, ...any) {}})
	if errors.Is(err, modelpack.ErrNoStore) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("OA's model store could not be read: %w", err)
	}
	objects, err := loader.Packaged()
	if err != nil {
		return nil, fmt.Errorf("OA's model store's packages could not be listed: %w", err)
	}
	held := map[string]bool{}
	for _, object := range objects {
		held[object] = true
	}
	return held, nil
}

// pictureSetsInstalled is the image sets every file of which lies in OA's
// picture folder at its pinned size, by the store's own rule
// (pictureCatalogue.complete), or is held as an admitted package in OA's
// model store once the runtime removed its plain file (provider kit
// INF-MP16, "Listing"). A model store that cannot be read is the error;
// the caller then counts the sets on disk and the sets it serves. An
// isolated home reads no model store. Tests replace it.
var pictureSetsInstalled = func(ctx context.Context, home Home) ([]string, error) {
	files, models := pictureStoreCatalogue()
	var packaged map[string]bool
	if !home.Isolated {
		var err error
		if packaged, err = picturePackaged(ctx); err != nil {
			return nil, err
		}
	}
	return picturesComplete(newPictureCatalogue(files, models), pictureStoreRoot(home), packaged), nil
}

// pictureSetsOnDisk is the image sets every file of which lies in OA's
// picture folder at its pinned size. Tests replace it.
var pictureSetsOnDisk = func(home Home) []string {
	files, models := pictureStoreCatalogue()
	return newPictureCatalogue(files, models).completeAt(pictureStoreRoot(home))
}

// pictureStoreRead verifies every page of the storage inventory's current
// picture snapshot. Its caller separately brackets the snapshot in Registry.
var pictureStoreRead = func(ctx context.Context) (bool, error) {
	operator, err := discoverRuntime().ResolveStorageOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return false, err
	}
	return readPictureInventorySnapshot(ctx, operator.WithContext(ctx))
}

type pictureInventoryReader interface {
	ListStorePages(store string, limit int64) func(func(content.InventoryPage, error) bool)
}

// readPictureInventorySnapshot reads every page of one snapshot of the
// picture store. A refused page, a restart after a gap and a page of
// another snapshot all fail the read.
func readPictureInventorySnapshot(ctx context.Context, inventory pictureInventoryReader) (bool, error) {
	var cursor, revision string
	seen := make(map[string]bool)
	for page, err := range inventory.ListStorePages(storeconfig.SetupPictureStore, 128) {
		var refused *content.ListRefusal
		var restart *content.ListRestart
		if errors.As(err, &refused) || errors.As(err, &restart) {
			return false, errPictureStoreInventory
		}
		if err != nil {
			return false, err
		}
		if cursor == "" {
			revision = page.Cursor
			if len(page.Stores) != 1 || page.Stores[0].Name != storeconfig.SetupPictureStore || !page.Stores[0].Present || len(page.Stores[0].Errors) != 0 {
				return false, errPictureStoreInventory
			}
		} else if page.Cursor != revision || len(page.Stores) != 0 {
			return false, errPictureStoreInventory
		}
		if page.Complete {
			return page.Continuation == "", nil
		}
		if page.Continuation == "" || seen[page.Continuation] {
			return false, errPictureStoreInventory
		}
		cursor = page.Continuation
		seen[cursor] = true
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, errPictureStoreInventory
}

// pictureWake holds the machine awake while Setup proves picture model
// files, naming why; the release ends it. Tests replace it.
var pictureWake = func(why string) (func(), error) {
	lease, err := (wake.Holder{}).Hold("OpenAbstractions Setup", why)
	if err != nil {
		return nil, err
	}
	return func() {
		//unchecked: the proof is over; a release that fails leaves the lease to lapse unrenewed
		lease.Release()
	}, nil
}

// errPictureStoreUnread keeps Setup's earlier registration while the
// storage inventory has not read OA's picture store.
var errPictureStoreUnread = errors.New("OpenAbstractions' picture model folder has not been read yet; the earlier picture engine registration stays")

// restorePictureStoreAt declares OA's picture store again when Setup's
// record confirms it, its folder exists, and the registry lists no row of
// that name: the registry lost the row, as a reset of the runtime's
// provider records does. The record is marked unconfirmed and Configure's
// own registration declares the store with the installed inventoryd and
// confirms it at the accepted read. A store the registry lists, in any
// state, is left as it is.
func restorePictureStoreAt(ctx context.Context, journal Journal, home Home, program string) error {
	state, err := journal.Load(ctx)
	if err != nil {
		return err
	}
	prior := state.PictureStore
	if prior == nil || !prior.Confirmed && !prior.Restoring || prior.DeclareUnresolved && !prior.Restoring {
		return nil
	}
	if info, err := os.Stat(pictureStoreRoot(home)); err != nil || !info.IsDir() {
		return nil
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return errors.New("the app registry is unavailable")
	}
	page, err := pictureSetupDeclarations(ctx, registry)
	if err != nil {
		return err
	}
	if row, err := registryRow(page, pictureStoreProvider); err != nil || row != nil {
		return err
	}
	if info, err := os.Lstat(program); err != nil || !info.Mode().IsRegular() {
		return errPictureStoreProgramUnavailable
	}
	if !samePictureStoreDeclaration(prior.Declaration, wireEmptyLists(pictureStoreDeclaration(program, pictureStoreConfig(home)))) {
		return errors.New("Setup's record names another picture store declaration than this installation's; it stays absent")
	}
	if rt, ok := pictureStoreRuntime(); ok {
		unlock, err := cas.LockContext(ctx, rt.operationLock(journal), false)
		if err != nil {
			return err
		}
		defer unlock()
	}
	lost := &pictureStoreRecord{Declaration: prior.Declaration, Restoring: true}
	if err := journal.changePictureStore(ctx, prior, lost); err != nil {
		return err
	}
	if restoreStops() {
		return errors.New("the restore stopped before the declaration")
	}
	slog.Info("the registry lists no OpenAbstractions picture store that Setup confirmed; declaring it again", "component", "picture engine")
	return registerPictureStoreAt(ctx, journal, home, program, nil)
}

// presenterStoreProgram is the installed inventoryd beside the Presenter.
// Tests replace it.
var presenterStoreProgram = func() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(executable), "inventoryd.exe"), nil
}

// restoreStops ends a restore after its record is marked. Tests replace it
// to stand for a start that stopped there.
var restoreStops = func() bool { return false }
