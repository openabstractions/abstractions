package main

import (
	"context"
	"path/filepath"
	"slices"
	"sync/atomic"

	watch "github.com/openabstractions/abstraction-watch/go"
)

// Each wait owns a duplicate of the exact admitted process capture. Only an
// Exited signal can release a retired source's process fence.
type inboxExitSources map[*nativeInbox]*watch.ExitSource

func (s inboxExitSources) reconcile(ctx context.Context, b *nativeInboxBook, rows map[*nativeInbox]struct{}) (exited, fallback bool) {
	for row, source := range s {
		if _, current := rows[row]; !current {
			if source != nil {
				_ = source.Close()
			}
			delete(s, row)
		}
	}
	for row := range rows {
		source, exists := s[row]
		if !exists {
			if captured, err := watch.Exits(ctx, row.pin); err == nil && captured.Mechanism() == watch.Native {
				source = captured
				go func() {
					<-captured.Done()
					b.wakeWatchLocked()
				}()
			}
			s[row] = source
		}
		if s.exited(row) {
			exited = true
		} else {
			fallback = fallback || s.needsPoll(row)
		}
	}
	return exited, fallback
}

func (s inboxExitSources) needsPoll(row *nativeInbox) bool {
	source := s[row]
	if source == nil {
		return true
	}
	select {
	case <-source.Done():
		// A source that stopped without an exit supplies no liveness fact.
		return !s.exited(row)
	default:
		return false
	}
}

func (s inboxExitSources) exited(row *nativeInbox) bool {
	if source := s[row]; source != nil {
		select {
		case <-source.Exited():
			return true
		default:
		}
	}
	return false
}

func (b *nativeInboxBook) removeExited(ctx context.Context, sources inboxExitSources) bool {
	if !b.d.lock(ctx) {
		return false
	}
	defer b.d.unlock()
	for key, row := range b.rows {
		if sources.exited(row) {
			b.retireLocked(key, row)
		}
	}
	for key, row := range b.retired {
		if sources.exited(row) {
			row.pin.Close()
			delete(b.retired, key)
		}
	}
	return true
}

// These are the input files that can change the enrollment decision outside
// Serve. The Asks Book and in-process writers already publish their own edges.
func (b *nativeInboxBook) enrollmentFilesLocked() (map[string][]string, bool) {
	if len(b.rows) == 0 {
		return nil, false
	}
	d := b.d
	files := map[string][]string{}
	add := func(path string) {
		dir := filepath.Dir(path)
		files[dir] = append(files[dir], path)
	}
	add(filepath.Join(d.dir, "descriptors.json"))
	add(filepath.Join(d.dir, selfRegisteredFile))
	add(filepath.Join(d.dir, registrationEnrollmentFile))
	add(filepath.Join(d.dir, connectionsFile))
	v3 := nativeRegistrationPath(filepath.Dir(d.dir))
	if d.v3 != nil {
		v3 = d.v3.dir
		for _, entry := range d.v3.entries {
			if entry.FileRevision != "" {
				add(d.v3.filePath(entry.FileRevision))
			}
		}
	}
	add(filepath.Join(v3, "index.json"))
	missingImage := false
	for _, row := range b.rows {
		if row.admission == nil || row.admission.Image.Program == "" {
			missingImage = true
		} else {
			add(row.admission.Image.Program)
		}
	}
	for dir, names := range files {
		slices.Sort(names)
		files[dir] = slices.Compact(names)
	}
	return files, missingImage
}

type inboxEnrollmentSource struct {
	files   []string
	stop    func()
	done    chan struct{}
	stopped atomic.Bool
}

func (s *inboxEnrollmentSource) close() {
	if s.stop != nil {
		s.stopped.Store(true)
		s.stop()
		<-s.done
	}
}

type inboxEnrollmentSources map[string]*inboxEnrollmentSource

func (s inboxEnrollmentSources) reconcile(b *nativeInboxBook, files map[string][]string, retry bool) (armed, fallback bool) {
	for dir, prior := range s {
		if _, wanted := files[dir]; !wanted {
			delete(s, dir)
			prior.close()
		}
	}
	for dir, names := range files {
		prior := s[dir]
		if prior != nil && slices.Equal(prior.files, names) && (!prior.stopped.Load() || !retry) {
			fallback = fallback || prior.stopped.Load()
			continue
		}
		current := &inboxEnrollmentSource{files: names}
		s[dir] = current
		events, stop, err := watch.NativeDirEvents(dir, names)
		if err != nil {
			current.stopped.Store(true)
			fallback = true
		} else {
			current.stop = stop
			current.done = make(chan struct{})
			armed = true
			go func() {
				defer close(current.done)
				for range events {
					if !current.stopped.Load() {
						b.d.agentAdmissionChangedElsewhere()
					}
				}
				if current.stopped.CompareAndSwap(false, true) {
					b.d.agentAdmissionChangedElsewhere()
					b.wakeWatchLocked()
				}
			}()
		}
		if prior != nil {
			prior.close()
		}
	}
	return armed, fallback
}
