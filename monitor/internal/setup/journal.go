package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
)

const maxJournalBytes = 1 << 20

type Phase string

const (
	Pending    Phase = "pending"
	Requested  Phase = "requested"  // public job identity is recorded
	Verified   Phase = "verified"   // exact staged bytes were checked
	Installing Phase = "installing" // effect may have happened; never auto-retry
	Installed  Phase = "installed"  // install identity was observed
	Uncertain  Phase = "uncertain"  // inspect identity and ask before relaunch
	Failed     Phase = "failed"     // a known no-effect refusal or failure
	Removed    Phase = "removed"    // explicit native uninstall completed
	// An update of an installed package passes two more steps before it is
	// Installed. The retained earlier version stays the active one until then.
	Staged  Phase = "staged"  // new version published beside the installed one; receipt verified
	Checked Phase = "checked" // new version passed its package health check
)

type WorkIdentity struct {
	Key               string             `json:"key"`
	HistoryEpoch      string             `json:"history_epoch"`
	Attempt           int64              `json:"attempt"`
	Binding           client.JobsBinding `json:"binding"`
	OperationsBinding client.JobsBinding `json:"operations_binding"`
	// Archive is the download archive entry an earlier build served these
	// bytes from. The download service checks the archive itself now; work
	// naming an entry is submitted under its reserved identity like any
	// other.
	Archive string `json:"archive,omitempty"`
}

type Effect struct {
	Revision uint64        `json:"revision"`
	Phase    Phase         `json:"phase"`
	Work     *WorkIdentity `json:"work,omitempty"`
	// A staged path is a local output name, never a service store path. Its
	// bytes are rehashed before any installer handler uses them.
	StagedPath string `json:"staged_path,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// Retained is the exact installed package an update replaces. It stays on
	// disk and remains the active version until the update is activated.
	Retained *Artifact `json:"retained,omitempty"`
	// Retired lists versions kept on disk: a version an activated update
	// replaced, or a staged version that failed.
	Retired []Artifact `json:"retired,omitempty"`
	// Removing records the explicit removal's completed withdrawal boundary.
	// The component's removal owner resumes after that boundary. Native
	// archives record intent before conditional registration removal.
	Removing bool `json:"removing,omitempty"`
	// ComponentRootKey is the filesystem identity of the generated PyTorch
	// root Setup created. Input receipts and profile names prove no creator.
	ComponentRootKey string `json:"component_root_key,omitempty"`
	// ResourceIndex identifies the next catalog-derived archive part. Each job
	// is recorded before submission; completed parts use fixed private names.
	ResourceIndex int `json:"resource_index,omitempty"`
}

type State struct {
	Plan           Plan              `json:"plan"`
	ApprovedPlanID string            `json:"approved_plan_id"`
	Effects        map[string]Effect `json:"effects"`
	Configuration  map[string]bool   `json:"configuration"`
	// EngineDeclarations retain the exact arguments Setup approved and
	// supplied to the existing facade registry, including lost-reply recovery.
	EngineDeclarations map[AppID]fwire.DeclarationWithExtensions `json:"engine_declarations,omitempty"`
	// PictureStore is Setup's registration of OA's picture store
	// (picture_store.go).
	PictureStore *pictureStoreRecord `json:"picture_store,omitempty"`
	// PyTorchProved names, per PyTorch set, the engine package (its
	// SHA-256) the provider last proved the set's files for, so the proof
	// runs once per engine package (pyTorchProveSets).
	PyTorchProved map[string]string `json:"pytorch_proved,omitempty"`
	// PyTorchReplacement binds a possible Registry write to its exact
	// prior and next declarations until Setup reads its outcome.
	PyTorchReplacement *pyTorchReplacement `json:"pytorch_replacement,omitempty"`
	// RetainedArchive is an earlier release's record of an app's OA build
	// a later plan dropped. Setup no longer acts on it; the app's own
	// installer removes the build (Journal.Load logs it once).
	RetainedArchive *json.RawMessage `json:"oa_build_comfy,omitempty"`
	// DroppedRetired keeps the retired versions of components that a later
	// plan dropped. It allows no install, removal or ready state.
	DroppedRetired map[string][]Artifact `json:"dropped_retired,omitempty"`
}

type Journal struct {
	Path string
	// Tests in this package can inject a complete fixture catalog. Product
	// callers always use the compiled release-owned catalog.
	catalogOverride *Catalog
}

func (j Journal) catalog() Catalog {
	var c Catalog
	if j.catalogOverride != nil {
		c = *j.catalogOverride
	} else {
		c = NewCatalog()
	}
	if j.Path != "" {
		c.archiveCacheRoot = filepath.Join(filepath.Dir(j.Path), "downloads")
	}
	return c
}

// Catalog is the release catalog this journal reviews, records and installs
// plans against. The Panel's review and approval read it, so the plan a
// person reviews is the plan the runner records and authorizes.
func (j Journal) Catalog() Catalog { return j.catalog() }

// WithAdopterAssets returns the journal with a pins document in
// adopter_assets.json's schema projected over its catalog's app pins, as the
// release projects the embedded document on this platform. Panel tests
// review and install stand-in builds through it; the Panel itself always
// uses the embedded document.
func (j Journal) WithAdopterAssets(data []byte) (Journal, error) {
	c := j.catalog()
	c.Components = slices.Clone(c.Components)
	if err := projectAdopterAssets(&c, runtime.GOOS, runtime.GOARCH, data); err != nil {
		return Journal{}, err
	}
	if err := c.Validate(); err != nil {
		return Journal{}, err
	}
	j.catalogOverride = &c
	return j, nil
}

// DefaultJournal is the plan journal in the Home this process selected
// (CurrentHome): the served runtime's state folder, or the person's own.
func DefaultJournal() (Journal, error) {
	home, err := CurrentHome()
	if err != nil {
		return Journal{}, err
	}
	return Journal{Path: filepath.Join(home.Config, "plan.json")}, nil
}

func (j Journal) Load(ctx context.Context) (State, error) {
	if j.Path == "" {
		return State{}, errors.New("setup journal path is empty")
	}
	raw, err := cas.ReadLimitContext(ctx, j.Path, maxJournalBytes)
	if err != nil || raw == nil {
		return State{}, err
	}
	state, err := decodeState(raw)
	if err == nil && state.RetainedArchive != nil {
		retainedArchiveLogged.Do(func() {
			log.Printf("setup: the journal keeps an earlier release's OA app build record; Setup leaves it to the app's own installer")
		})
	}
	return state, err
}

// retainedArchiveLogged keeps Load's line about a retained OA app build to
// one per process.
var retainedArchiveLogged sync.Once

// SavePlan records the person's one approval of this exact catalog-backed
// plan. The Panel calls it only after displaying package scope and licenses.
// It retains completed effects for unchanged exact artifacts. An installing or
// uncertain effect blocks plan replacement until reconciled.
func (j Journal) SavePlan(ctx context.Context, plan Plan) (State, error) {
	return j.savePlan(ctx, plan, nil)
}

func (j Journal) savePlan(ctx context.Context, plan Plan, carriedChecked *State) (State, error) {
	if err := j.Authorize(plan); err != nil {
		return State{}, err
	}
	if j.Path == "" {
		return State{}, errors.New("setup journal path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(j.Path), 0700); err != nil {
		return State{}, err
	}
	var saved State
	err := cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		previous, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if carriedChecked != nil {
			id := checkedEngineComponent
			old, had := planComponent(previous.Plan, id)
			next, has := planComponent(plan, id)
			effect := previous.Effects[id]
			declaration, declared := previous.EngineDeclarations[checkedEngineApp]
			expectedDeclaration, expectedDeclared := carriedChecked.EngineDeclarations[checkedEngineApp]
			if previous.Plan.ID == "" || previous.ApprovedPlanID != previous.Plan.ID ||
				previous.ApprovedPlanID != carriedChecked.ApprovedPlanID ||
				!reflect.DeepEqual(previous.Plan, carriedChecked.Plan) ||
				!slices.Contains(previous.Plan.Selected, checkedEngineApp) || !slices.Contains(plan.Selected, checkedEngineApp) ||
				!had || !has || old.Artifact == nil || *old.Artifact != checkedEngineArtifact() || !reflect.DeepEqual(old, next) ||
				effect.Phase != Failed || effect.Removing || !reflect.DeepEqual(effect, carriedChecked.Effects[id]) ||
				declared != expectedDeclared || !reflect.DeepEqual(declaration, expectedDeclaration) {
				return nil, errCheckedEngineOff
			}
		}
		if title := ownedComponentChanged(previous, plan); title != "" {
			return nil, fmt.Errorf("remove the journal-owned component %s explicitly before changing or dropping its package", title)
		}
		if previous.Plan.ID != "" && previous.Plan.ID != plan.ID {
			for _, effect := range previous.Effects {
				if effect.Phase == Requested || effect.Phase == Installing || effect.Phase == Uncertain || effect.Removing {
					return nil, errors.New("finish or explicitly cancel active work, and reconcile uncertain installers, before replacing the setup plan")
				}
			}
		}
		saved = State{Plan: plan, ApprovedPlanID: plan.ID, Effects: make(map[string]Effect, len(plan.Components)), Configuration: make(map[string]bool)}
		// OA's picture store registration and the PyTorch proofs outlive a
		// plan: a store the person removed stays removed, and a proof is
		// keyed by its engine package.
		saved.PictureStore, saved.PyTorchProved = previous.PictureStore, previous.PyTorchProved
		saved.RetainedArchive = previous.RetainedArchive
		for _, recipe := range starterPictureRecipes {
			engine := recipe.engine
			if recipe.standalone && slices.Contains(plan.Selected, engine) {
				old, had := planComponent(previous.Plan, string(engine)+"-engine")
				next, has := planComponent(plan, string(engine)+"-engine")
				if had && has && sameArtifact(old.Artifact, next.Artifact) {
					if declaration, ok := previous.EngineDeclarations[engine]; ok {
						if saved.EngineDeclarations == nil {
							saved.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{}
						}
						saved.EngineDeclarations[engine] = declaration
					}
				}
			}
		}
		if pending := previous.PyTorchReplacement; pending != nil &&
			reflect.DeepEqual(saved.EngineDeclarations[PyTorch], pending.Prior) {
			saved.PyTorchReplacement = pending
		}
		for _, requirement := range plan.Configuration {
			saved.Configuration[requirement.ID] = previous.Plan.ID == plan.ID && previous.Configuration[requirement.ID]
		}
		for _, component := range plan.Components {
			effect := Effect{Phase: Pending}
			previousComponent, had := planComponent(previous.Plan, component.ID)
			prior := previous.Effects[component.ID]
			if had && sameArtifact(previousComponent.Artifact, component.Artifact) {
				effect = prior
				if effect.Phase == "" {
					effect.Phase = Pending
				}
			} else if had {
				var err error
				if effect, err = changedPackageEffect(component.ID, previousComponent, prior, component.Artifact); err != nil {
					return nil, err
				}
			}
			saved.Effects[component.ID] = effect
		}
		saved.DroppedRetired = preserveDroppedRetired(previous, saved.Effects)
		return json.Marshal(saved)
	})
	return saved, err
}

func preserveDroppedRetired(previous State, selected map[string]Effect) map[string][]Artifact {
	var kept map[string][]Artifact
	for id, entries := range previous.DroppedRetired {
		if kept == nil {
			kept = make(map[string][]Artifact, len(previous.DroppedRetired))
		}
		copied := slices.Clone(entries)
		for i, entry := range copied {
			copied[i] = cloneRetiredArtifact(entry)
		}
		kept[id] = copied
	}
	for id, effect := range previous.Effects {
		if _, active := selected[id]; active || len(effect.Retired) == 0 {
			continue
		}
		if kept == nil {
			kept = make(map[string][]Artifact)
		}
		for _, entry := range effect.Retired {
			if !slices.ContainsFunc(kept[id], func(saved Artifact) bool { return reflect.DeepEqual(saved, entry) }) {
				kept[id] = append(kept[id], cloneRetiredArtifact(entry))
			}
		}
	}
	return kept
}

func cloneRetiredArtifact(a Artifact) Artifact {
	if a.NativeResources != nil {
		r := *a.NativeResources
		a.NativeResources = &r
	}
	return a
}

// changedPackageEffect starts the effect of a component whose package pin the
// new plan changes. An installed earlier version becomes Retained, the active
// version until the update activates; an update still in progress keeps its
// retained version, and versions awaiting removal stay listed.
func changedPackageEffect(componentID string, previous PlannedComponent, prior Effect, next *Artifact) (Effect, error) {
	if prior.Phase == Staged || prior.Phase == Checked {
		return Effect{}, fmt.Errorf("an update of %s is staged but not activated; reconcile it before replacing the setup plan", componentID)
	}
	effect := Effect{Phase: Pending, Retired: slices.Clone(prior.Retired)}
	switch {
	case prior.Phase == Installed && previous.Artifact != nil:
		retained := *previous.Artifact
		effect.Retained = &retained
	case prior.Retained != nil:
		retained := *prior.Retained
		effect.Retained = &retained
	}
	if effect.Retained != nil && next != nil && sameVersionFolder(*next, *effect.Retained) {
		return Effect{}, fmt.Errorf("the new %s package reuses the installed version's folder %s; a changed package needs a new version", componentID, next.Version)
	}
	return effect, nil
}

// Update performs one compare-and-replace transition. A new process can read
// the journal and resume the exact step; competing windows cannot overwrite
// each other's effects.
func (j Journal) Update(ctx context.Context, planID, componentID string, expected Effect, next Effect) (State, error) {
	if j.Path == "" {
		return State{}, errors.New("setup journal path is empty")
	}
	var saved State
	err := cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID == "" || state.Plan.ID != planID || state.ApprovedPlanID != planID {
			return nil, errors.New("setup plan changed; reload before continuing")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		current, ok := state.Effects[componentID]
		if !ok || !reflect.DeepEqual(current, expected) {
			return nil, fmt.Errorf("setup component %q changed; reload before continuing", componentID)
		}
		if current.Removing {
			return nil, errors.New("removal is in progress; finish explicit removal before another transition")
		}
		if !validTransition(expected.Phase, next.Phase) {
			return nil, fmt.Errorf("invalid setup transition %s -> %s", expected.Phase, next.Phase)
		}
		if next.Phase == Requested && !validWorkIdentity(next.Work) {
			return nil, errors.New("requested work needs its public job identity")
		}
		if next.Phase == Verified && next.StagedPath == "" {
			return nil, errors.New("verified artifact needs its staged output path")
		}
		if next.Phase == Installing && current.StagedPath == "" {
			return nil, errors.New("an installer needs a verified staged artifact")
		}
		if err := carryUpdate(state.Plan, componentID, expected, &next); err != nil {
			return nil, err
		}
		if next.Work == nil {
			next.Work = current.Work
		}
		next.ResourceIndex = current.ResourceIndex
		if next.StagedPath == "" {
			next.StagedPath = current.StagedPath
		}
		if next.ComponentRootKey != "" && next.ComponentRootKey != current.ComponentRootKey {
			return nil, errors.New("component root ownership changes only at its allocation boundary")
		}
		next.ComponentRootKey = current.ComponentRootKey
		next.Revision = current.Revision + 1
		state.Effects[componentID] = next
		saved = state
		return json.Marshal(state)
	})
	return saved, err
}

// carryUpdate owns the update fields of an effect. Callers never set them: the
// retained version is carried until activation moves it to Retired, and a
// staged version that fails is recorded there with its files kept.
func carryUpdate(plan Plan, componentID string, current Effect, next *Effect) error {
	next.Retained, next.Retired = current.Retained, slices.Clone(current.Retired)
	update := current.Retained != nil
	staged := update || firstInstallChecked(componentID)
	if (next.Phase == Staged || next.Phase == Checked) && !staged {
		return errors.New("only an update or a package with a first-install health check is staged and checked")
	}
	if !staged {
		return nil
	}
	component, _ := planComponent(plan, componentID)
	if component.Artifact == nil {
		return errors.New("the package has no reviewed release artifact")
	}
	switch {
	case next.Phase == Installed && update && current.Phase != Checked:
		return errors.New("an update activates only after its staged version passed its health check")
	case next.Phase == Installed && !update:
	case next.Phase == Installed:
		next.Retired = append(next.Retired, *current.Retained)
		next.Retained = nil
	case next.Phase == Failed && (current.Phase == Staged || current.Phase == Checked):
		next.Retired = append(next.Retired, *component.Artifact)
	case next.Phase == Requested || next.Phase == Verified:
		for _, retired := range current.Retired {
			if sameVersionFolder(retired, *component.Artifact) {
				return errors.New("the failed copy of this version needs the explicit checked retry")
			}
		}
	}
	return nil
}

func retiredFolderIndex(effect Effect, artifact Artifact) int {
	return slices.IndexFunc(effect.Retired, func(retired Artifact) bool {
		return sameVersionFolder(retired, artifact)
	})
}

// retryRetired rechecks the approved package and the whole Failed effect
// under the journal lock. It reuses only a proven tree or a pinned download
// when both the destination and its moved-aside folder are absent.
func (j Journal) retryRetired(ctx context.Context, expected State, componentID string, artifact Artifact, effect Effect) (State, error) {
	root, err := installPath(artifact)
	if err != nil {
		return expected, err
	}
	aside := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")
	refused := fmt.Errorf("The files in %s can't be safely reused, so nothing was changed.", root)
	var saved State
	err = cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		currentPin, err := j.ComponentArtifact(state, componentID)
		if err != nil || !reflect.DeepEqual(state.Plan, expected.Plan) ||
			state.ApprovedPlanID != state.Plan.ID || !reflect.DeepEqual(currentPin, artifact) ||
			artifact.NativeResources != nil || artifact.Action != "archive_per_user" {
			return nil, errors.New("setup plan changed; reload before continuing")
		}
		current, ok := state.Effects[componentID]
		if !ok || !reflect.DeepEqual(current, effect) || current.Phase != Failed || current.Removing {
			return nil, fmt.Errorf("setup component %q changed; reload before continuing", componentID)
		}
		index := retiredFolderIndex(current, artifact)
		if index < 0 || !reflect.DeepEqual(current.Retired[index], artifact) ||
			slices.ContainsFunc(current.Retired[index+1:], func(other Artifact) bool { return sameVersionFolder(other, artifact) }) ||
			(current.Retained != nil && sameVersionFolder(*current.Retained, artifact)) || absent(aside) != nil {
			return nil, refused
		}
		switch {
		case absent(root) == nil:
			if current.StagedPath == "" || verifyFileContext(ctx, current.StagedPath, artifact) != nil ||
				absent(root) != nil || absent(aside) != nil {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return nil, refused
			}
			current.Phase = Verified
		default:
			installed, err := archiveInstalledContext(ctx, artifact, root)
			if err != nil || !installed || absent(aside) != nil {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return nil, refused
			}
			current.Phase = Staged
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current.Retired = slices.Delete(slices.Clone(current.Retired), index, index+1)
		if len(current.Retired) == 0 {
			current.Retired = nil
		}
		current.Reason = "explicit retry of the update"
		current.Revision++
		state.Effects[componentID] = current
		saved = state
		return json.Marshal(state)
	})
	if err != nil {
		return expected, err
	}
	return saved, nil
}

// Authorize rejects a journal or browser-supplied plan that differs from the
// compiled release catalog. Install handlers must call this again before use.
func (j Journal) Authorize(plan Plan) error {
	want, err := j.catalog().Plan(plan.Selected)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(want, plan) {
		return errors.New("setup plan differs from the trusted release catalog")
	}
	return nil
}

// ComponentArtifact returns the release-owned pin for a prepared component.
// A stored URL, action or staged path is never authority to run a package.
func (j Journal) ComponentArtifact(state State, componentID string) (Artifact, error) {
	if err := j.Authorize(state.Plan); err != nil {
		return Artifact{}, err
	}
	component, ok := planComponent(state.Plan, componentID)
	if !ok || component.Artifact == nil {
		return Artifact{}, errors.New("component has no reviewed release artifact")
	}
	return *component.Artifact, nil
}

// knownInstalledArtifact resolves an old pin from an approved installed effect.
// Callers must also verify the installed receipt and files before trusting it.
// Only the current catalog can authorize new installer effects.
func (j Journal) knownInstalledArtifact(state State, componentID string) (Artifact, error) {
	if state.Plan.ID == "" || state.ApprovedPlanID != state.Plan.ID {
		return Artifact{}, errors.New("setup plan is not approved")
	}
	if err := j.recognizePriorIdentity(state.Plan); err != nil {
		return Artifact{}, err
	}
	return j.cataloguedActiveArtifact(state, componentID)
}

// cataloguedActiveArtifact checks the active or retained effect against this
// release's exact pins. The calling operation owns any approval or file proof.
func (j Journal) cataloguedActiveArtifact(state State, componentID string) (Artifact, error) {
	artifact, err := activeArtifact(state, componentID)
	if err != nil {
		return Artifact{}, err
	}
	if !j.catalog().knownInstallArtifact(componentID, artifact) {
		return Artifact{}, errUnknownInstalledPin
	}
	return artifact, nil
}

// errUnknownInstalledPin is an installed package whose pin this release does
// not carry, such as a private preview's local package.
var errUnknownInstalledPin = errors.New("installed package pin is not known to this release")

// InstalledVersions returns the version of each component that is in use,
// for display. It confers no authority to launch or install.
func (j Journal) InstalledVersions(ctx context.Context) (map[string]Artifact, error) {
	state, err := j.Load(ctx)
	if err != nil {
		return nil, err
	}
	installed := map[string]Artifact{}
	for _, component := range state.Plan.Components {
		if a, err := activeArtifact(state, component.ID); err == nil {
			installed[component.ID] = a
		}
	}
	return installed, nil
}

// activeArtifact names the version that is in use: the plan's package once it
// is Installed, and the retained earlier version while an update proceeds.
func activeArtifact(state State, componentID string) (Artifact, error) {
	component, ok := planComponent(state.Plan, componentID)
	effect := state.Effects[componentID]
	if effect.Removing || effect.Phase == Removed {
		return Artifact{}, errors.New("component is being removed or was removed")
	}
	if isCheckedEngine(componentID) && needsReadinessCheck(effect) {
		return Artifact{}, errors.New(checkedSettledReason)
	}
	switch {
	case ok && component.Artifact != nil && effect.Phase == Installed:
		return *component.Artifact, nil
	case ok && effect.Retained != nil:
		return *effect.Retained, nil
	}
	return Artifact{}, errors.New("component has no installed package")
}

// recognizePriorPlan checks only fixed release-owned app identities. The
// journal's old URL, action and work identity never authorize fresh effects.
func (j Journal) recognizePriorPlan(plan Plan) error {
	if err := j.recognizePriorIdentity(plan); err != nil {
		return err
	}
	catalog := j.catalog()
	for _, component := range plan.Components {
		if component.Artifact != nil && !catalog.knownInstallArtifact(component.ID, *component.Artifact) {
			return fmt.Errorf("prior setup package %q is not known to this release", component.ID)
		}
	}
	return nil
}

// leftOutChoices holds the earlier plans' choices already logged as left out.
var leftOutChoices sync.Map

// recognizePriorIdentity checks the earlier plan's identity, choices and
// component names against this release, leaving each package pin to its
// own check.
func (j Journal) recognizePriorIdentity(plan Plan) error {
	catalog := j.catalog()
	if err := catalog.Validate(); err != nil {
		return err
	}
	if len(plan.CatalogSHA256) != 64 || len(plan.ID) != 64 {
		return errors.New("prior setup plan has invalid identity")
	}
	if _, err := hex.DecodeString(plan.CatalogSHA256); err != nil {
		return errors.New("prior setup plan has invalid catalog hash")
	}
	selected := make([]AppID, len(plan.Selected))
	copy(selected, plan.Selected)
	slices.Sort(selected)
	if len(selected) == 0 || !slices.Equal(selected, plan.Selected) {
		return errors.New("prior setup plan has invalid choices")
	}
	choices := map[AppID]bool{}
	for _, choice := range catalog.Choices {
		choices[choice.ID] = true
	}
	encoded, _ := json.Marshal(catalog) // Validate guarantees a serializable catalog.
	current := sha256.Sum256(encoded)
	otherVersion := plan.CatalogSHA256 != hex.EncodeToString(current[:])
	for i, id := range selected {
		if i > 0 && selected[i-1] == id {
			return errors.New("prior setup plan has a duplicate choice")
		}
		if choices[id] {
			continue
		}
		// A plan another version saved may name a choice this version no
		// longer offers; it reads as history without that choice.
		if !otherVersion {
			return errors.New("prior setup plan has an unknown choice")
		}
		if _, logged := leftOutChoices.LoadOrStore(id, true); !logged {
			log.Printf("setup: an earlier plan's choice %q is not offered by this version; it is left out", id)
		}
	}
	key, _ := json.Marshal(struct {
		Catalog  string  `json:"catalog"`
		Selected []AppID `json:"selected"`
	}{plan.CatalogSHA256, selected})
	want := sha256.Sum256(key)
	if plan.ID != hex.EncodeToString(want[:]) {
		return errors.New("prior setup plan identity changed")
	}
	componentIDs := map[string]bool{}
	for _, component := range catalog.Components {
		componentIDs[component.ID] = true
	}
	seen := map[string]bool{}
	for _, component := range plan.Components {
		if !componentIDs[component.ID] || seen[component.ID] {
			return errors.New("prior setup plan has unknown or duplicate component")
		}
		seen[component.ID] = true
	}
	return nil
}

func (s State) Ready() bool {
	if s.ApprovedPlanID != s.Plan.ID || !s.Plan.Preparable || len(s.Plan.Components) == 0 {
		return false
	}
	for _, component := range s.Plan.Components {
		if effect := s.Effects[component.ID]; effect.Phase != Installed || effect.Removing || (isCheckedEngine(component.ID) && needsReadinessCheck(effect)) {
			return false
		}
	}
	for _, requirement := range s.Plan.Configuration {
		if !s.Configuration[requirement.ID] {
			return false
		}
	}
	return true
}

// ConfirmConfiguration is called only after the owner of that requirement
// confirms its public-IPC and app-owned configuration writes succeeded.
func (j Journal) ConfirmConfiguration(ctx context.Context, planID, requirementID string) (State, error) {
	var saved State
	err := cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != planID {
			return nil, errors.New("setup plan changed; reload before continuing")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		if _, ok := state.Configuration[requirementID]; !ok {
			return nil, errors.New("unknown setup configuration requirement")
		}
		state.Configuration[requirementID] = true
		saved = state
		return json.Marshal(state)
	})
	return saved, err
}

func validTransition(before, after Phase) bool {
	switch before {
	case Pending:
		return slices.Contains([]Phase{Requested, Verified, Installed, Staged, Failed}, after)
	case Requested:
		return slices.Contains([]Phase{Verified, Failed}, after)
	case Verified:
		return slices.Contains([]Phase{Installing, Installed, Failed}, after)
	case Installing:
		return slices.Contains([]Phase{Installed, Staged, Uncertain}, after)
	case Uncertain:
		return slices.Contains([]Phase{Installed, Staged, Failed, Verified}, after)
	case Failed:
		return slices.Contains([]Phase{Requested, Verified, Installed}, after)
	case Staged:
		return slices.Contains([]Phase{Checked, Failed}, after)
	case Checked:
		return slices.Contains([]Phase{Installed, Failed}, after)
	case Installed:
		// Runner.Retry only, once the installed folder is gone.
		return slices.Contains([]Phase{Requested, Verified}, after)
	}
	return false
}

func validWorkIdentity(work *WorkIdentity) bool {
	return work != nil && work.Key != "" && work.HistoryEpoch != "" && work.Attempt >= 0 &&
		work.Binding.LogicalOwner != "" && work.Binding.Endpoint != "" &&
		work.OperationsBinding.LogicalOwner != "" && work.OperationsBinding.Endpoint != ""
}

func decodeState(raw []byte) (State, error) {
	if raw == nil {
		return State{}, nil
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		return State{}, fmt.Errorf("setup journal is invalid: %w", err)
	}
	if state.Plan.ID == "" || state.Effects == nil || state.Configuration == nil {
		return State{}, errors.New("setup journal has no plan or effects")
	}
	return state, nil
}

func planComponent(plan Plan, id string) (PlannedComponent, bool) {
	for _, component := range plan.Components {
		if component.ID == id {
			return component, true
		}
	}
	return PlannedComponent{}, false
}

func sameArtifact(a, b *Artifact) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.SHA256 == b.SHA256 && a.InstallIdentity == b.InstallIdentity && a.Action == b.Action && a.ApplicationProgram == b.ApplicationProgram && a.ServiceProgram == b.ServiceProgram && a.ArchiveToolProgram == b.ArchiveToolProgram && reflect.DeepEqual(a.NativeResources, b.NativeResources)
}

// ownedComponentChanged names the first component previous installed that
// plan changes or drops, and answers "" when plan keeps every one.
func ownedComponentChanged(previous State, plan Plan) string {
	for id, effect := range previous.Effects {
		if effect.ComponentRootKey == "" {
			continue
		}
		old, had := planComponent(previous.Plan, id)
		next, has := planComponent(plan, id)
		if !had || !has || old.Artifact == nil || next.Artifact == nil || !reflect.DeepEqual(old.Artifact, next.Artifact) {
			if old.Title != "" {
				return old.Title
			}
			return id
		}
	}
	return ""
}
