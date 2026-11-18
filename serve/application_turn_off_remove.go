package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// integrationConnectionRemoveArgument is the command line on which an
// integration image takes its entry out of its app's settings and ends:
// the plug's ConnectionRemoveArgument.
const integrationConnectionRemoveArgument = "--oa-connection-remove"

// errConnectionRemoveUnsupported is a platform where the runtime does not
// yet run an integration's removal; the entry stays until the uninstaller.
var errConnectionRemoveUnsupported = errors.New("integration: removing the entry is not built on this platform")

// connectionRemovals holds the apps whose entry removal is queued or runs,
// so two Turn offs give one run.
type connectionRemovals struct {
	mu      sync.Mutex
	pending map[string]bool
	// runs counts the removals queued or running.
	runs sync.WaitGroup
}

// claim marks name's removal pending and reports whether none was.
func (r *connectionRemovals) claim(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending[name] {
		return false
	}
	if r.pending == nil {
		r.pending = map[string]bool{}
	}
	r.pending[name] = true
	r.runs.Add(1)
	return true
}

func (r *connectionRemovals) release(name string) {
	r.mu.Lock()
	delete(r.pending, name)
	r.mu.Unlock()
	r.runs.Done()
}

// removeEntryAfterTurnOff takes the app's entry out of its own settings
// after the person's Turn off has answered. It starts the installed
// integration image once with integrationConnectionRemoveArgument, in the
// background, under the press's deadline and the image's declared
// readiness deadline. It holds the app's connection lock, so a Turn on
// pressed meanwhile connects after it and the entry is there at the end.
func (h *applicationsHost) removeEntryAfterTurnOff(ctx context.Context, name, title string) {
	// The runtime's Close waits for the removal as for every worker; a
	// runtime already stopping starts none.
	if !h.reserveWorker() {
		return
	}
	if !h.removals.claim(name) {
		h.workers.Done()
		return
	}
	after, cancel := h.afterPress(ctx)
	go func() {
		defer h.workers.Done()
		defer cancel()
		unlock := h.lockConnection(name)
		// The claim ends while the lock is still held: a Turn off pressed
		// after a Turn on that waits for this lock claims its own removal.
		defer func() {
			h.removals.release(name)
			unlock()
		}()
		// A Turn on that ran first gave the app its registration back; its
		// entry stays.
		if h.directory.registeredName(name) {
			return
		}
		err := h.removeEntry(after, name)
		switch {
		case err == nil:
			h.directory.connections.update(name, func(r *appConnection) { r.InProgress, r.Failure = false, "" })
		case errors.Is(err, errConnectionRemoveUnsupported), errors.Is(err, errNoConnectionRemove):
			slog.Info("applications: the entry in the app's settings stays after Turn off", "app", name, "reason", err)
		case h.stopping():
			// The runtime stopped the removal: nothing is recorded, as if it
			// had not started.
			slog.Info("applications: the runtime stopped before the entry left the app's settings", "app", name)
		default:
			slog.Warn("applications: could not take the entry out of the app's settings after Turn off", "app", name, "error", err)
			h.writeConnectionRemoveFailed(name, title)
		}
	}()
}

// errNoConnectionRemove is an app whose installed integration declares no
// connection calls, or none is installed: there is no entry to take out.
var errNoConnectionRemove = errors.New("integration: no installed image declares connection.remove")

// removeEntry finds the installed integration image of name, admits it as
// registration does, and runs it with integrationConnectionRemoveArgument.
func (h *applicationsHost) removeEntry(ctx context.Context, name string) error {
	if h.connectionRemove != nil {
		return h.connectionRemove(ctx, name)
	}
	d := h.directory
	found, ok := d.installedIntegrationFound(name)
	if !ok {
		return errNoConnectionRemove
	}
	for _, program := range found.Programs {
		held, next := d.admitInstalledIntegration(ctx, found, program)
		if held == nil {
			if next {
				continue
			}
			return errRemovalNotAdmitted
		}
		manifest, err := integrationImageManifest(held.Bytes)
		if err != nil || !manifestOffersCommand(manifest, integrationConnectionRemove) {
			_ = held.Close()
			return errNoConnectionRemove
		}
		limit := time.Duration(manifest.Host.ReadinessDeadlineMs) * time.Millisecond
		if limit <= 0 {
			_ = held.Close()
			return errors.New("integration: its manifest declares no readiness deadline")
		}
		run, end := context.WithTimeout(ctx, limit)
		defer end()
		desktop, err := messageStartNativeSession()
		if err != nil {
			_ = held.Close()
			return err
		}
		image := held.OwnedImage()
		// An unsigned image in an administrator-only integrations folder
		// registers on that folder's trust (admitIntegrationImage); its
		// removal starts on the same trust, from the image held here.
		image.Pinned = image.Pinned || found.Machine && !found.Signed
		image.Env = d.ownedApplicationEnvironment()
		slog.Info("applications: Turn off's removal starts the installed image", "app", name, "program", image.Program, "signed", held.Signed, "signer", held.Code.Subject, "sha256", held.ImageSHA256)
		// runConnectionRemove closes the held image.
		return connectionRemoveRun(run, image, ownedApplicationBinding{application: name, account: d.owner, desktop: desktop}, []string{integrationConnectionRemoveArgument})
	}
	return errNoConnectionRemove
}

// connectionRemoveRun starts the admitted image; tests watch what it is given.
var connectionRemoveRun = runConnectionRemove

// errRemovalNotAdmitted is an installed image the runtime does not trust
// with the app's name; it is not started.
var errRemovalNotAdmitted = errors.New("integration: the installed image does not hold the app's name")

// integrationImageManifest decodes an installed image's manifest.
func integrationImageManifest(raw []byte) (*registrationwire.Manifest, error) {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func manifestOffersCommand(m *registrationwire.Manifest, command string) bool {
	for _, c := range m.Offers.Commands {
		if c.Name == command {
			return true
		}
	}
	return false
}

// writeConnectionRemoveFailed writes the Activity line of a removal that
// failed. The app's row still reads Turned off.
func (h *applicationsHost) writeConnectionRemoveFailed(name, title string) {
	if h.v3 == nil || h.v3.policy == nil {
		return
	}
	h.v3.policy.writeActivity("application.connection.remove_failed", connectionRemoveFailedWords(title, name), map[string]string{"app": name})
}

func connectionRemoveFailedWords(title, name string) string {
	if title == "" {
		title = name
	}
	return "OpenAbstractions couldn't take its entry out of " + title + "'s settings."
}

// removeOutput keeps the first part of a removal's error output for its
// log line, escaped to one line.
type removeOutput struct {
	mu   sync.Mutex
	kept []byte
}

const removeOutputKept = 2048

func (o *removeOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if room := removeOutputKept - len(o.kept); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		o.kept = append(o.kept, p[:room]...)
	}
	return len(p), nil
}

func (o *removeOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Trim(strconv.Quote(string(o.kept)), `"`)
}

// removeExitError is a removal that ended with a code other than 0.
func removeExitError(code int, stderr *removeOutput, program string) error {
	return errors.New("integration: " + filepath.Base(program) + " ended with code " + strconv.Itoa(code) + ": " + stderr.String())
}
