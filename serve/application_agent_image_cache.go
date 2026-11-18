package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// A verified agent image keeps its verdict while its file stays as verified.
// Admission runs on every native inbox check and on each message request, and
// the enrollment read runs for the sender and receiver of the messages a
// headers or body read, a listing or a progress pass reconciles; on the
// owner's PC in 0.8.0 that verified each connected helper ten times a second
// and kept 1.5 cores busy. A full verification opens the image twice,
// verifies its whole Authenticode signature and resolves the installed
// gateway through the MSI owner.
//
// Two observations follow the file. A watch on the image's folder, armed
// before the verification, drops the verdict at the first change the folder
// reports: a write in place drops it even when the writer restores
// FILE_BASIC_INFO afterwards, ChangeTime included, and so does a reinstall
// that moves the shared gateway onto this file. The stamp, read on every
// check, notices a replaced, relinked or hard-linked image, and on a volume
// with a change journal any write to it, times suppressed or restored alike. An image whose
// stamp cannot be read is verified on every call. An image whose folder this
// account cannot open for notification keeps the stamp alone: rewriting the
// image in place needs write access, and a folder that refuses this account a
// listing is a folder it does not write, such as WindowsApps.
//
// applicationAgentImageRecheck bounds a verdict for the facts no file
// records: a change in certificate trust or revocation, which a person makes
// on a scale of minutes. Cache hits never extend it.
const applicationAgentImageRecheck = time.Minute

// applicationAgentStamp is the cheap per-check observation of an agent image:
// its file key in the identity owner's spelling, its name count, size, last
// write and metadata change time, and on Windows the change journal's
// sequence number of its last change, read from one handle that does not
// follow a final link.
type applicationAgentStamp struct {
	Key              string
	Links            uint64
	Size             int64
	Written, Changed int64
	Journal          int64
}

type applicationAgentVerified struct {
	stamp    applicationAgentStamp
	image    applicationAgentImage
	excluded bool
	at       time.Time
	watch    *applicationAgentWatch
}

// applicationAgentWatch follows one image's folder from before its
// verification. changed reports true from the folder's first reported change,
// or from the end of the watch, on.
type applicationAgentWatch struct {
	stale   atomic.Bool
	stop    func()
	stopped sync.Once
	// seen closes once the watch has marked itself changed.
	seen chan struct{}
}

// watchAgentImage arms a watch on program's folder. The watch marks itself
// changed at the folder's first reported change, or when it ends, and stops.
// A reported change, and only that, also calls reported when it is set.
func watchAgentImage(program string, reported func()) (*applicationAgentWatch, error) {
	events, stop, _, err := watch.Dirs([]string{filepath.Dir(program)}, []string{program})
	if err != nil {
		return nil, err
	}
	w := &applicationAgentWatch{stop: stop, seen: make(chan struct{})}
	go func() {
		// The first signal, or the close that ends the watch, is a change.
		_, signalled := <-events
		w.stale.Store(true)
		close(w.seen)
		w.close()
		if signalled && reported != nil {
			reported()
		}
	}()
	return w, nil
}

func (w *applicationAgentWatch) changed() bool { return w != nil && w.stale.Load() }

// close stops the watch; its goroutine then reads the closed channel.
func (w *applicationAgentWatch) close() {
	if w != nil {
		w.stopped.Do(w.stop)
	}
}

// applicationAgentImages holds the last verification per registered program
// and binding. Its lock is independent of the directory lock; verification
// never runs under either.
type applicationAgentImages struct {
	mu      sync.Mutex
	entries map[string]applicationAgentVerified
}

// forget drops every retained verification and stops its watch, so the next
// admission reads each image again.
func (c *applicationAgentImages) forget() {
	c.mu.Lock()
	entries := c.entries
	c.entries = nil
	c.mu.Unlock()
	for _, v := range entries {
		v.watch.close()
	}
}

// verifyAgentImage reads program's current image and publisher through the
// native identity owner and refuses the installed shared gateway.
func (d *applicationDirectory) verifyAgentImage(ctx context.Context, program, binding string) (applicationAgentImage, error) {
	read := d.agentImage
	if read == nil {
		read = readApplicationAgentImage
	}
	image, err := read(ctx, program, binding)
	if err != nil {
		return image, err
	}
	if d.agentExcluded == nil {
		return image, errors.New("agent enrollment: installed gateway identity unavailable")
	}
	excluded, err := d.agentExcluded(ctx, image.Program, image.Key)
	if err != nil {
		return image, err
	}
	if excluded {
		return image, errApplicationAgentSharedGateway
	}
	return image, nil
}

// admittedAgentImage is verifyAgentImage for admission checks and the current
// enrollment read. It reuses the last verification of program and binding
// while the watch on the image's folder has reported no change, the image's
// stamp is unchanged and names the verified file key, and the verification is
// younger than applicationAgentImageRecheck. Any other case verifies again.
func (d *applicationDirectory) admittedAgentImage(ctx context.Context, program, binding string) (applicationAgentImage, error) {
	image, _, err := d.admittedAgentImageVerdict(ctx, program, binding)
	return image, err
}

// agentImageVerdict names the retained verification an admission used: its
// folder watch and when it verified. The zero verdict retained nothing.
type agentImageVerdict struct {
	watch *applicationAgentWatch
	at    time.Time
}

// admittedAgentImageVerdict is admittedAgentImage that also names the
// retained verification it answered from.
func (d *applicationDirectory) admittedAgentImageVerdict(ctx context.Context, program, binding string) (applicationAgentImage, agentImageVerdict, error) {
	probe := d.agentStamp
	if probe == nil {
		probe = readApplicationAgentStamp
	}
	stamp, err := probe(program)
	if err != nil {
		image, err := d.verifyAgentImage(ctx, program, binding)
		return image, agentImageVerdict{}, err
	}
	key := program + "\x00" + binding
	now := d.now()
	d.agentImages.mu.Lock()
	v, ok := d.agentImages.entries[key]
	d.agentImages.mu.Unlock()
	if ok && !v.watch.changed() && v.stamp == stamp && v.image.Key == stamp.Key && !now.Before(v.at) && now.Sub(v.at) < applicationAgentImageRecheck {
		if v.excluded {
			return v.image, agentImageVerdict{}, errApplicationAgentSharedGateway
		}
		return v.image, agentImageVerdict{v.watch, v.at}, ctx.Err()
	}
	// The watch is armed before the verification, so a write during it drops
	// the verdict this call retains. Without one the verdict follows the stamp
	// alone (a nil watch reads unchanged). A reported change has the native
	// inbox enrollment recheck read the image again.
	watched, watchErr := watchAgentImage(program, d.requestNativeInboxEnrollment)
	if watchErr != nil {
		runtimeDiagnostic(logstore.LevelInfo, "agent enrollment: "+filepath.Dir(program)+" cannot be watched; its image verdict follows the stamp: "+watchErr.Error())
	}
	image, err := d.verifyAgentImage(ctx, program, binding)
	excluded := errors.Is(err, errApplicationAgentSharedGateway)
	if err != nil && !excluded || image.Key != stamp.Key {
		// Failures and a file replaced during verification are not retained.
		watched.close()
		return image, agentImageVerdict{}, err
	}
	var dropped []applicationAgentVerified
	d.agentImages.mu.Lock()
	if old, found := d.agentImages.entries[key]; found {
		dropped = append(dropped, old)
	}
	if d.agentImages.entries == nil || len(d.agentImages.entries) >= 64 && !ok {
		for _, old := range d.agentImages.entries {
			dropped = append(dropped, old)
		}
		d.agentImages.entries = map[string]applicationAgentVerified{}
	}
	d.agentImages.entries[key] = applicationAgentVerified{stamp: stamp, image: image, excluded: excluded, at: now, watch: watched}
	d.agentImages.mu.Unlock()
	for _, old := range dropped {
		old.watch.close()
	}
	if excluded {
		return image, agentImageVerdict{}, err
	}
	return image, agentImageVerdict{watched, now}, err
}
