package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// The desktop integration duty's maintenance wait
// (setup_desktop_upgrade_windows.go): one pass per change of its inputs or
// exit of the host it waits on, under the operation's native claim.

// extensionFileStamp records the exact inputs of maintenance. Directory
// notifications can also report unrelated names in these folders.
type extensionFileStamp struct {
	key      string
	size     int64
	modified time.Time
	mode     fs.FileMode
	present  bool
}

type extensionFileWatches struct {
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}
	sources map[string]*watch.DirSource
	group   sync.WaitGroup
}

func newExtensionFileWatches(ctx context.Context) *extensionFileWatches {
	ctx, cancel := context.WithCancel(ctx)
	return &extensionFileWatches{
		ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1),
		sources: make(map[string]*watch.DirSource),
	}
}

func signalExtensionChange(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (w *extensionFileWatches) close() {
	w.cancel()
	for _, source := range w.sources {
		source.Close()
	}
	w.group.Wait()
}

// watchExtensionParent covers an absent leaf by watching the nearest
// existing ancestor. A later directory change can move custody closer.
// The file identity walk refuses remote link targets before reaching them.
func watchExtensionParent(ctx context.Context, path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		id, err := fileid.Resolve(ctx, fileid.Self, dir, fileid.Options{})
		if err == nil && id.IsDir() {
			return id.Path()
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func (w *extensionFileWatches) arm(paths []string) {
	dirs := map[string][]string{}
	for _, path := range paths {
		if filepath.IsAbs(path) {
			if dir := watchExtensionParent(w.ctx, path); dir != "" {
				dirs[dir] = append(dirs[dir], path)
			}
			if id, err := fileid.Resolve(w.ctx, fileid.Self, path, fileid.Options{}); err == nil && id.IsDir() {
				if _, watching := dirs[id.Path()]; !watching {
					dirs[id.Path()] = nil
				}
			}
		}
	}
	for dir, source := range w.sources {
		if _, keep := dirs[dir]; !keep || source.Err() != nil {
			source.Close()
			delete(w.sources, dir)
		}
	}
	for dir, paths := range dirs {
		if _, armed := w.sources[dir]; armed {
			continue
		}
		source, err := watch.NewDirSource([]string{dir}, paths, 50*time.Millisecond)
		if err != nil {
			log.Printf("setup: extension changes in %s: %v", dir, err)
			continue
		}
		if source.Mechanism() != watch.Native {
			source.Close()
			log.Printf("setup: native extension changes unavailable in %s", dir)
			continue
		}
		w.sources[dir] = source
		w.group.Go(func() {
			for range source.Changes() {
				signalExtensionChange(w.wake)
			}
			if w.ctx.Err() == nil && errors.Is(source.Err(), watch.ErrRootGone) {
				signalExtensionChange(w.wake)
			}
		})
	}
}

func extensionFileStamps(ctx context.Context, paths []string) map[string]extensionFileStamp {
	stamps := make(map[string]extensionFileStamp, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{})
		if err != nil {
			stamps[path] = extensionFileStamp{}
			continue
		}
		info, err := held.File().Stat()
		if err == nil {
			stamps[path] = extensionFileStamp{
				key: held.FileID().Key(), size: info.Size(), modified: info.ModTime(),
				mode: info.Mode(), present: true,
			}
		}
		held.Close()
	}
	return stamps
}

func extensionPendingRecoveryDelay(previous time.Duration, pending bool) time.Duration {
	if !pending {
		return 0
	}
	return min(max(2*time.Minute, 2*previous-time.Minute), 65*time.Minute)
}

// maintainExtensionOnChanges owns the maintenance wait, independently of
// its normal operation and claim. Native source loss never becomes a timer.
func maintainExtensionOnChanges(ctx context.Context, m extensionMaintenance, paths func() (inputs, written []string), run func(context.Context, func(*watch.ExitSource))) {
	if m.settled() || ctx.Err() != nil {
		return
	}
	files := newExtensionFileWatches(ctx)
	defer files.close()
	var contention *time.Timer
	var contentionDelay time.Duration
	clearContention := func() {
		if contention != nil {
			contention.Stop()
			contention = nil
		}
	}
	defer clearContention()
	var recovery *time.Timer
	clearRecovery := func() {
		if recovery != nil {
			recovery.Stop()
			recovery = nil
		}
	}
	defer clearRecovery()
	claim := m.claim
	m.claim = func() (func(), bool, error) {
		release, acquired, err := claim()
		// A durable edit can reach the watcher before its writer closes
		// the named claim. Only a verified pending operation owns a retry.
		pending := err == nil && !acquired && m.claimPending != nil && m.claimPending(ctx)
		contentionDelay = extensionPendingRecoveryDelay(contentionDelay, pending)
		if contentionDelay > 0 {
			contention = time.NewTimer(contentionDelay)
		}
		return release, acquired, err
	}
	exitWake := make(chan struct{}, 1)
	var exits sync.WaitGroup
	var cancelExits context.CancelFunc
	defer func() {
		if cancelExits != nil {
			cancelExits()
		}
		exits.Wait()
	}()
	inputs, written := paths()
	files.arm(inputs)
	previous := extensionFileStamps(ctx, inputs)
	m.pass = func(ctx context.Context) {
		if cancelExits != nil {
			cancelExits()
			exits.Wait()
		}
		var exitCtx context.Context
		exitCtx, cancelExits = context.WithCancel(ctx)
		run(exitCtx, func(source *watch.ExitSource) {
			exits.Go(func() {
				defer source.Close()
				select {
				case <-exitCtx.Done():
				case <-source.Exited():
					signalExtensionChange(exitWake)
				case <-source.Done():
					select {
					case <-source.Exited():
						signalExtensionChange(exitWake)
					default:
					}
				}
			})
		})
		// Record this pass's writes before releasing the native claim.
		// Its own receipt and package publication are not another request.
		maps.Copy(previous, extensionFileStamps(ctx, written))
		clearRecovery()
		if m.recoveryDelay != nil {
			if delay := m.recoveryDelay(); delay > 0 {
				recovery = time.NewTimer(delay)
			}
		}
	}
	m.watch(ctx, func(ctx context.Context) bool {
		for {
			var contentionWake, recoveryWake <-chan time.Time
			if contention != nil {
				contentionWake = contention.C
			}
			if recovery != nil {
				recoveryWake = recovery.C
			}
			select {
			case <-ctx.Done():
				return false
			case <-contentionWake:
				clearContention()
				return true
			case <-recoveryWake:
				clearRecovery()
				clearContention()
				contentionDelay = 0
				return true
			case <-exitWake:
			case <-files.wake:
				files.arm(inputs)
				current := extensionFileStamps(ctx, inputs)
				if maps.Equal(previous, current) {
					continue
				}
			}
			clearContention()
			contentionDelay = 0
			inputs, written = paths()
			files.arm(inputs)
			previous = extensionFileStamps(ctx, inputs)
			return true
		}
	})
}

// extensionMaintenance runs the existing operation under its native claim.
type extensionMaintenance struct {
	title         string
	claim         func() (func(), bool, error)
	settled       func() bool
	pass          func(context.Context)
	recoveryDelay func() time.Duration
	claimPending  func(context.Context) bool
}

func (m extensionMaintenance) tryPass(ctx context.Context) bool {
	release, acquired, err := m.claim()
	if err != nil {
		log.Printf("setup: %s integration update: %v", m.title, err)
		return false
	}
	if !acquired {
		return false
	}
	defer release()
	m.pass(ctx)
	return true
}

func (m extensionMaintenance) watch(ctx context.Context, await func(context.Context) bool) {
	for ctx.Err() == nil && !m.settled() {
		if m.tryPass(ctx) && m.settled() {
			return
		}
		if !await(ctx) {
			return
		}
	}
}
