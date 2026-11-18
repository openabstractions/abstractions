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
// A verdict is kept only on a volume with a change journal. The stamp, read
// on every check, carries the journal's sequence number of the file's last
// change, and every write moves it: a write through a writable mapped view,
// and one whose writer suppresses or restores the file's times, alike. The
// stamp also notices a replaced, relinked or hard-linked image. On a volume
// without a journal (FAT, exFAT, an NTFS volume that never had one) such a
// write leaves the times and size as they were and raises no folder
// notification, so every check there verifies in full, as does every check
// of an image whose stamp cannot be read.
//
// A watch on the image's folder, armed before the verification, drops the
// verdict at the first change the folder reports, such as a reinstall that
// moves the shared gateway onto this file. An image whose folder this account
// cannot open for notification keeps its verdict on the stamp alone.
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

// applicationAgentVerified is one retained verification: the stamp it
// verified, when, and the watch armed before it. An agent verification keeps
// its image reading and gateway exclusion; a kept program image verification
// (recaptureKeptImage) keeps the saved source it matched.
type applicationAgentVerified struct {
	stamp    applicationAgentStamp
	image    applicationAgentImage
	excluded bool
	kept     applicationV3Source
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
	return startWatch(events, stop, err, reported)
}

// watchFolder arms a watch on every entry of dir, as watchAgentImage does
// for one image.
func watchFolder(dir string, reported func()) (*applicationAgentWatch, error) {
	events, stop, _, err := watch.Dirs([]string{dir}, nil)
	return startWatch(events, stop, err, reported)
}

// startWatch follows events, as watchAgentImage describes.
func startWatch(events <-chan struct{}, stop func(), err error, reported func()) (*applicationAgentWatch, error) {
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

// close ends the watch and marks it changed before it returns, so no
// admission reuses a verdict whose watch has ended. The watch's goroutine then
// reads the closed channel.
func (w *applicationAgentWatch) close() {
	if w != nil {
		w.stale.Store(true)
		w.stopped.Do(w.stop)
	}
}

// witnessesEveryWrite reports whether the stamp carries the change journal's
// sequence number of the file's last change, the one field every write moves.
func (s applicationAgentStamp) witnessesEveryWrite() bool { return s.Journal != 0 }

// applicationAgentImages holds the last verification per registered program
// and binding, and per kept program image a saved provider launches from. Its
// lock is independent of the directory lock; verification never runs under
// either. After close it retains nothing.
type applicationAgentImages struct {
	mu      sync.Mutex
	entries map[string]applicationAgentVerified
	closed  bool
	// catalogs watches the package catalogs folder; its first reported
	// change forgets every retained verification, whose trust a catalog
	// may have decided.
	catalogs *applicationAgentWatch
}

// catalogsWatch is the armed watch on the package catalogs folder, or nil.
func (c *applicationAgentImages) catalogsWatch() *applicationAgentWatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.catalogs
}

// watchCatalogs arms the watch on the package catalogs folder unless one
// is armed and unchanged. A folder that does not exist or cannot be watched
// arms nothing; each verdict then ends with applicationAgentImageRecheck.
func (c *applicationAgentImages) watchCatalogs() {
	dir := packageCatalogFolder()
	if dir == "" {
		return
	}
	c.mu.Lock()
	armed := c.closed || c.catalogs != nil && !c.catalogs.changed()
	c.mu.Unlock()
	if armed {
		return
	}
	w, err := watchFolder(dir, c.forget)
	if err != nil {
		return
	}
	c.mu.Lock()
	if c.closed || c.catalogs != nil && !c.catalogs.changed() {
		c.mu.Unlock()
		w.close()
		return
	}
	c.catalogs = w
	c.mu.Unlock()
}

// current is key's retained verification while the watch on its folder has
// reported no change, its stamp equals stamp, and it is younger than
// applicationAgentImageRecheck at now. The caller checks that the
// verification read the image it names.
func (c *applicationAgentImages) current(key string, stamp applicationAgentStamp, now time.Time) (applicationAgentVerified, bool) {
	c.mu.Lock()
	v, ok := c.entries[key]
	c.mu.Unlock()
	return v, ok && stamp.witnessesEveryWrite() && !v.watch.changed() && v.stamp == stamp && !now.Before(v.at) && now.Sub(v.at) < applicationAgentImageRecheck
}

// retain records v as key's verification and ends the watch of each
// verification it displaces. A new key at 64 entries starts the store over.
// A stamp without the change journal's sequence number, or a store already
// closed, retains nothing: retain then ends v's watch and reports false.
func (c *applicationAgentImages) retain(key string, v applicationAgentVerified) bool {
	var dropped []applicationAgentVerified
	c.mu.Lock()
	if c.closed || !v.stamp.witnessesEveryWrite() {
		c.mu.Unlock()
		v.watch.close()
		return false
	}
	old, found := c.entries[key]
	if found {
		dropped = append(dropped, old)
	}
	if c.entries == nil || len(c.entries) >= 64 && !found {
		for _, old := range c.entries {
			dropped = append(dropped, old)
		}
		c.entries = map[string]applicationAgentVerified{}
	}
	c.entries[key] = v
	c.mu.Unlock()
	for _, old := range dropped {
		old.watch.close()
	}
	return true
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

// close forgets every retained verification and refuses each later retain,
// so a verification still running when its host closes leaves no verdict or
// watch behind.
func (c *applicationAgentImages) close() {
	c.mu.Lock()
	c.closed = true
	catalogs := c.catalogs
	c.catalogs = nil
	c.mu.Unlock()
	catalogs.close()
	c.forget()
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
	image.trust = d.agentImageTrust(ctx, image)
	if image.revocationUnknown {
		signerRevocationChecks.watch(&d.agentImages)
	}
	return image, nil
}

// admittedAgentImage is verifyAgentImage for admission checks and the current
// enrollment read. It reuses the last verification of program and binding
// while the image's stamp carries the change journal's sequence number, is
// unchanged and names the verified file key, the watch on the image's folder
// has reported no change, and the verification is younger than
// applicationAgentImageRecheck. Any other case verifies again.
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
	if err != nil || !stamp.witnessesEveryWrite() {
		image, err := d.verifyAgentImage(ctx, program, binding)
		return image, agentImageVerdict{}, err
	}
	key := program + "\x00" + binding
	now := d.now()
	if v, ok := d.agentImages.current(key, stamp, now); ok && v.image.Key == stamp.Key {
		if v.excluded {
			return v.image, agentImageVerdict{}, errApplicationAgentSharedGateway
		}
		return v.image, agentImageVerdict{v.watch, v.at}, ctx.Err()
	}
	// The watch is armed before the verification, so a write during it drops
	// the verdict this call retains. Without one the verdict follows the stamp
	// alone (a nil watch reads unchanged). A reported change has the native
	// inbox enrollment recheck read the image again.
	d.agentImages.watchCatalogs()
	watched, watchErr := watchAgentImage(program, d.agentAdmissionChangedElsewhere)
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
	if !d.agentImages.retain(key, applicationAgentVerified{stamp: stamp, image: image, excluded: excluded, at: now, watch: watched}) {
		return image, agentImageVerdict{}, err
	}
	if excluded {
		return image, agentImageVerdict{}, err
	}
	return image, agentImageVerdict{watched, now}, err
}
