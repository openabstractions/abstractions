package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Setup records each engine's provider declaration in its journal and
// registers it with the runtime's registry; these functions serve every
// engine Setup installs.

type engineRegistry interface {
	Declarations(context.Context) (fwire.DeclarationListV2, error)
	Declare(context.Context, string, fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error)
	Withdraw(context.Context, string, string) (fwire.DeclarationChange, error)
	ReplacePinned(context.Context, string, fwire.PinnedDeclaration) (fwire.DeclarationChange, error)
}

var setupEngineRegistry = func(ctx context.Context) (engineRegistry, error) {
	registry, err := discoverRuntime().ResolveRegistryV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return registryV2Adapter{registry}, nil
}

// registryV2Adapter binds each call's context on the generated registry client.
type registryV2Adapter struct{ c *fwire.RegistryV2Client }

func (r registryV2Adapter) Declarations(ctx context.Context) (fwire.DeclarationListV2, error) {
	return r.c.WithContext(ctx).Declarations()
}

func (r registryV2Adapter) Declare(ctx context.Context, revision string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).Declare(revision, d)
}

func (r registryV2Adapter) Withdraw(ctx context.Context, revision, name string) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).Withdraw(revision, name)
}

// Observe waits for a change after cursor until ctx ends, within the
// registry's 30-second limit for one wait.
func (r registryV2Adapter) Observe(ctx context.Context, cursor string) (string, error) {
	var waitMs int64
	if cursor != "" {
		waitMs = registryObserveLimitMs
		if deadline, ok := ctx.Deadline(); ok {
			waitMs = min(waitMs, max(time.Until(deadline).Milliseconds(), 0))
		}
	}
	page, err := r.c.WithContext(ctx).Observe(cursor, waitMs)
	if err == nil && page.Cursor == "" {
		err = fmt.Errorf("engine registry observation answered %v without a cursor", page.Outcome)
	}
	return page.Cursor, err
}

// registryObserveLimitMs is the registry contract's largest Observe wait.
const registryObserveLimitMs = 30000

func (r registryV2Adapter) ReplacePinned(ctx context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).ReplacePinned(revision, d)
}

// registryProgramMissing is the reason the runtime gives a declaration whose
// program is gone; the Panel shows it as "Program not found".
const registryProgramMissing = "program:missing"

// errRegistryProgramMissing marks a disabled row that is a leftover of a
// deleted program. The runtime disabled it, so it is no person's choice.
var errRegistryProgramMissing = errors.New("the engine's program is missing")

var errForeignDeclaration = errors.New("a different engine declaration owns this name; it was preserved")

func registryDeclaration(ctx context.Context, registry engineRegistry, expected fwire.DeclarationWithExtensions) (fwire.DeclarationListV2, bool, error) {
	page, err := registry.Declarations(ctx)
	if err != nil {
		return page, false, err
	}
	if page.Outcome != fwire.DeclarationListOutcomePage || page.Revision == "" {
		return page, false, errors.New("the engine registry refused its current declarations")
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name != expected.Declaration.Name {
			continue
		}
		if row.State.Readiness == fwire.DeclarationReadinessDisabled {
			if row.State.Why == registryProgramMissing {
				// The installation's and a product's declarations are theirs. The
				// runtime lists them disabled with why operator, never program:missing
				// (facade FAC-R7; serve providerFile.disabledReason), so this check
				// is a second guard.
				if row.State.DeclaredBy == "installation" || row.State.DeclaredBy == "product" {
					return page, false, errForeignDeclaration
				}
				return page, false, errRegistryProgramMissing
			}
			return page, false, errors.New("the engine was disabled; Setup preserves that choice")
		}
		actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
		if !sameEngineDeclaration(actual, expected) {
			return page, false, errForeignDeclaration
		}
		return page, true, nil
	}
	return page, false, nil
}

// sameEngineDeclaration is whether a registered declaration is the one
// Setup expects, up to private path spelling and to the wire's empty lists:
// the registry codec omits an empty extension, guarantee, resource or model
// list, so a listed row reads it back as nil where Setup's journal holds [].
func sameEngineDeclaration(actual, expected fwire.DeclarationWithExtensions) bool {
	actual, expected = wireEmptyLists(actual), wireEmptyLists(expected)
	if !samePrivatePath(actual.Declaration.Program, expected.Declaration.Program) {
		return false
	}
	actual.Declaration.Program = expected.Declaration.Program
	actual.Declaration.Arguments = slices.Clone(actual.Declaration.Arguments)
	if len(actual.Declaration.Arguments) != len(expected.Declaration.Arguments) {
		return false
	}
	for i := 1; i < len(actual.Declaration.Arguments); i++ {
		switch expected.Declaration.Arguments[i-1] {
		case "-runtime", "-engine-dir", "-state", "-store", "-records", "-audit", "-dit", "-vae", "-text-encoder", "--runtime-program", "--root", "--source", "--state":
			if !samePrivatePath(actual.Declaration.Arguments[i], expected.Declaration.Arguments[i]) {
				return false
			}
			actual.Declaration.Arguments[i] = expected.Declaration.Arguments[i]
		}
	}
	return reflect.DeepEqual(actual, expected)
}

// wireEmptyLists spells every empty list of d as nil, as a registry row
// decoded from the wire spells it.
func wireEmptyLists(d fwire.DeclarationWithExtensions) fwire.DeclarationWithExtensions {
	empty := func(list []string) []string {
		if len(list) == 0 {
			return nil
		}
		return list
	}
	d.Declaration.Arguments = empty(d.Declaration.Arguments)
	d.Declaration.Contracts = empty(d.Declaration.Contracts)
	d.Declaration.Guarantees = empty(d.Declaration.Guarantees)
	d.Declaration.Resources = empty(d.Declaration.Resources)
	d.Declaration.Models = empty(d.Declaration.Models)
	if len(d.SupportedExtensions) == 0 {
		d.SupportedExtensions = nil
	}
	return d
}

// saveEngineDeclaration records declaration as Setup's own for engine.
func (j Journal) saveEngineDeclaration(ctx context.Context, planID string, engine AppID, declaration fwire.DeclarationWithExtensions) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		component := string(engine) + "-engine"
		if !setupRegisteredEngine(component) || state.Plan.ID != planID || state.ApprovedPlanID != planID || state.Effects[component].Phase != Installed || state.Effects[component].Removing {
			return nil, errors.New("approved engine setup changed")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		if state.EngineDeclarations == nil {
			state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{}
		}
		if prior, ok := state.EngineDeclarations[engine]; ok && !reflect.DeepEqual(prior, declaration) {
			return nil, errors.New("existing engine declaration needs explicit recovery")
		}
		state.EngineDeclarations[engine] = declaration
		return json.Marshal(state)
	})
}

// engineUpkeep is Setup's registration of one engine's declaration.
type engineUpkeep struct {
	engine AppID
	// title names the engine in errors.
	title string
	// next is the declaration Setup writes now.
	next fwire.DeclarationWithExtensions
	// owns reports whether a declaration is one Setup wrote for the engine,
	// in any form it wrote. Nil accepts next alone.
	owns func(fwire.DeclarationWithExtensions) bool
	// inPlace keeps a recorded declaration listed while it changes: one
	// pinned edit replaces it, it is never withdrawn, and a missing row or
	// program is an error, so the engine's listed models never disappear.
	inPlace bool
	// beforeWrite runs before each registry write at the listing's
	// revision. Nil runs nothing.
	beforeWrite func(ctx context.Context, registry engineRegistry, revision string) error
}

// errEngineRegistrationMissing is what a missing registration of Setup's
// own matches, whichever engine it names.
var errEngineRegistrationMissing = errors.New("the engine registration is missing")

type missingRegistration struct{ title string }

func (m missingRegistration) Error() string { return "the " + m.title + " registration is missing" }

func (missingRegistration) Is(target error) bool { return target == errEngineRegistrationMissing }

func (u engineUpkeep) own(d fwire.DeclarationWithExtensions) bool {
	if u.owns != nil {
		return u.owns(d)
	}
	return sameEngineDeclaration(d, u.next)
}

func (u engineUpkeep) write(ctx context.Context, registry engineRegistry, revision string) error {
	if u.beforeWrite == nil {
		return nil
	}
	return u.beforeWrite(ctx, registry, revision)
}

func registerSetupEngine(ctx context.Context, journal Journal, owned State, u engineUpkeep) error {
	engine, declaration := u.engine, u.next
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	if prior, ok := owned.EngineDeclarations[engine]; ok && !sameEngineDeclaration(prior, declaration) {
		if u.inPlace {
			return errors.New("the recorded " + u.title + " registration requires an exact replacement")
		}
		// Setup's own registration serves other models than it now should:
		// it is withdrawn and declared afresh.
		if err := withdrawSetupEngine(ctx, journal, registry, owned.Plan.ID, engine, prior); err != nil {
			return err
		}
	}
	page, found, err := registryDeclaration(ctx, registry, declaration)
	if errors.Is(err, errRegistryProgramMissing) {
		if u.inPlace {
			return err
		}
		// Setup reinstalls the program, so the leftover declaration of the
		// deleted one is withdrawn and declared afresh.
		change, werr := registry.Withdraw(ctx, page.Revision, declaration.Declaration.Name)
		if werr != nil {
			return werr
		}
		// applied with reason disabled kept the declaration: it was never Setup's.
		if change.Outcome != fwire.DeclarationEditOutcomeApplied || change.Reason == "disabled" {
			return errors.New("the registry did not withdraw the engine whose program is missing")
		}
		page, found, err = registryDeclaration(ctx, registry, declaration)
	}
	if err != nil {
		return err
	}
	if found {
		prior, ok := owned.EngineDeclarations[engine]
		if !ok || !sameEngineDeclaration(prior, declaration) {
			return errors.New("the existing engine declaration has no Setup journal ownership; it was preserved")
		}
		return nil
	}
	if _, recorded := owned.EngineDeclarations[engine]; u.inPlace && recorded {
		return missingRegistration{u.title}
	}
	if err := u.write(ctx, registry, page.Revision); err != nil {
		return err
	}
	if err := journal.saveEngineDeclaration(ctx, owned.Plan.ID, engine, declaration); err != nil {
		return err
	}
	change, err := registry.Declare(ctx, page.Revision, declaration)
	if err != nil {
		return err
	}
	if change.Outcome == fwire.DeclarationEditOutcomeConflict || change.Outcome == fwire.DeclarationEditOutcomeInvalid || change.Outcome == fwire.DeclarationEditOutcomeForbidden {
		if err := cas.ChangeLimitContext(ctx, journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
			state, err := decodeState(raw)
			if err != nil {
				return nil, err
			}
			if state.Plan.ID != owned.Plan.ID || !reflect.DeepEqual(state.EngineDeclarations[engine], declaration) {
				return nil, errors.New("declaration intent changed during refusal recovery")
			}
			delete(state.EngineDeclarations, engine)
			return json.Marshal(state)
		}); err != nil {
			return err
		}
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		return errors.New("the registry did not confirm the fixed engine declaration; inspect and reconcile before retry")
	}
	return nil
}

// require checks the registry's row of the engine against recorded: listed
// once, not blocked, the same declaration.
func (u engineUpkeep) require(page fwire.DeclarationListV2, recorded fwire.DeclarationWithExtensions) error {
	row, err := registryRow(page, u.next.Declaration.Name)
	if err != nil {
		return err
	}
	if row == nil {
		return missingRegistration{u.title}
	}
	if row.State.Readiness == fwire.DeclarationReadinessDisabled && row.State.Why == registryProgramMissing {
		return fmt.Errorf("%s: %w (%s)", u.title, errRegistryProgramMissing, registryProgramMissing)
	}
	if err := registrationBlocked(row.State); err != nil {
		return fmt.Errorf("%s: %w", u.title, err)
	}
	actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
	if !sameEngineDeclaration(actual, recorded) {
		return fmt.Errorf("%s: %w", u.title, errForeignDeclaration)
	}
	return nil
}

// engineReplacement binds a possible registry write to its exact prior and
// next declarations until Setup reads its outcome.
type engineReplacement struct {
	Prior fwire.DeclarationWithExtensions `json:"prior"`
	Next  fwire.DeclarationWithExtensions `json:"next"`
}

func (u engineUpkeep) validReplacement(state State, pending engineReplacement) error {
	name := u.next.Declaration.Name
	prior, owned := state.EngineDeclarations[u.engine]
	if !owned || prior.Declaration.Name != name || !reflect.DeepEqual(prior, pending.Prior) ||
		pending.Next.Declaration.Name != name || sameEngineDeclaration(prior, pending.Next) || !u.own(prior) || !u.own(pending.Next) {
		return errForeignDeclaration
	}
	return nil
}

type replacementAction uint8

const (
	recordReplacement replacementAction = iota
	discardReplacement
	adoptReplacement
)

// changeReplacement records an attempted edit or settles its exact result
// alongside the declaration it replaced.
func (u engineUpkeep) changeReplacement(ctx context.Context, journal Journal, planID string, pending engineReplacement, action replacementAction) error {
	return cas.ChangeLimitContext(ctx, journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != planID {
			return nil, errors.New("the " + u.title + " plan changed during its replacement")
		}
		if err := u.validReplacement(state, pending); err != nil {
			return nil, err
		}
		if action != recordReplacement {
			if !reflect.DeepEqual(state.Replacement, &pending) {
				return nil, errors.New("the " + u.title + " replacement intent changed")
			}
			if action == adoptReplacement {
				state.EngineDeclarations[u.engine] = pending.Next
			}
			state.Replacement = nil
		} else {
			if state.Replacement != nil {
				return nil, errors.New("an earlier " + u.title + " replacement has no exact readback")
			}
			state.Replacement = &pending
		}
		return json.Marshal(state)
	})
}

// replace replaces Setup's recorded declaration prior with next by one
// pinned edit, recorded before it is sent and settled by its answer.
func (u engineUpkeep) replace(ctx context.Context, journal Journal, registry engineRegistry, planID string, prior fwire.DeclarationWithExtensions) error {
	page, found, err := registryDeclaration(ctx, registry, prior)
	if err != nil {
		return err
	}
	if !found {
		return missingRegistration{u.title}
	}
	row, err := registryRow(page, u.next.Declaration.Name)
	if err != nil {
		return err
	}
	if row == nil {
		return missingRegistration{u.title}
	}
	if err := registrationBlocked(row.State); err != nil {
		return err
	}
	if err := u.write(ctx, registry, page.Revision); err != nil {
		return err
	}
	pending := engineReplacement{Prior: prior, Next: u.next}
	if err := u.changeReplacement(ctx, journal, planID, pending, recordReplacement); err != nil {
		return err
	}
	change, err := registry.ReplacePinned(ctx, page.Revision, fwire.PinnedDeclaration{Declaration: u.next.Declaration, SupportedExtensions: u.next.SupportedExtensions})
	if err != nil {
		return err
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		refused := errors.New("the registry did not replace the " + u.title + " registration: " + change.Outcome.String() + " " + change.Reason)
		if change.Outcome == fwire.DeclarationEditOutcomeConflict || change.Outcome == fwire.DeclarationEditOutcomeInvalid {
			return errors.Join(refused, u.changeReplacement(ctx, journal, planID, pending, discardReplacement))
		}
		return refused
	}
	return u.changeReplacement(ctx, journal, planID, pending, adoptReplacement)
}

// settleReplacement adopts a recorded replacement once the listing read
// gives back its exact next declaration.
func (u engineUpkeep) settleReplacement(ctx context.Context, journal Journal, owned State, read func(context.Context, engineRegistry) (fwire.DeclarationListV2, error), unread error) error {
	pending := *owned.Replacement
	if err := u.validReplacement(owned, pending); err != nil {
		return err
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	page, err := read(ctx, registry)
	if err != nil {
		return err
	}
	if err := u.require(page, pending.Next); err != nil {
		return fmt.Errorf("%w: the earlier %s replacement has no exact readback: %w", unread, u.title, err)
	}
	return u.changeReplacement(ctx, journal, owned.Plan.ID, pending, adoptReplacement)
}

// listedReady reports whether the registry lists expected as it is and
// ready or idle.
func listedReady(ctx context.Context, expected fwire.DeclarationWithExtensions) (bool, error) {
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return false, err
	}
	page, err := registry.Declarations(ctx)
	if err != nil {
		return false, err
	}
	if page.Outcome != fwire.DeclarationListOutcomePage || page.Revision == "" {
		return false, nil
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name != expected.Declaration.Name {
			continue
		}
		actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
		return sameEngineDeclaration(actual, expected) && registrationReady(row.State.Readiness), nil
	}
	return false, nil
}

func registrationReady(readiness fwire.DeclarationReadiness) bool {
	return readiness == fwire.DeclarationReadinessIdle || readiness == fwire.DeclarationReadinessReady
}

// withdrawSetupEngine withdraws Setup's own recorded declaration prior of
// engine and drops it from the journal, so a changed declaration can be
// declared in its place. A declaration the registry lists differently is
// another owner's and stays.
func withdrawSetupEngine(ctx context.Context, journal Journal, registry engineRegistry, planID string, engine AppID, prior fwire.DeclarationWithExtensions) error {
	page, found, err := registryDeclaration(ctx, registry, prior)
	if errors.Is(err, errRegistryProgramMissing) {
		found, err = true, nil
	}
	if err != nil {
		return err
	}
	if found {
		change, err := registry.Withdraw(ctx, page.Revision, prior.Declaration.Name)
		if err != nil {
			return err
		}
		if change.Outcome != fwire.DeclarationEditOutcomeApplied || change.Reason == "disabled" {
			return errors.New("the registry did not withdraw Setup's earlier engine declaration; it was preserved")
		}
	}
	return cas.ChangeLimitContext(ctx, journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != planID || !reflect.DeepEqual(state.EngineDeclarations[engine], prior) {
			return nil, errors.New("declaration intent changed while its registration was replaced")
		}
		delete(state.EngineDeclarations, engine)
		return json.Marshal(state)
	})
}

// setupRegisteredEngine reports whether Setup keeps the registration of the
// engine package whose journal record is component: a staged runtime or a
// package whose readiness is its provider registration.
func setupRegisteredEngine(component string) bool {
	in, ok := product.SetupFeatureInstall("", component)
	return ok && (in.StagedInstall == "provider-runtime" || in.ReadinessCheck == "provider-registration")
}
