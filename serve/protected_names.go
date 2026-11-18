package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/budget"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Protected names. A protected name registers only from a trusted image: one
// the running runtime's authority admits. Any other program that claims one is
// refused wherever it lies, and no question is shown for it. Every other
// program registers under its own name through the ordinary question and Keep.

// errProtectedNameUntrusted refuses a protected name to a known untrusted
// image.
var errProtectedNameUntrusted = errors.New("only a program this OpenAbstractions trusts holds this name")

// protectedName reports whether name is protected, compared after
// lowercasing with names, never display labels (condition 6):
//   - each catalogue entry's declaration name;
//   - each catalogue helper base, and on systems with versioned helper
//     images, each name of that helper's family, since a person's receiver
//     label delivers to them (Family);
//   - every name a present machine integration folder holds (condition 2).
//     An installed integration takes over only its own folder's name.
func protectedName(name string) bool {
	return ourName(name) || machineFolderName(name)
}

// ourName reports whether name is one of OpenAbstractions' own: an entry
// name of integrations.json or a name of a helper's family. Only an image
// whose bytes are vouched for holds one.
func ourName(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	for _, e := range integrations.All() {
		if strings.ToLower(e.Name) == name {
			return true
		}
	}
	return integrations.Family(name) != ""
}

// machineFolderName reports whether a present machine integration folder
// holds name. An unreadable machine root counts as holding every name.
func machineFolderName(name string) bool {
	name, valid := applicationNameKey(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	root := oasetup.IntegrationMachineRoot()
	if root == "" {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		slog.Warn("applications: the machine integrations folder is unreadable; every name counts as protected until it reads", "folder", root, "error", err)
		return true
	}
	if !valid {
		return false
	}
	for _, e := range entries {
		if held, ok := folderApplicationName(e.Name()); e.IsDir() && ok && held == name {
			return true
		}
	}
	return false
}

// folderApplicationName is the application name a folder stands for: its
// last element with ASCII letters lowercased, when that passes the
// descriptor's name check. Any other folder, such as one whose name holds a
// letter outside ASCII or ends in a dot or a space, stands for no
// application.
func folderApplicationName(folder string) (string, bool) {
	name, ok := applicationNameKey(filepath.Base(folder))
	return name, ok && name != ""
}

// applicationNameKey lowercases the ASCII letters of name and reports
// whether the result is a valid application name; it returns the lowercased
// name either way.
func applicationNameKey(name string) (string, bool) {
	b := []byte(name)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	key := string(b)
	return key, manifest.ValidName(key)
}

// machinePlacementCheck is the machine-owners check of an image and every
// folder above it; tests replace it.
var machinePlacementCheck = func(program string) error {
	return trustedpath.CheckExecutable(program, trustedpath.MachineOwners())
}

// placementDecides answers for another maker's name: a name a machine
// integration folder holds that is not one of ours. It belongs to the image
// an administrator placed in that folder, signed or not, while the image and
// every folder above it pass the machine-owners check; the check runs at
// every use. Any other program that claims it is refused. decided is false
// for one of our names, which needs a vouch, and for a name no folder holds.
func placementDecides(program, name string) (decided bool, err error) {
	if ourName(name) || !machineFolderName(name) {
		return false, nil
	}
	want, valid := applicationNameKey(strings.TrimSpace(name))
	if held, ok := folderApplicationName(filepath.Dir(program)); inMachineIntegrations(program) && valid && ok && held == want {
		if err := machinePlacementCheck(program); err == nil {
			return true, nil
		} else {
			slog.Warn("applications: a machine integration's image is not machine-owned; it holds no name", "program", program, "app", name, "error", err)
		}
	} else {
		slog.Warn("applications: a program outside its machine integration folder claimed that folder's name; it is refused", "program", program, "app", name)
	}
	return true, errProtectedNameUntrusted
}

// trustReading sorts one answer of the trust check (0fffc28a7b, 2).
type trustReading int

const (
	trustKnownTrusted trustReading = iota
	trustKnownUntrusted
	trustNotKnown
)

// readingOf sorts err. A definite answer wins over a transient cause joined
// to it. Only a transient cause is not known: an offline
// revocation source, an empty cache, a sharing violation or a scanner, a
// restart in progress. Every definite answer is known untrusted. A cause
// that is neither is never granted; protectedNameWaits answers it at once.
func readingOf(err error) trustReading {
	switch {
	case err == nil:
		return trustKnownTrusted
	case errors.Is(err, oasetup.ErrImageUntrusted):
		return trustKnownUntrusted
	case transientTrustCause(err):
		return trustNotKnown
	default:
		return trustNotKnown
	}
}

// lastingTrustCause reports whether err, read as not known, has a cause that
// does not pass by itself: neither transient, nor a definite answer, nor an
// ended wait.
func lastingTrustCause(err error) bool {
	return err != nil && readingOf(err) == trustNotKnown && !transientTrustCause(err) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// trustCausesLogged holds each lasting cause already logged.
var trustCausesLogged sync.Map

// trustRetryFirst is the first pause before the trust check is read again;
// each later pause doubles, up to trustRetryMost. Neither bounds the wait:
// the caller's deadline does.
const (
	trustRetryFirst = 50 * time.Millisecond
	trustRetryMost  = 2 * time.Second
)

// protectedNameAdmits reports nil when name is not protected or held has
// this runtime's authority. Another maker's integration name answers by
// nameHolderDecides. A known untrusted image is refused with one log
// line naming program and name. While the answer is not known, nothing is
// granted: the check is read again within the caller's deadline, or
// budget.Caller's ceiling when it set none, and at its end the answer names
// "trust of <program> could not be read yet" with the cause logged.
func (d *applicationDirectory) protectedNameAdmits(ctx context.Context, held *oasetup.HeldApplicationManifest, program, name string) error {
	if decided, err := d.nameHolderDecides(ctx, program, name, held); decided {
		return err
	}
	if !protectedName(name) {
		return nil
	}
	return d.protectedNameWaits(ctx, program, name, func(ctx context.Context) error { return d.trustOf(ctx, program, held) })
}

// trustOf is the trust check of program's image: held when the caller holds
// it, otherwise read for the check. A directory's imageTrust answers first,
// before any hold.
func (d *applicationDirectory) trustOf(ctx context.Context, program string, held *oasetup.HeldApplicationManifest) error {
	if d.imageTrust != nil {
		return d.imageTrust(ctx, program, held)
	}
	if held == nil {
		return sharedImageTrust.check(ctx, program, programImageTrust)
	}
	return protectedNameTrust(ctx, held)
}

// sharedImageTrust runs one trust check per program at a time. Callers that
// ask while it runs share it and its answer; the answer ends with that
// check, and no verdict is kept.
var sharedImageTrust = &imageTrustChecks{running: map[string]*imageTrustCheck{}}

type imageTrustChecks struct {
	mu      sync.Mutex
	running map[string]*imageTrustCheck
	// started counts the checks begun so far.
	started uint64
}

// imageTrustCheck is one running check: done closes with err, and the
// check's context ends when its last caller has left.
type imageTrustCheck struct {
	done    chan struct{}
	err     error
	callers int
	cancel  context.CancelFunc
	// number is the check's place in the order checks began.
	number uint64
}

// check answers run(program) for ctx, sharing a check of program that is
// already running.
func (c *imageTrustChecks) check(ctx context.Context, program string, run func(context.Context, string) error) error {
	err, _ := c.checkAfter(ctx, program, run, c.mark())
	return err
}

// mark is the number of checks begun so far.
func (c *imageTrustChecks) mark() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.started
}

// checkAfter answers as check does, and reports whether the check that
// answered began after mark: only such a check read the image as it was
// when mark was taken or later.
func (c *imageTrustChecks) checkAfter(ctx context.Context, program string, run func(context.Context, string) error, mark uint64) (error, bool) {
	c.mu.Lock()
	r, ok := c.running[program]
	if !ok {
		shared, cancel := context.WithCancel(context.WithoutCancel(ctx))
		if deadline, has := ctx.Deadline(); has {
			shared, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		}
		c.started++
		r = &imageTrustCheck{done: make(chan struct{}), cancel: cancel, number: c.started}
		c.running[program] = r
		go func() {
			r.err = run(shared, program)
			c.mu.Lock()
			delete(c.running, program)
			c.mu.Unlock()
			cancel()
			close(r.done)
		}()
	}
	r.callers++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		r.callers--
		if r.callers == 0 {
			r.cancel()
		}
		c.mu.Unlock()
	}
	select {
	case <-r.done:
		leave()
		return r.err, r.number > mark
	case <-ctx.Done():
		leave()
		return ctx.Err(), false
	}
}

// programTrust is the trust check of program's image, read for the check.
// A missing image is known untrusted.
func (d *applicationDirectory) programTrust(ctx context.Context, program string) error {
	return d.trustOf(ctx, program, nil)
}

// agentImageTrust is the trust check of a verified agent image, from the
// facts its verification read through its own hold.
func (d *applicationDirectory) agentImageTrust(ctx context.Context, image applicationAgentImage) error {
	if d.imageTrust != nil {
		return d.imageTrust(ctx, image.Program, nil)
	}
	return agentImageVouched(ctx, image)
}

// protectedNameWaits reads check until it answers, as protectedNameAdmits
// describes.
func (d *applicationDirectory) protectedNameWaits(ctx context.Context, program, name string, check func(context.Context) error) error {
	wait, cancel := budget.Within(budget.Caller(ctx), decisionBudget, decisionBudget)
	defer cancel()
	pause := trustRetryFirst
	for {
		err := check(wait)
		switch readingOf(err) {
		case trustKnownTrusted:
			return nil
		case trustKnownUntrusted:
			slog.Warn("applications: a program this OpenAbstractions does not trust claimed a protected name; it is refused",
				"program", program, "app", name, "error", err)
			return errProtectedNameUntrusted
		}
		if lastingTrustCause(err) {
			if _, seen := trustCausesLogged.LoadOrStore(err.Error(), true); !seen {
				slog.Warn("applications: trust of a program holding a protected name cannot be read; the name stays unusable and keeps its rules",
					"program", program, "app", name, "cause", err)
			}
			return fmt.Errorf("trust of %s %w: %v", program, oasetup.ErrTrustNotRead, err)
		}
		timer := time.NewTimer(pause)
		select {
		case <-wait.Done():
			timer.Stop()
			if caller := budget.Caller(ctx).Err(); errors.Is(caller, context.Canceled) {
				// The caller stopped waiting: its end is the answer, and the
				// trust stays as it was.
				return fmt.Errorf("trust of %s: the caller stopped waiting: %w", program, caller)
			}
			slog.Warn("applications: trust of a program holding a protected name could not be read yet; the name stays unusable and keeps its rules",
				"program", program, "app", name, "cause", err)
			return fmt.Errorf("trust of %s %w: %v", program, oasetup.ErrTrustNotRead, err)
		case <-timer.C:
		}
		pause = min(2*pause, trustRetryMost)
	}
}

// protectedNameRefusal is the registration answer for an error of
// protectedNameAdmits: forbidden for a known untrusted image, unavailable
// with the reason while its trust is not known.
func protectedNameRefusal(err error) (wire.ApplicationOutcome, string) {
	if errors.Is(err, errProtectedNameUntrusted) {
		return wire.ApplicationOutcomeForbidden, "protected_name"
	}
	return wire.ApplicationOutcomeUnavailable, err.Error()
}

// errStoredNameUntrusted is the answer for a stored registration of a
// protected name whose image is known untrusted: it binds nothing.
var errStoredNameUntrusted = errors.New("applications@3: the registered image of a protected name is not trusted; the registration binds nothing")

// storedProtectedNameBinds reports nil when the stored registration f of
// name may bind its held image:
//   - known trusted: the trust check admits the image;
//   - known untrusted: it binds nothing, with one log line; the
//     registration, its mark and its rules stay untouched;
//   - not known: an image whose digest, computed now, equals the pin OA's
//     store wrote binds without a wait when it lies in the machine
//     integrations folder or a current catalog lists it at or above the
//     newest floor. Any other waits within the caller's deadline as
//     protectedNameAdmits does, and nothing is served while it waits.
func (d *applicationDirectory) storedProtectedNameBinds(ctx context.Context, held *oasetup.HeldApplicationManifest, f applicationV3ManifestFile, name string) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := storedNameHolderDecides(ctx, held, f, name); decided {
		if errors.Is(err, errProtectedNameUntrusted) {
			return errStoredNameUntrusted
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := d.trustOf(ctx, f.Source.Program, held)
	switch readingOf(err) {
	case trustKnownTrusted:
		return nil
	case trustKnownUntrusted:
		slog.Warn("applications: a stored registration of a protected name binds nothing; its image is not trusted",
			"app", name, "program", f.Source.Program, "error", err)
		return errStoredNameUntrusted
	}
	if knownTrustedBefore(ctx, held, f) {
		slog.Info("applications: trust of a protected name's image could not be read; its pin and source vouch for it",
			"app", name, "program", f.Source.Program, "cause", err)
		return nil
	}
	if err := d.protectedNameWaits(ctx, f.Source.Program, name, func(ctx context.Context) error { return d.trustOf(ctx, f.Source.Program, held) }); err != nil {
		if errors.Is(err, errProtectedNameUntrusted) {
			return errStoredNameUntrusted
		}
		return err
	}
	return nil
}

// inMachineIntegrations reports whether program lies in an integration
// folder directly under the machine integrations root.
func inMachineIntegrations(program string) bool {
	root := oasetup.IntegrationMachineRoot()
	if root == "" {
		return false
	}
	same, err := identity.SameFile(filepath.Dir(filepath.Dir(program)), root)
	return err == nil && same
}

// enrolledProtectedNameBinds is storedProtectedNameBinds for an agent's
// enrollment: image is the enrolled helper's verified image, with its trust
// read, and mark is the enrollment OA's store wrote. Its pin vouches while
// trust is not known when the bytes match it and the helper lies in the
// machine integrations folder.
func (d *applicationDirectory) enrolledProtectedNameBinds(ctx context.Context, name string, image applicationAgentImage, mark selfMark) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := enrolledNameHolderDecides(image, mark, name); decided {
		if errors.Is(err, errProtectedNameUntrusted) {
			return errStoredNameUntrusted
		}
		return err
	}
	switch readingOf(image.trust) {
	case trustKnownTrusted:
		return nil
	case trustKnownUntrusted:
		slog.Warn("agent enrollment: the enrolled helper of a protected name binds nothing; its image is not trusted",
			"app", name, "program", image.Program, "error", image.trust)
		return errStoredNameUntrusted
	}
	if image.Hash != "" && agentImageBytesMatch(mark, image) && inMachineIntegrations(image.Program) {
		return nil
	}
	err := d.protectedNameWaits(ctx, image.Program, name, func(ctx context.Context) error { return d.programTrust(ctx, image.Program) })
	if errors.Is(err, errProtectedNameUntrusted) {
		return errStoredNameUntrusted
	}
	return err
}
