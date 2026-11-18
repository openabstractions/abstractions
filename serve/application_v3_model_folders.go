package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// modelFoldersKind is the App Model kind an application publishes the folders
// it reads model files from by path as (ruling 2026-11-24 item 49.4). Each
// entity's properties name one folder as {"path": "<absolute folder>"}. An
// application opts in by declaring the kind in its served description.
const modelFoldersKind = "model_folders"

// modelFoldersPages bounds the pages one context's read may take.
const modelFoldersPages = 64

// modelFoldersPerInstance and modelFoldersLimit bound the folders one
// instance, and every instance together, may publish. More is the error.
const (
	modelFoldersPerInstance = 1024
	modelFoldersLimit       = 4096
)

// modelFoldersCheckBudget bounds one reading of every application's
// model_folders. The catalogue asks its path-reader check with no context
// (modelpack.CatalogueOptions.PathReaders), so the runtime's own context
// bounds the reading's life and this budget its length. An application that
// has not answered by then counts as reading every file.
const modelFoldersCheckBudget = 10 * time.Second

// modelFolders answers the folders every live kept application instance
// publishes as entities of the kind model_folders, read through app_read on
// the instance's owned channel. An instance whose served description does not
// declare the kind is not read. The runtime reads for its own path-reader
// check: the folders reach no caller and no audit record, and no caller's
// rights take part. An instance that does not answer, answers something other
// than a page, publishes an entity with no absolute folder, or publishes more
// than the bounds, is the error; the folders of the others are still answered
// beside it. A folder on no local volume (a UNC or device path) is answered in
// skipped: the runtime opens no network or device path an application names,
// and OA's own model folders are local.
func (g *applicationV3Gateway) modelFolders(ctx context.Context) (folders, skipped []string, err error) {
	if g == nil {
		return nil, nil, nil
	}
	var sessions []*ownedApplicationSession
	g.mu.Lock()
	for _, s := range g.owned {
		b := s.bindingValue()
		if b.instance == "" || b.runtimeEpoch != g.epoch {
			continue
		}
		select {
		case <-s.done:
			continue
		default:
			sessions = append(sessions, s)
		}
	}
	g.mu.Unlock()
	var problems []error
	seen := map[string]bool{}
	for _, s := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		b := s.bindingValue()
		named, err := g.instanceModelFolders(ctx, s)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s (instance %s): %.256s", b.application, b.instance, err.Error()))
			continue
		}
		for _, folder := range named {
			if seen[folder] {
				continue
			}
			seen[folder] = true
			if !localFolder(folder) {
				skipped = append(skipped, folder)
				continue
			}
			if len(folders) == modelFoldersLimit {
				return nil, nil, fmt.Errorf("the applications publish more than %d model folders", modelFoldersLimit)
			}
			folders = append(folders, folder)
		}
	}
	return folders, skipped, errors.Join(problems...)
}

// localFolder reports a folder on a local volume: on Windows one with a drive
// letter, never a UNC or device path.
func localFolder(folder string) bool {
	if runtime.GOOS != "windows" {
		return filepath.IsAbs(folder)
	}
	folder = withoutLongPrefix(folder)
	volume := filepath.VolumeName(folder)
	return len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(folder)
}

// withoutLongPrefix spells \\?\C:\... as C:\...; any other path is unchanged.
func withoutLongPrefix(folder string) string {
	if rest, ok := strings.CutPrefix(folder, `\\?\`); ok && len(rest) >= 3 && rest[1] == ':' && rest[2] == '\\' {
		return rest
	}
	return folder
}

// instanceModelFolders reads one owned instance's model_folders entities in
// every context it offers.
func (g *applicationV3Gateway) instanceModelFolders(ctx context.Context, s *ownedApplicationSession) ([]string, error) {
	b := s.bindingValue()
	k, err := g.load(ctx, nil, b.application)
	if err != nil {
		return nil, err
	}
	defer k.close()
	if b.manifestRevision != k.revision || !k.live[b.instance] {
		return nil, errors.New("the instance is not a live instance of the kept declaration")
	}
	// The instance must still be the gateway's own live session at each
	// exchange; no caller's authority is checked.
	authorize := func(ctx context.Context) error {
		if g.session(b.application, b.instance) != s {
			return errors.New("owned_host")
		}
		return s.guard(ctx, s.bindingValue())
	}
	// A call that holds the description waits for its own caller's deadline;
	// the check does not wait behind it.
	if !s.descriptionMu.TryLock() {
		return nil, errors.New("the description is being read for another call")
	}
	description, at, err := g.heldDescription(ctx, k, s, authorize)
	s.descriptionMu.Unlock()
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(description.Kinds, func(kind appmodel.Kind) bool { return kind.Name == modelFoldersKind }) {
		return nil, nil
	}
	entries, err := g.contexts(ctx, k, s, authorize)
	if err != nil {
		return nil, err
	}
	var folders []string
	for _, entry := range entries {
		named, err := g.readModelFolders(ctx, k, s, description, at, entry.Context, authorize)
		if err != nil {
			return nil, err
		}
		folders = append(folders, named...)
		if len(folders) > modelFoldersPerInstance {
			return nil, fmt.Errorf("it publishes more than %d model folders", modelFoldersPerInstance)
		}
	}
	return folders, nil
}

// readModelFolders reads one context whole, page by page, and answers the
// folder of each model_folders entity in it.
func (g *applicationV3Gateway) readModelFolders(ctx context.Context, k *applicationV3Kept, s *ownedApplicationSession, description *appmodel.Description, at uint64, ref appmodel.ContextRef, authorize func(context.Context) error) ([]string, error) {
	var folders []string
	cursor := ""
	for range modelFoldersPages {
		arguments := strings.TrimSuffix(string(appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: ref, Entities: []string{}, Cursor: cursor, Limit: 1024})), "\n")
		call := &appmodel.GatewayCall{Application: k.manifest.Name, Instance: ref.Instance, Tool: "app_read", Arguments: arguments}
		var env *appmodel.Envelope
		_, err := s.callAt(ctx, &at, call, func(raw []byte) error {
			var err error
			if env, err = applicationV3Answer("app_read", raw); err == nil {
				err = applicationV3SecretAnswer(description, env)
			}
			return err
		}, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
			return authorize(ctx)
		})
		if err != nil {
			return nil, err
		}
		snapshot := env.Snapshot
		if snapshot.Outcome != appmodel.ReadingOutcomePage || snapshot.Context != ref {
			return nil, fmt.Errorf("app_read of %.64q answered %s %.128q", ref.Context, snapshot.Outcome, snapshot.Reason)
		}
		for _, e := range snapshot.Entities {
			if e.Kind != modelFoldersKind {
				continue
			}
			var properties struct {
				Path string `json:"path"`
			}
			if json.Unmarshal([]byte(e.Properties), &properties) != nil || !filepath.IsAbs(properties.Path) {
				return nil, fmt.Errorf("the %s entity %.128q names no absolute folder", modelFoldersKind, e.ID)
			}
			folders = append(folders, filepath.Clean(properties.Path))
			if len(folders) > modelFoldersPerInstance {
				return nil, fmt.Errorf("%.64q publishes more than %d model folders", ref.Context, modelFoldersPerInstance)
			}
		}
		if snapshot.Cursor == "" {
			return folders, nil
		}
		cursor = snapshot.Cursor
	}
	return nil, fmt.Errorf("app_read of %.64q did not end within %d pages", ref.Context, modelFoldersPages)
}

// applicationModelFolders is the path-reader check's reading of the folders
// applications publish: within ctx, for at most modelFoldersCheckBudget. A
// runtime with no application gateway has no application publishing any.
// Each skipped folder writes one log line per reading.
func applicationModelFolders(ctx context.Context, g *applicationV3Gateway, logf func(string, ...any)) func() ([]string, error) {
	return func() ([]string, error) {
		ctx, cancel := context.WithTimeout(ctx, modelFoldersCheckBudget)
		defer cancel()
		folders, skipped, err := g.modelFolders(ctx)
		if logf != nil {
			for _, folder := range skipped {
				logf("runtime: model packing: the model folder %.256q an application publishes is on no local volume; it is not read", folder)
			}
		}
		return folders, err
	}
}

// folderCache keeps one reading of the folders applications publish, its
// error included, for linkCacheFor. A settle pass reads them afresh with
// refresh before it takes the catalogue's lock, and the checks answer from
// that reading. A check never reads applications itself: with no reading, or
// one older than linkCacheFor, it answers an error and every file counts as
// read.
type folderCache struct {
	read    func(context.Context) ([]string, error)
	mu      sync.Mutex
	at      time.Time
	kept    bool
	folders []string
	err     error
}

// refresh reads again, holding no lock while the applications answer. A
// removal pass starts with it, outside the catalogue's lock.
func (c *folderCache) refresh(ctx context.Context) {
	if c == nil || c.read == nil {
		return
	}
	folders, err := c.read(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept, c.at, c.folders, c.err = true, time.Now(), folders, err
}

// get answers the kept reading while it is younger than linkCacheFor.
func (c *folderCache) get() ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.kept {
		return nil, errors.New("the folders applications publish were not read before this check")
	}
	if time.Since(c.at) >= linkCacheFor {
		return nil, fmt.Errorf("the folders applications publish were read more than %s ago", linkCacheFor)
	}
	return slices.Clone(c.folders), c.err
}
