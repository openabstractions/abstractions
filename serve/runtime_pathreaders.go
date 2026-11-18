package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/fileid"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	lend "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// Path readers of OA's plain model files (provider kit INF-MP16, "Other
// programs' folders"; rulings 2026-11-22 §2, "Which copy is kept"). Before
// the runtime's catalogue removes a plain file its proven package replaces,
// it asks whether any other program reads that file by its path. A file
// counts as read when any of these holds at that moment:
//
//   - the file lies in a folder another program reads: a local store the
//     storage inventory reads for another program (Ollama, LM Studio, the
//     Hugging Face cache, an app's own models tree, an extra root);
//   - the file lies in one of Setup's own stores that a model host entry
//     serves a model from at that moment, since llama-server and sd-server
//     read by path;
//   - the file lies in a folder a live kept application publishes as an
//     entity of the App Model kind model_folders, read through app_read
//     (ruling 2026-11-24 item 49.4, application_v3_model_folders.go). The
//     runtime parses no application's configuration file;
//   - a link inside any of those folders resolves to the file or to a folder
//     holding it;
//   - a link the model bridge lent (abstraction.storage/lend@1) is that
//     file.
//
// A file that lies outside OA's own model folders, the runtime's job store
// and Setup's own stores, counts as read whatever the readers above say:
// LinkResult may name a download in any folder OA's program asks for, and
// an engine OA's loaders do not serve may read it there by path.
//
// Paths are compared as their handles' final paths, through every link and
// junction. Setup's own stores (oa-catalogue, oa-picture, oa-chat-*) hold
// OA's models, which OA's loaders choose a representation of; they count
// only through the readers above. Every reading that fails counts as read,
// with one log line: an inventory composition that left out a declared
// source or a store's folder, one older than its source's answer, an
// application that publishes model_folders and does not answer its read, a
// link that does not resolve, and the time before the inventory was first
// read.

// pathReaderView is the last inventory composition's folders, which the
// inventory's refresh keeps (runtimeProviders.notePathFolders).
type pathReaderView struct {
	// folders are the absolute roots of the local stores the inventory
	// reads for other programs, and setup Setup's own stores' roots by name.
	folders []string
	setup   map[string]string
	// err says why this composition cannot answer: every file then counts
	// as read.
	err        error
	generation inventoryGeneration
}

var errInventoryViewChanged = errors.New("the storage inventory changed since it was read")

// setupStore reports one of Setup's reserved inventory stores
// (local-stores source.setupInventoryStore): OA's own model folders.
func setupStore(name string) bool {
	if name == "oa-catalogue" || name == storeconfig.SetupPictureStore {
		return true
	}
	id, ok := strings.CutPrefix(name, "oa-chat-")
	return ok && len(id) == 24 && strings.Trim(id, "0123456789abcdef") == ""
}

// pathReaderViewOf is the view of one composition. A composition that left
// out a source or answered a store from an earlier observation, and a local
// store with no absolute root, make it unable to answer.
func pathReaderViewOf(composed storageservice.ComposedInventory) pathReaderView {
	v := pathReaderView{setup: map[string]string{}}
	if len(composed.Incomplete) > 0 {
		v.err = fmt.Errorf("the inventory's sources %s did not answer", strings.Join(composed.Incomplete, ", "))
		return v
	}
	for _, s := range composed.Stores {
		if s.Placement != content.PlacementLocal {
			continue
		}
		if why := unreadReason(s); why != "" {
			v.err = fmt.Errorf("the inventory's store %s was not read now (%s)", s.Name, why)
			return v
		}
		if !filepath.IsAbs(s.Locator) {
			v.err = fmt.Errorf("the inventory's store %s names no folder", s.Name)
			return v
		}
		if setupStore(s.Name) {
			v.setup[s.Name] = s.Locator
			continue
		}
		if !slices.Contains(v.folders, s.Locator) {
			v.folders = append(v.folders, s.Locator)
		}
	}
	return v
}

// servedFolders are the roots of Setup's own stores a model host entry of
// served names, every one when served could not be read.
func (v pathReaderView) servedFolders(served []hostedModel, servedErr error) []string {
	var out []string
	for name, root := range v.setup {
		if servedErr != nil || slices.ContainsFunc(served, func(m hostedModel) bool { return m.Store == name }) {
			out = append(out, root)
		}
	}
	slices.Sort(out)
	return out
}

// notePathFolders keeps the view of the composition the inventory's refresh
// read, for the catalogue's path-reader check. complete is false when a
// declared inventory source took no part in it.
func (p *runtimeProviders) notePathFolders(composed storageservice.ComposedInventory, complete bool, generation inventoryGeneration) {
	if p == nil {
		return
	}
	v := pathReaderViewOf(composed)
	v.generation = generation
	if !complete && v.err == nil {
		v.err = errors.New("a declared inventory source was not read")
	}
	p.publishPathReaderView(&v)
}

// notePathUnread records that the inventory could not be read now: every
// file counts as read until a composition answers.
func (p *runtimeProviders) notePathUnread(err error) {
	if p == nil {
		return
	}
	p.publishPathReaderView(&pathReaderView{err: err})
}

func (p *runtimeProviders) pathReaderGeneration() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pathReaderChanges == nil {
		p.pathReaderChanges = make(chan struct{})
	}
	return p.pathReaderChanges
}

func (p *runtimeProviders) publishPathReaderView(v *pathReaderView) {
	old := p.pathFolders.Swap(v)
	if old != nil && old.generation.current() && slices.Equal(old.folders, v.folders) &&
		maps.Equal(old.setup, v.setup) && pathReaderError(old.err) == pathReaderError(v.err) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pathReaderChanges != nil {
		close(p.pathReaderChanges)
		p.pathReaderChanges = make(chan struct{})
	}
}

func pathReaderError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// inventoryStoresComplete checks the stores actually supplied to the
// composition. A refused or missing declared store leaves folders unknown.
func inventoryStoresComplete(declaration providerDeclaration, stores []string) bool {
	for _, store := range declaration.resources("store") {
		if !slices.Contains(stores, store) {
			return false
		}
	}
	return true
}

// pathReaderFolders is the last view, or an error before the inventory was
// first read or when it could not answer.
func (p *runtimeProviders) pathReaderFolders() (pathReaderView, error) {
	if p == nil {
		return pathReaderView{}, errors.New("the runtime has no inventory")
	}
	v := p.pathFolders.Load()
	if v == nil {
		return pathReaderView{}, errors.New("the storage inventory has not been read yet")
	}
	if !v.generation.current() {
		return pathReaderView{}, errInventoryViewChanged
	}
	return *v, v.err
}

// lendingCheckBudget bounds one read of the lend ledger for the check.
const lendingCheckBudget = 30 * time.Second

// lentLinks is every link path the model bridge's ledger holds. A runtime
// with no lending provider declared has lent nothing.
func (p *runtimeProviders) lentLinks(ctx context.Context) ([]string, error) {
	if p == nil || p.lendingSupervisor() == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lendingCheckBudget)
	defer cancel()
	client, reason := p.lendingProvider(ctx)
	if client == nil {
		return nil, fmt.Errorf("the lending provider: %s", reason)
	}
	return readLentLinks(client.Lends)
}

// readLentLinks pages through a ledger.
func readLentLinks(lends func(continuation string, limit int64) (lend.LendPage, error)) ([]string, error) {
	var links []string
	continuation := ""
	for range 4096 {
		page, err := lends(continuation, lendingPageLimit)
		if err != nil {
			return nil, err
		}
		if page.Outcome != lend.LendsOutcomePage {
			return nil, fmt.Errorf("the lend ledger answered %s", page.Outcome)
		}
		for _, l := range page.Lends {
			links = append(links, l.Link)
		}
		if page.Complete {
			return links, nil
		}
		continuation = page.Continuation
	}
	return nil, errors.New("the lend ledger did not end")
}

// pathReaders is the runtime catalogue's path-reader check. A nil field
// reads nothing of its kind; each answer that fails counts as read.
type pathReaders struct {
	// jobs is the runtime's job store. A file that lies outside it and
	// outside Setup's own stores counts as read: an engine OA's loaders do
	// not serve may read it where OA's program placed it.
	jobs string
	// queued lists the files the download archive's write-back queue
	// still copies; each counts as read until its copy is written.
	queued func() ([]string, error)
	view   func() (pathReaderView, error)
	served func() ([]hostedModel, error)
	// published answers the folders live applications publish as the App
	// Model kind model_folders (applicationV3Gateway.modelFolders).
	published func() ([]string, error)
	lent      func() ([]string, error)
	logf      func(string, ...any)
	// links keeps the links read in the folders for a minute; nil reads
	// them at every check.
	links *linkCache
}

// reads reports whether a program other than OA's own loaders reads the
// plain file at path by its path, by the readers above.
func (r pathReaders) reads(path string) bool {
	read := func(format string, args ...any) bool {
		if r.logf != nil {
			r.logf("runtime: model packing: %s counts as read by path: "+format, append([]any{path}, args...)...)
		}
		return true
	}
	var folders, own []string
	var generation inventoryGeneration
	if r.jobs != "" {
		own = append(own, r.jobs)
	}
	if r.view != nil {
		v, err := r.view()
		if err != nil {
			return read("%v", err)
		}
		generation = v.generation
		folders = slices.Clone(v.folders)
		for _, root := range v.setup {
			own = append(own, root)
		}
		var served []hostedModel
		var servedErr error
		if r.served != nil {
			served, servedErr = r.served()
		}
		folders = append(folders, v.servedFolders(served, servedErr)...)
	}
	file, err := finalPath(path)
	if err != nil {
		return read("its final path: %v", err)
	}
	if r.queued != nil {
		queued, err := r.queued()
		if err != nil {
			return read("the download archive's queue could not be read: %v", err)
		}
		for _, q := range queued {
			resolved, err := finalPath(q)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return read("a file the download archive's queue copies could not be resolved: %v", err)
			}
			if fileid.SamePathName(resolved, file) {
				return read("the download archive's queue still copies it to the archive folder")
			}
		}
	}
	if _, mine, err := underAny(file, own); err != nil {
		return read("%v", err)
	} else if !mine {
		return read("it lies outside OA's own model folders, the job store and Setup's own stores")
	}
	// Applications are asked only about a file the runtime could remove.
	if r.published != nil {
		named, err := r.published()
		if err != nil {
			return read("the folders applications publish could not be read: %v", err)
		}
		folders = append(folders, named...)
	}
	folder, in, err := underAny(file, folders)
	if err != nil {
		return read("%v", err)
	}
	if in {
		return read("it lies in %s, a folder another program reads", folder)
	}
	link, in, err := r.links.linkedFrom(file, folders)
	if err != nil {
		return read("%v", err)
	}
	if in {
		return read("the link %s, in a folder another program reads, resolves to it", link)
	}
	if r.lent != nil {
		links, err := r.lent()
		if err != nil {
			return read("the lend ledger could not be read: %v", err)
		}
		link, lent, err := sameFileAsAny(path, links)
		if err != nil {
			return read("%v", err)
		}
		if lent {
			return read("the model bridge lends it at %s", link)
		}
	}
	if !generation.current() {
		return read("%v", errInventoryViewChanged)
	}
	return false
}

// underAny reports the first folder the file at final lies in, each folder
// compared by its final path. A folder that does not exist holds nothing; one
// whose final path cannot be read is the error.
func underAny(final string, folders []string) (string, bool, error) {
	for _, folder := range folders {
		f, err := finalPath(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("the final path of %s: %w", folder, err)
		}
		if inFolder(final, f) || inFolder(final, filepath.Clean(folder)) {
			return folder, true, nil
		}
	}
	return "", false, nil
}

// linkWalkLimit bounds the entries one check reads in the folders.
const linkWalkLimit = 2_000_000

// linkCacheFor is how long one reading of the links in the folders serves
// further checks: a settle pass checks many files under the catalogue's
// lock, and reads the folders once.
const linkCacheFor = time.Minute

// linkCache keeps one reading of the link targets in a set of folders.
type linkCache struct {
	mu      sync.Mutex
	key     string
	at      time.Time
	targets []linkTarget
}

// reset drops the last reading: the next check reads the folders again. A
// removal pass starts with it, so no link made before the pass goes unseen.
func (c *linkCache) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key, c.targets = "", nil
}

// linkTarget is one link or junction and the final path it resolves to.
type linkTarget struct{ link, target string }

// linkedFrom reports a link or junction inside folders, or inside a folder
// such a link reaches, that resolves to the file at final or to a folder
// holding it.
func (c *linkCache) linkedFrom(final string, folders []string) (string, bool, error) {
	targets, err := c.read(folders)
	if err != nil {
		return "", false, err
	}
	for _, t := range targets {
		if inFolder(final, t.target) {
			return t.link, true, nil
		}
	}
	return "", false, nil
}

// read answers the link targets in folders, from the last reading of the
// same folders while it is younger than linkCacheFor. A nil cache reads
// every time.
func (c *linkCache) read(folders []string) ([]linkTarget, error) {
	if c == nil {
		return linkTargets(folders)
	}
	key := strings.Join(folders, "\x00")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key == key && time.Since(c.at) < linkCacheFor {
		return c.targets, nil
	}
	targets, err := linkTargets(folders)
	if err != nil {
		c.key, c.targets = "", nil
		return nil, err
	}
	c.key, c.at, c.targets = key, time.Now(), targets
	return targets, nil
}

// linkTargets walks folders and every folder a link in them reaches, each
// once, and answers each link or junction with its final path. A link that
// resolves nowhere reaches nothing; any other error, and more than
// linkWalkLimit entries, is the error.
func linkTargets(folders []string) ([]linkTarget, error) {
	var out []linkTarget
	seen := 0
	visited := map[string]bool{}
	queue := slices.Clone(folders)
	for len(queue) > 0 {
		folder := queue[0]
		queue = queue[1:]
		root, err := finalPath(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("the final path of %s: %w", folder, err)
		}
		key := identity.PathNameKey(root)
		if visited[key] {
			continue
		}
		visited[key] = true
		walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if seen++; seen > linkWalkLimit {
				return fmt.Errorf("the folders hold more than %d entries", linkWalkLimit)
			}
			if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
				return nil
			}
			target, err := finalPath(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("the link %s: %w", p, err)
			}
			out = append(out, linkTarget{link: p, target: target})
			if st, err := os.Stat(target); err == nil && st.IsDir() {
				queue = append(queue, target)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}
	return out, nil
}

// inFolder reports p inside folder or equal to it, comparing names as
// identity compares path names.
func inFolder(p, folder string) bool {
	return identity.SamePathName(p, folder) || identity.PathNameWithin(p, folder)
}

// sameFileAsAny reports the first link that is the file at path: its own
// name, or a link that resolves to it. A link that is gone is no reader;
// one that cannot be read is the error.
func sameFileAsAny(path string, links []string) (string, bool, error) {
	target, err := os.Stat(path)
	if err != nil {
		return "", false, err
	}
	for _, link := range links {
		for _, stat := range []func(string) (fs.FileInfo, error){os.Stat, os.Lstat} {
			st, err := stat(link)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", false, fmt.Errorf("the lent link %s: %w", link, err)
			}
			if os.SameFile(st, target) {
				return link, true, nil
			}
		}
	}
	return "", false, nil
}
