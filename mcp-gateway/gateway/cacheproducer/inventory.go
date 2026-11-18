package cacheproducer

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

type CopyKind string

const ClaudeProducer = "mcp-gateway/claude"

const (
	SourceCopy CopyKind = "source"
	VendorCopy CopyKind = "vendor-cache"
)

type CopyState string

const (
	CopyCurrent     CopyState = "current"
	CopyStale       CopyState = "stale"
	CopyAbsent      CopyState = "absent"
	CopyForeign     CopyState = "foreign"
	CopyUnreadable  CopyState = "unreadable"
	CopyHumanNeeded CopyState = "human-needed"
	CopyUnknown     CopyState = "unknown"
)

type CopyReading struct {
	State  CopyState
	Reason string
}

// Copy is a read-time projection of one producer-owned receipt. Functions and
// expected bytes stay with the producer. The runtime receives no hash authority.
type Copy struct {
	Kind                     CopyKind
	Owner, Location, Receipt string
	observe                  func(context.Context) (CopyReading, error)
	reconcile                func(context.Context) error
	reconcileAuthorized      func(context.Context, func(context.Context) error) error
}

func (c Copy) Observe(ctx context.Context) (CopyReading, error) {
	if c.observe == nil {
		return CopyReading{State: CopyUnknown}, errors.New("copy producer unavailable")
	}
	return c.observe(ctx)
}

func (c Copy) CanReconcile() bool { return c.reconcile != nil }
func (c Copy) Reconcile(ctx context.Context) error {
	if c.reconcile == nil {
		return errors.New("copy needs its existing setup owner")
	}
	return c.reconcile(ctx)
}

// ReconcileAuthorized retains the producer's exact ownership/readback owner
// and rechecks native caller authority at every write or vendor dispatch.
func (c Copy) ReconcileAuthorized(ctx context.Context, authorize func(context.Context) error) error {
	if authorize == nil || c.reconcileAuthorized == nil {
		return errors.New("copy has no authority-bound repair owner")
	}
	if err := authorize(ctx); err != nil {
		return err
	}
	return c.reconcileAuthorized(ctx, authorize)
}

// InstalledCopies resolves the same account config root as the installed Setup
// step. It reads gateway-owned markers only. Isolated runtimes use no installed
// copy inventory; their caller supplies its own explicit test/config root.
func InstalledCopies(ctx context.Context) ([]Copy, error) {
	roots, err := layout.Resolve(layout.Current())
	if err != nil {
		return nil, err
	}
	return CopiesInConfig(ctx, roots.Config)
}

// CopiesInConfig performs read-only discovery. Missing receipts authorize no
// creation, and unrelated state entries are never treated as copy locations.
func CopiesInConfig(ctx context.Context, config string) ([]Copy, error) {
	return copiesInConfig(ctx, config, RunClaude)
}

func copiesInConfig(ctx context.Context, config string, claudeRun ClaudeRunner) ([]Copy, error) {
	var copies []Copy
	for _, directory := range []struct {
		name, prefix, owner string
		keyCharacters       int
		userKey             bool
		read                func(context.Context, string, string) ([]Copy, error)
	}{
		{"claude-connections", "claude-plugin-", ClaudeProducer, claudeSourceKeyCharacters, true, func(ctx context.Context, state, path string) ([]Copy, error) {
			return claudeCopies(ctx, state, path, claudeRun)
		}},
	} {
		state := filepath.Join(config, directory.name)
		if _, err := os.Lstat(state); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if err := privatedir.CheckDir(state); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(state)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(entry.Name(), directory.prefix) {
				continue
			}
			if !strings.HasSuffix(entry.Name(), ".json") {
				key := strings.TrimPrefix(entry.Name(), directory.prefix)
				_, hexErr := hex.DecodeString(key)
				if !(directory.userKey && key == "user") && (len(key) != directory.keyCharacters || hexErr != nil || strings.ToLower(key) != key) {
					continue
				}
				location := filepath.Join(state, entry.Name())
				receipt := location + ".json"
				if _, err := os.Lstat(receipt); errors.Is(err, os.ErrNotExist) {
					count++
					if count > 64 {
						return nil, errors.New("gateway copy receipt count exceeds connection limit")
					}
					copies = append(copies, refusedCopy(SourceCopy, directory.owner, location, receipt, CopyForeign, "copy has no positive ownership receipt; preserved"))
				} else if err != nil {
					return nil, err
				}
				continue
			}
			count++
			// Reuse the gateway's existing saved-connection limit.
			if count > 64 {
				return nil, errors.New("gateway copy receipt count exceeds connection limit")
			}
			path := filepath.Join(state, entry.Name())
			rows, err := directory.read(ctx, state, path)
			if err != nil {
				rows = []Copy{refusedCopy(SourceCopy, directory.owner, path, path, CopyUnreadable, err.Error())}
			}
			copies = append(copies, rows...)
		}
	}
	return copies, nil
}

func refusedCopy(kind CopyKind, owner, location, receipt string, state CopyState, reason string) Copy {
	return Copy{Kind: kind, Owner: owner, Location: location, Receipt: receipt,
		observe: func(context.Context) (CopyReading, error) { return CopyReading{State: state, Reason: reason}, nil }}
}

func claudeCopies(ctx context.Context, state, path string, run ClaudeRunner) ([]Copy, error) {
	_, marker, err := ReadClaudeMarker(ctx, path)
	if err != nil || marker == nil {
		return nil, errors.Join(err, errors.New("plugin receipt unavailable"))
	}
	project, err := fileid.ParseStoredFileID(marker.Project)
	if err != nil {
		return nil, err
	}
	self, err := fileid.ParseStoredFileID(marker.Self)
	if err != nil {
		return nil, err
	}
	cli, err := fileid.ParseStoredFileID(marker.CLI)
	if err != nil {
		return nil, err
	}
	_, stateID, err := setupIdentityClosed(ctx, state, true)
	if err != nil || marker.State != stateID {
		return nil, errors.New("plugin receipt state differs")
	}
	projectHandle, projectID, err := setupIdentity(ctx, project.Path(), true)
	if err != nil {
		return nil, err
	}
	key := PluginHash([]byte(projectHandle.FileID().Key()))[:claudeSourceKeyCharacters]
	projectHandle.Close()
	if marker.Scope == "user" {
		key = "user"
	} else if marker.Scope != "local" {
		return nil, errors.New("plugin scope unavailable")
	}
	root, receipt := claudePluginPaths(state, key)
	if marker.Project != projectID || filepath.Base(path) != filepath.Base(receipt) || marker.Marketplace != "oa-local-"+key {
		return nil, errors.New("plugin receipt location differs")
	}
	options := ClaudeOptions{Action: "status", Scope: marker.Scope, State: state, CLI: cli.Path()}
	if marker.Scope == "local" {
		options.Project = project.Path()
	}
	owner := ClaudeProducer
	if !marker.MarketplaceOwned || !marker.PluginOwned {
		return []Copy{
			refusedCopy(SourceCopy, owner, root, path, CopyHumanNeeded, "native plugin ownership needs Setup"),
			refusedCopy(VendorCopy, owner, path+"#vendor-cache", path, CopyHumanNeeded, "native plugin ownership needs Setup"),
		}, nil
	}
	readSource := func(ctx context.Context) (CopyReading, error) {
		return observeClaudeSource(ctx, path, root, options, self.Path())
	}
	readCache := func(ctx context.Context) (CopyReading, error) {
		err := ApplyClaude(ctx, options, self.Path(), run)
		switch {
		case err == nil:
			return CopyReading{State: CopyCurrent}, nil
		case errors.Is(err, ErrClaudeUpdate):
			return CopyReading{State: CopyStale, Reason: err.Error()}, nil
		case errors.Is(err, ErrClaudeAbsent):
			return CopyReading{State: CopyAbsent, Reason: err.Error()}, nil
		default:
			return CopyReading{State: CopyForeign, Reason: err.Error()}, nil
		}
	}
	// Only the existing producer performs vendor operations and receipt CAS.
	repair := func(ctx context.Context) error {
		update := options
		update.Action = "update"
		return applyClaude(ctx, update, self.Path(), run, true)
	}
	repairAuthorized := func(ctx context.Context, authorize func(context.Context) error) error {
		update := options
		update.Action = "update"
		return applyClaude(ctx, update, self.Path(), run, true, authorize)
	}
	version := marker.InstalledVersion
	if version == "" {
		raw, err := cas.ReadLimitContext(ctx, filepath.Join(root, "plugin", ".claude-plugin", "plugin.json"), claudeMarkerLimit)
		if err == nil {
			var manifest struct{ Version string }
			if json.Unmarshal(raw, &manifest) == nil {
				version = manifest.Version
			}
		}
	}
	selectedProject := options.Project
	cache, locateErr := ClaudeInstalledFolder(ctx, nil, "openabstractions@"+marker.Marketplace, marker.Scope, selectedProject, version, filepath.Join(root, "plugin"))
	cacheCopy := Copy{Kind: VendorCopy, Owner: owner, Location: cache, Receipt: path, observe: readCache, reconcile: repair, reconcileAuthorized: repairAuthorized}
	if locateErr != nil {
		cacheCopy = refusedCopy(VendorCopy, owner, path+"#vendor-cache", path, CopyUnreadable, locateErr.Error())
	}
	return []Copy{{Kind: SourceCopy, Owner: owner, Location: root, Receipt: path, observe: readSource, reconcile: repair, reconcileAuthorized: repairAuthorized}, cacheCopy}, nil
}

func setupIdentityClosed(ctx context.Context, path string, directory bool) (fileid.FileID, string, error) {
	h, stored, err := setupIdentity(ctx, path, directory)
	if err != nil {
		return fileid.FileID{}, "", err
	}
	id := h.FileID()
	return id, stored, h.Close()
}

func observeClaudeSource(ctx context.Context, markerPath, root string, options ClaudeOptions, self string) (CopyReading, error) {
	_, marker, err := ReadClaudeMarker(ctx, markerPath)
	if err != nil || marker == nil {
		return CopyReading{}, errors.Join(err, errors.New("plugin ownership unavailable"))
	}
	if !marker.MarketplaceOwned || !marker.PluginOwned {
		return CopyReading{State: CopyHumanNeeded, Reason: "native plugin ownership needs Setup"}, nil
	}
	_, stateID, err := setupIdentityClosed(ctx, options.State, true)
	if err != nil || marker.State != stateID || marker.Scope != options.Scope {
		return CopyReading{State: CopyForeign, Reason: "source receipt identity changed"}, nil
	}
	selected, err := fileid.ParseStoredFileID(marker.Self)
	if err != nil || selected.Path() != self {
		return CopyReading{State: CopyForeign, Reason: "source program locator changed"}, nil
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return CopyReading{State: CopyAbsent, Reason: "source needs its existing setup owner; preserved"}, nil
	} else if err != nil {
		return CopyReading{}, err
	}
	directory, _, err := setupIdentity(ctx, root, true)
	if err != nil {
		return CopyReading{}, err
	}
	defer directory.Close()
	files := ClaudeFilesForScope(marker.Marketplace, self, options.State, options.Scope)
	if options.Scope == "user" {
		files["plugin/hooks/register.js"], err = ClaudeBackgroundModule(ctx, options.State, options.CLI, stateID)
		if err != nil {
			return CopyReading{State: CopyHumanNeeded, Reason: err.Error()}, nil
		}
	}
	SetClaudeGeneration(files)
	state := CopyCurrent
	for name, expected := range files {
		want, owned := marker.Files[name]
		if !owned {
			return CopyReading{State: CopyForeign, Reason: "unlisted source member"}, nil
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := privatedir.CheckFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return CopyReading{}, err
		}
		raw, err := cas.ReadLimitContext(ctx, path, claudePayloadLimit)
		if err != nil {
			return CopyReading{}, err
		}
		if raw == nil {
			state = CopyAbsent
			continue
		}
		if PluginHash(raw) != want {
			return CopyReading{State: CopyForeign, Reason: "owned source bytes changed"}, nil
		}
		if !bytes.Equal(raw, expected) && state != CopyAbsent {
			state = CopyStale
		}
	}
	if !setupIdentitiesCurrent(ctx, []setupIdentityRef{directory}) {
		return CopyReading{State: CopyUnknown, Reason: "source directory changed during check"}, nil
	}
	return CopyReading{State: state}, nil
}
