package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type hostSourceStamp map[string]struct{ Size, Changed int64 }

// Observe directory metadata only. A missing directory, or a path that is
// no directory, contributes no files.
// The immutable stamp travels with the exact publication it witnessed.
func (p *runtimeProviders) hostSources(d *applicationDirectory) hostSourceStamp {
	stamp := hostSourceStamp{}
	record := func(path string, info os.FileInfo) {
		stamp[path] = struct{ Size, Changed int64 }{info.Size(), info.ModTime().UnixNano()}
	}
	var scan func(string, bool) bool
	scan = func(dir string, holds bool) bool {
		if dir == "" {
			return true
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return hostSourceAbsent(dir, err)
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if holds && entry.IsDir() {
				if !scan(path, false) {
					return false
				}
				continue
			}
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return false
			}
			record(path, info)
		}
		return true
	}
	if !scan(p.dir, false) || !scan(p.installation, false) {
		return nil
	}
	paths := []string{p.disabledPath}
	if d != nil {
		dir := nativeRegistrationPath(filepath.Dir(d.dir))
		if !scan(dir, false) || !scan(setAsideFolder(dir), true) {
			return nil
		}
		paths = append(paths, filepath.Join(d.dir, "descriptors.json"), filepath.Join(d.dir, selfRegisteredFile), filepath.Join(d.dir, registrationEnrollmentFile), filepath.Join(d.dir, connectionsFile))
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil
		}
		record(path, info)
	}
	return stamp
}

var errHostSourceChanged = errors.New("host permissions: source changed during registry read")
var errUnprovedHost = errors.New("host permissions: unproved declaration")

func (p *runtimeProviders) failedHostRead(err error) {
	if p == nil || p.hostBindings == nil {
		return
	}
	b := p.hostBindings
	defer b.setReadRetry(true, err)
	for {
		prior := b.current.Load()
		if prior == nil || prior.view == nil || prior.adopting {
			return
		}
		next := *prior
		stamp := p.hostSources(p.hostDirectory())
		changed := stamp != nil && !maps.Equal(prior.stamp, stamp)
		if changed || prior.stamp == nil || !prior.adopted || prior.rightsPending || errors.Is(err, errUnprovedHost) || errors.Is(err, errHostSourceChanged) {
			next.view = nil
		} else {
			next.held = true
		}
		if b.swapCurrent(prior, &next) {
			if changed {
				runtimeWarning("providers: registry source changed, binding view withdrawn")
			}
			return
		}
	}
}

func (b *runtimeHostBindings) retryChannelLocked() chan struct{} {
	if b.retrySignal == nil {
		b.retrySignal = make(chan struct{}, 1)
	}
	return b.retrySignal
}
func (b *runtimeHostBindings) setReadRetry(active bool, err error) {
	b.recoveryMu.Lock()
	defer b.recoveryMu.Unlock()
	if !active {
		current := b.current.Load()
		if current == nil || current.view == nil || current.held {
			return
		}
	}
	if b.retrying.Swap(active) == active {
		return
	}
	if active {
		b.retryStart = time.Now()
		b.attempts = 0
		current := b.current.Load()
		step := "file"
		if errors.Is(err, errRegistryLock) {
			step = "directory lock"
		}
		runtimeWarning(fmt.Sprintf("providers: registry read incomplete step=%s held=%t error=%v", step, current != nil && current.held && current.view != nil, err))
	} else {
		runtimeWarning(fmt.Sprintf("providers: registry recovered duration=%s attempts=%d", time.Since(b.retryStart), b.attempts))
	}
	select {
	case b.retryChannelLocked() <- struct{}{}:
	default:
	}
}

var errRegistryLock = errors.New("registration owner")

// Observe the same directory instance as the read. A read may reclaim orphan
// manifests. Discard its result on any stamp change and require a fresh,
// stable read before returning declarations. The outer publication still
// checks for a concurrent authority edit, even one that already drained.
func (p *runtimeProviders) readStampedDeclarations(ctx context.Context, d *applicationDirectory, products bool, evidence *providerReadEvidence, freshHolds bool) ([]providerFile, string, []byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, "", nil, err
		}
		before := p.hostSources(d)
		pass := *evidence
		files, rev, raw, err := p.readDirectoryDeclarations(ctx, d, products, &pass, freshHolds)
		if err != nil {
			return nil, "", nil, err
		}
		after := p.hostSources(d)
		if before == nil || after == nil {
			return nil, "", nil, errors.New("host permissions: registry metadata unavailable")
		}
		if maps.Equal(before, after) {
			*evidence = pass
			*evidence.stamp = after
			return files, rev, raw, nil
		}
	}
	return nil, "", nil, errHostSourceChanged
}

// hostSourceAbsent reports a source folder that holds no files: missing, or
// a path that is no folder. Reading a plain file as a folder answers ENOTDIR
// on Linux and macOS and ERROR_DIRECTORY on Windows, so the path's own
// metadata decides, through a link as the read went. Any other read error
// keeps the last view.
func hostSourceAbsent(dir string, err error) bool {
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	info, statErr := os.Stat(dir)
	return statErr == nil && !info.IsDir()
}
