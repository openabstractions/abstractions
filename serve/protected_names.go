package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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

// errImageUntrusted marks a definite answer of the trust check: the image is
// known untrusted. Any answer without it, and any answer with a transient
// cause, is not known yet.
var errImageUntrusted = errors.New("the image does not have this runtime's authority")

// errProtectedNameUntrusted refuses a protected name to a known untrusted
// image.
var errProtectedNameUntrusted = errors.New("only a program this OpenAbstractions trusts holds this name")

// errTrustNotRead is the answer when the trust of an image stays unknown
// until the caller's deadline. The next call reads it again.
var errTrustNotRead = errors.New("could not be read yet")

// protectedName reports whether name is protected, compared after
// lowercasing with names, never display labels (condition 6):
//   - each catalogue entry's declaration name;
//   - each catalogue helper base, and on systems with versioned helper
//     images, each name of that helper's family, since a person's receiver
//     label delivers to them (integrations.ReceiverOf, Family);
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
	root := integrationMachineRoot()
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
// that is neither waits and is never granted.
func readingOf(err error) trustReading {
	switch {
	case err == nil:
		return trustKnownTrusted
	case errors.Is(err, errImageUntrusted):
		return trustKnownUntrusted
	case transientTrustCause(err):
		return trustNotKnown
	default:
		return trustNotKnown
	}
}

// trustRetryFirst is the first pause before the trust check is read again;
// each later pause doubles, up to trustRetryMost. Neither bounds the wait:
// the caller's deadline does.
const (
	trustRetryFirst = 50 * time.Millisecond
	trustRetryMost  = 2 * time.Second
)

// protectedNameAdmits reports nil when name is not protected or held has
// this runtime's authority. A known untrusted image is refused with one log
// line naming program and name. While the answer is not known, nothing is
// granted: the check is read again within the caller's deadline, or
// budget.Caller's ceiling when it set none, and at its end the answer names
// "trust of <program> could not be read yet" with the cause logged.
func (d *applicationDirectory) protectedNameAdmits(ctx context.Context, held *heldApplicationManifest, program, name string) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := placementDecides(program, name); decided {
		return err
	}
	return d.protectedNameWaits(ctx, program, name, func(ctx context.Context) error { return d.trustOf(ctx, program, held) })
}

// trustOf is the trust check of program's image: held when the caller holds
// it, otherwise read for the check. A directory's imageTrust answers first,
// before any hold.
func (d *applicationDirectory) trustOf(ctx context.Context, program string, held *heldApplicationManifest) error {
	if d.imageTrust != nil {
		return d.imageTrust(ctx, program, held)
	}
	if held == nil {
		return programImageTrust(ctx, program)
	}
	return protectedNameTrust(ctx, held)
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
			return fmt.Errorf("trust of %s %w: %v", program, errTrustNotRead, err)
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
func (d *applicationDirectory) storedProtectedNameBinds(ctx context.Context, held *heldApplicationManifest, f applicationV3ManifestFile, name string) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := placementDecides(f.Source.Program, name); decided {
		if err != nil {
			return errStoredNameUntrusted
		}
		return nil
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
	root := integrationMachineRoot()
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
	if decided, err := placementDecides(image.Program, name); decided {
		if err != nil {
			return errStoredNameUntrusted
		}
		return nil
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
