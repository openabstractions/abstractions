package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	downloadrequest "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"

	rights "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

var errApplicationV3NotFound = errors.New("application not found")
var errManifestRequestLooser = errors.New("request:looser")

// A nil hold is deliberately a retained declaration read, with no eligibility
// claim. Every effect and protected reply separately calls fresh revalidation.
func (g *applicationV3Gateway) parse(raw []byte, program string, held *oasetup.HeldApplicationManifest) (*registrationwire.Manifest, error) {
	return g.parseManifest(raw, program, held, held == nil)
}

// Only a retained registration whose original bytes just passed native custody
// may use the private spelling projection with a live held image.
func (g *applicationV3Gateway) parseRetained(raw []byte, program string, held *oasetup.HeldApplicationManifest) (*registrationwire.Manifest, error) {
	return g.parseManifest(raw, program, held, true)
}

// heldDeclaration reads a revalidated live hold as its kept registration: the
// retained-spelling projection and the digest the registration recorded. Every
// recheck and owned start of a kept entry uses it, so an entry kept before a
// member rename opens the same way it lists.
func (g *applicationV3Gateway) heldDeclaration(held *oasetup.HeldApplicationManifest, program string) (*registrationwire.Manifest, string, error) {
	fresh, err := g.parseRetained(held.Bytes, program, held)
	if err != nil {
		return nil, "", err
	}
	canonical := applicationV3PriorCanonical(registrationwire.EncodeManifest(fresh), held.Bytes)
	sum := sha256.Sum256(canonical)
	return fresh, hex.EncodeToString(sum[:]), nil
}

func (g *applicationV3Gateway) parseManifest(raw []byte, program string, held *oasetup.HeldApplicationManifest, retained bool) (*registrationwire.Manifest, error) {
	if retained && held != nil && !bytes.Equal(raw, held.Bytes) {
		return nil, errors.New("retained signed bytes changed")
	}
	owners := manifest.ManifestOwners{
		ValidateServer: func(*registrationwire.Manifest) error {
			if held == nil {
				return nil
			}
			if !oasetup.HeldSigned(held) && held.ImageSHA256 == "" || identity.ScriptHostProgram(program, held.Code) {
				return errors.New("signed_source")
			}
			return nil
		},
		PrepareResource: func(action, input string) (bool, error) {
			if g.policy == nil || g.policy.policy == nil || g.policy.policy.Definitions == nil {
				return false, errors.New("request owner unavailable")
			}
			catalog := g.policy.policy.Definitions
			// A JSON object asks for the kept-class form of one command the
			// manifest offers; the check below the parse names the command.
			if _, ok := decodeKeptClassResource(input); ok {
				definition, ok := catalog.Lookup(action)
				if !ok || !definition.Served || !slices.Contains(appmodel.CommandActions, action) {
					return false, errors.New("request action unavailable")
				}
				return true, nil
			}
			// A JSON object with caller "starter" restricts one offered
			// command to the instance's starter (ruling 2026-11-26). Its
			// catalogue entry is a restriction that serves no selector.
			if _, ok := decodeStarterCommandResource(input); ok {
				if _, ok := catalog.SelectorDefinition(rightswire.PermissionKey{Action: action, ResourceProfile: grants.StarterCommandProfile}); !ok {
					return false, errors.New("request action unavailable")
				}
				return true, nil
			}
			if target, err := grants.DecodeAppCommandTarget([]byte(input)); err == nil {
				selection, err := grants.AppCommandSelection(action, target)
				if err != nil || !catalog.ValidSelection(selection) {
					return false, errors.New("request command unavailable")
				}
				return true, nil
			}
			definition, ok := catalog.Lookup(action)
			if !ok || !definition.Served {
				return false, errors.New("request action unavailable")
			}
			// Existing legacy definitions accept a public exact string. Other
			// input profiles require their own actual preparation adapter and
			// refuse here rather than treat decoded claims as prepared evidence.
			var resource string
			if definition.ResourceProfile != rights.LegacyExactResourceProfile || json.Unmarshal([]byte(input), &resource) != nil || !catalog.ValidResource(action, resource) {
				return false, errors.New("request input unsupported")
			}
			facts := grants.TierFacts{}
			if g.asks != nil {
				facts = g.asks.tierFacts
			}
			// A saved registration keeps its index entry: its purposes
			// were checked when it registered, and the host standing this
			// tier reads may not be published yet at start.
			return !retained && grants.FirstUseTier(action, resource, facts) != asks.TierRoutine, nil
		},
		ValidateFile: func(request *downloadrequest.Request) error {
			return downloadserve.ValidateRequest(downloadrequest.Encode(request))
		},
	}
	if retained {
		raw, _ = oasetup.ApplicationV3RetainedManifest(raw)
	}
	parsed, err := manifest.ParseApplicationManifest(raw, owners)
	if err == nil && !keptClassRequestsOffered(parsed) {
		return nil, errManifestRequestLooser
	}
	if err == nil && !starterRequestsOffered(parsed) {
		return nil, errManifestRequestLooser
	}
	if err == nil && slices.ContainsFunc(parsed.Requests, func(request registrationwire.RequestedPermission) bool {
		target, err := grants.DecodeAppCommandTarget([]byte(request.Resource))
		return err == nil && target.App == parsed.Name
	}) {
		return nil, errManifestRequestLooser
	}
	return parsed, err
}

func (g *applicationV3Gateway) decoder(raw []byte, program string, held *oasetup.HeldApplicationManifest) (legacy.ApplicationDescriptor, string, error) {
	manifest, err := g.parse(raw, program, held)
	if err != nil {
		return legacy.ApplicationDescriptor{}, "", err
	}
	canonical := registrationwire.EncodeManifest(manifest)
	if held == nil {
		if _, prior := oasetup.ApplicationV3RetainedManifest(raw); prior {
			canonical = applicationV3PriorCanonical(canonical, raw)
		}
	}
	sum := sha256.Sum256(canonical)
	return legacy.ApplicationDescriptor{Name: manifest.Name, Title: manifest.Title, Program: program}, hex.EncodeToString(sum[:]), nil
}

func (g *applicationV3Gateway) kept(view applicationV3RegistrationView, peer *identity.Peer) (*applicationV3Kept, error) {
	manifest, err := g.parse(view.Raw, view.Program, nil)
	if err != nil {
		return nil, err
	}
	k := &applicationV3Kept{manifest: manifest, program: view.Program, revision: view.Revision, digest: view.ManifestDigest, keepIdentity: view.KeepIdentity, state: view.State, live: map[string]bool{}}
	for _, instance := range view.Instances {
		k.live[instance.Instance] = true
	}
	var mu sync.Mutex
	var hold *oasetup.HeldApplicationManifest
	closed := false
	k.close = func() error {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		if hold != nil {
			return hold.Close()
		}
		return nil
	}
	k.recheck = func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return errors.New("manifest hold closed")
		}
		current, err := g.directory.revalidateApplicationV3(ctx, peer, view.Name, view.Revision)
		if err != nil {
			return err
		}
		_, digest, err := g.heldDeclaration(current, view.Program)
		if err != nil {
			closeHeldManifest(current, "registration")
			return err
		}
		if digest != view.ManifestDigest {
			current.Close()
			return errors.New("manifest revision changed")
		}
		if hold != nil {
			hold.Close()
		}
		hold = current
		return current.Recheck(ctx)
	}
	return k, nil
}

func (g *applicationV3Gateway) loadDeclaration(ctx context.Context, peer *identity.Peer, name string) (*applicationV3Kept, error) {
	view, found, err := g.directory.applicationV3Declaration(ctx, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errApplicationV3NotFound
	}
	return g.kept(view, peer)
}

func (g *applicationV3Gateway) listDeclarations(ctx context.Context, peer *identity.Peer) ([]*applicationV3Kept, error) {
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		return nil, err
	}
	views, _, _, outcome := g.directory.applicationV3Declarations(ctx, subject)
	if outcome != legacy.ApplicationOutcomePage {
		return nil, errors.New("directory unavailable")
	}
	result := []*applicationV3Kept{}
	for _, view := range views {
		// One declaration that no longer parses leaves the others listed.
		k, err := g.kept(view, peer)
		if err != nil {
			if g.report != nil {
				g.report(fmt.Errorf("applications@3: declaration %s skipped: %w", view.Name, err))
			}
			continue
		}
		result = append(result, k)
	}
	return result, nil
}

func applicationV3NativeChange(change applicationV3RegistrationChange) applications.Change {
	outcome, known := applications.ParseOutcome(change.Outcome.String())
	if !known {
		outcome = applications.OutcomeUnavailable
	}
	return applications.Change{Outcome: outcome, Revision: change.Revision, Reason: change.Reason}
}

func (g *applicationV3Gateway) register(ctx context.Context, c applicationV3Caller, request applications.RegisterRequest) applications.Change {
	if !c.valid(g.directory.owner) {
		return applications.Change{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	}
	change := g.directory.registerApplicationV3(ctx, c.subject, c.peer, request.Program, request.ExpectedRevision)
	if change.Outcome == legacy.ApplicationOutcomeApplied {
		g.registered(ctx)
	}
	return applicationV3NativeChange(change)
}

// registered runs at start and after each applied registration. It carries
// the Connects an earlier version recorded; a registration itself writes no
// rule, and the person's Connect writes an app's manifest requests.
func (g *applicationV3Gateway) registered(ctx context.Context) {
	g.migrateConnectDefaults(ctx)
}

func (g *applicationV3Gateway) change(ctx context.Context, c applicationV3Caller, name, revision, state string) applications.Change {
	if !c.valid(g.directory.owner) {
		return applications.Change{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	}
	return applicationV3NativeChange(g.directory.changeApplicationV3(ctx, c.subject, name, revision, state))
}

func enableApplicationV3(ctx context.Context, h *applicationsHost, policy *runtimeRights, questions *runtimeAsks, sink logstore.Sink) error {
	policy.requireApplicationRoles()
	if h == nil || policy == nil || policy.policy == nil {
		return errors.New("applications@3: policy unavailable")
	}
	ready := false
	defer func() {
		if !ready {
			if policy.applications != nil {
				policy.applications.roles.Store(nil)
			}
			policy.applications = nil
		}
	}()
	store, err := openApplicationV3Receipts(filepath.Dir(h.directory.dir))
	if err != nil {
		return err
	}
	g := &applicationV3Gateway{directory: h.directory, receipts: store, policy: policy, asks: questions, epoch: h.directory.epoch, life: ctx, owned: map[string]*ownedApplicationSession{}, starting: map[string]chan struct{}{}, start: startOwnedApplication}
	h.directory.roleDecode = func(raw []byte, program string) (bool, error) {
		manifest, err := g.parse(raw, program, nil)
		if err != nil {
			return false, err
		}
		return manifest.ScriptHost, nil
	}
	policy.applications = h.directory
	if err = h.directory.attachApplicationV3(ctx, g.decoder); err != nil {
		return err
	}
	g.load = g.loadDeclaration
	g.list = g.listDeclarations
	g.consent = g.bundleConsent
	g.report = h.report
	g.audit, g.auditCheck, err = applicationV3AuditWriter(sink, h.report)
	if err != nil {
		return err
	}
	if g.audit == nil {
		return errors.New("applications@3: audit unavailable")
	}
	g.connectUpgrade, err = h.directory.connectUpgradeSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("applications: saving the upgrade registration set: %w", err)
	}
	h.directory.v3Changed = g.invalidate
	g.followTurnOff(h.directory)
	h.directory.registeredV3 = g.registered
	h.directory.connectRules = policy
	if err := h.directory.resumeRefusals(ctx, policy.policy); err != nil {
		return err
	}
	policy.adminConnectAnswer = h.directory.adminConnectAnswer
	policy.installedHostOnce = h.directory
	h.directory.adminConnectApply = func(ctx context.Context, name, revision, program string) {
		g.applyAdminConnect(ctx, policy, name, revision, program)
	}
	h.directory.allowTurnOn = func(ctx context.Context, name, revision string, authorize func() error) applications.ConnectResult {
		return h.carryOutAllow(ctx, policy.self(), name, revision, authorize)
	}
	g.pending = startPendingConnects(h.directory.dir, h.report)
	if recovery := policy.rightsRecovery; recovery != nil && recovery.bindings != nil {
		recovery.bindings.connects.Store(g.pending)
	}
	h.directory.forgetUpgradeConnect = func(ctx context.Context, name string) error {
		g.pending.forget(name)
		return g.forgetConnectUpgrade(ctx, name)
	}
	g.registered(ctx)
	if recovery := policy.rightsRecovery; recovery != nil {
		h.watchPendingConnects(g, recovery)
	}
	h.v3 = g
	ready = true
	return nil
}

// applyAdminConnect writes the manifest's Connect rules for an app the
// administrator connected, then its name permit, under the registration's
// revision.
func (g *applicationV3Gateway) applyAdminConnect(ctx context.Context, policy *runtimeRights, name, revision, program string) {
	// The registration call may answer before the Connect finishes;
	// the Connect keeps its values and runs to its end.
	ctx = context.WithoutCancel(ctx)
	result := g.applyManifestConnect(ctx, applications.ChangeRequest{Application: name, ExpectedRevision: revision}, ctx.Err, nil)
	slog.Info("applications: the administrator's Connect applied the manifest", "app", name, "outcome", result.Outcome.String(), "reason", result.Reason)
	switch result.Outcome {
	case applications.ConnectOutcomeApplied, applications.ConnectOutcomeUnchanged:
	default:
		return
	}
	if err := g.directory.holdAdminRevision(ctx, name, revision, func() error {
		return policy.grantAdminConnectName(rightswire.Subject{Account: g.directory.owner, Program: program}, name)
	}); err != nil {
		slog.Warn("applications: the administrator's Connect could not write the app's name", "app", name, "error", err)
	}
}

// watchPendingConnects runs the gateway's pending Connect watcher in a worker
// place: it ends with the host's lifetime or the rights recovery, and Close
// waits for it.
func (h *applicationsHost) watchPendingConnects(g *applicationV3Gateway, recovery *inferenceRightsRecovery) {
	if !h.reserveWorker() {
		return
	}
	go func() {
		defer h.workers.Done()
		g.watchPendingConnects(h.ctx, recovery)
	}()
}
