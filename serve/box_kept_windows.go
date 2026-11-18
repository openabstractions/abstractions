//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// A keptBox is the proof a box launch rests on: the box app's current exact
// applications@3 Keep, read by the launcher and the serving runtime alike.
type keptBox struct {
	app      string
	revision string
	record   string
	fileKey  string
	digest   string
	index    []byte
	file     applicationV3ManifestFile
	// declared: the box runs the kept declaration's box.host, proved on a
	// signed runtime; false is the unsigned preview path.
	declared bool
}

// holdKeptBox holds the program a box runs and proves it against
// the current exact applications@3 Keep. On a signed runtime that program
// is the kept, OA-signed declaration's box.host (A5-HOSTS 2); program, when
// given, must name it. An unsigned runtime proves no declaration
// (proofs-and-sources 4.1) and keeps the preview path: program is the kept
// entry's own image.
func holdKeptBox(ctx context.Context, state, app, program string) (*oasetup.HeldApplicationManifest, keptBox, error) {
	return holdKeptBoxPlacing(ctx, state, app, program, nil)
}

// holdKeptBoxPlacing is holdKeptBox that, on a signed runtime, first places
// the declared box program through fetch when the declaration says where it
// comes from.
func holdKeptBoxPlacing(ctx context.Context, state, app, program string, fetch boxProgramFetch) (*oasetup.HeldApplicationManifest, keptBox, error) {
	entry, stored, index, err := readKeptBox(ctx, state, app)
	if err != nil {
		return nil, keptBox{}, errKeptBoxImage
	}
	runtime, authority, err := oasetup.HoldRuntimeAuthority(ctx)
	if err != nil {
		return nil, keptBox{}, errKeptBoxImage
	}
	if authority.TrustsDeclarations() {
		return holdDeclaredBoxProgram(ctx, state, app, program, entry, stored, index, runtime, authority, fetch)
	}
	if err := runtime.Close(); err != nil {
		return nil, keptBox{}, errKeptBoxImage
	}
	complain("box open: this runtime is unsigned, so the box of", app, "runs the kept image in place of the declared box program")
	image, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		return nil, keptBox{}, errKeptBoxImage
	}
	proved := false
	defer func() {
		if !proved {
			image.Close()
		}
	}()
	if applicationV3HeldKey(image) != stored.Source.FileKey ||
		!sameBoxProgram(stored.Source.Program, image.Program) ||
		!bytes.Equal(image.Bytes, stored.Raw) || !bytes.Equal(image.Panel, stored.Panel) ||
		identity.ScriptHostProgram(image.Program, image.Code) {
		return nil, keptBox{}, errKeptBoxImage
	}
	digest, size, err := oasetup.ApplicationHeldPin(ctx, image)
	if err != nil || digest == "" {
		return nil, keptBox{}, errKeptBoxImage
	}
	if stored.Source.signed() {
		if !oasetup.HeldSigned(image) || image.Code.Subject != stored.Source.Code.Subject || image.Code.Issuer != stored.Source.Code.Issuer ||
			stored.Source.ImageSHA256 != "" && stored.Source.ImageSHA256 != digest {
			return nil, keptBox{}, errKeptBoxImage
		}
	} else if image.Signed || digest != stored.Image || size != stored.ImageSize {
		return nil, keptBox{}, errKeptBoxImage
	}
	proof := keptBox{app: app, revision: entry.Revision, record: entry.FileHash, fileKey: stored.Source.FileKey, digest: digest, index: index, file: stored}
	if err := proof.check(ctx, state, image, program); err != nil {
		return nil, keptBox{}, err
	}
	proved = true
	return image, proof, nil
}

// holdDeclaredBoxProgram proves the kept declaring image against the
// running runtime's release key, reads its box, and holds box.host. The
// launch holds the declaration again through its start (holdBoxDeclaration).
func holdDeclaredBoxProgram(ctx context.Context, state, app, program string, entry applicationV3Registration, stored applicationV3ManifestFile, index []byte, runtime *oasetup.RunningImageHold, authority oasetup.RuntimeAuthority, fetch boxProgramFetch) (_ *oasetup.HeldApplicationManifest, _ keptBox, err error) {
	declaring, err := holdPanelAdopterDeclaration(ctx, stored, authority)
	err = errors.Join(err, runtime.Close())
	if err != nil {
		if declaring != nil {
			declaring.Close()
		}
		return nil, keptBox{}, errKeptBoxImage
	}
	defer declaring.Close()
	panel, err := oasetup.ParseApplicationPanel(stored.Panel, app, stored.Raw)
	if err != nil || panel == nil {
		return nil, keptBox{}, errKeptBoxImage
	}
	host, _, err := holdDeclaredBoxHostPlacing(ctx, panel.Box, fetch)
	if errors.Is(err, errNoBoxProgram) {
		return nil, keptBox{}, err
	}
	if err != nil || program != "" && !sameBoxProgram(host.Program, program) {
		if host != nil {
			host.Close()
		}
		return nil, keptBox{}, errKeptBoxImage
	}
	proved := false
	defer func() {
		if !proved {
			host.Close()
		}
	}()
	digest, _, err := oasetup.ApplicationHeldPin(ctx, host)
	if err != nil || digest == "" || identity.ScriptHostProgram(host.Program, host.Code) {
		return nil, keptBox{}, errKeptBoxImage
	}
	proof := keptBox{app: app, revision: entry.Revision, record: entry.FileHash, fileKey: applicationV3HeldKey(host), digest: digest, index: index, file: stored, declared: true}
	if err := proof.check(ctx, state, host, host.Program); err != nil {
		return nil, keptBox{}, err
	}
	proved = true
	return host, proof, nil
}

// A native file key can be shared by two hardlinks. The pathname also
// selects the installation directory to which box.Open grants access.
func sameBoxProgram(a, b string) bool {
	return identity.SamePathName(identity.CanonicalProgramPath(a), identity.CanonicalProgramPath(b)) &&
		identity.SameSubjectProgram(a, b)
}

// A successful hash lives with the held image. Native write/delete exclusion
// plus Recheck keep the measured bytes fixed while the exact Keep remains.
func (p keptBox) check(ctx context.Context, state string, image *oasetup.HeldApplicationManifest, program string) error {
	return p.withCurrent(ctx, state, image, program, nil, nil, nil)
}

// withCurrent fences a cooperating registry change through a box effect.
// The held images and the bounded current registration are rechecked with
// the descriptor CAS. Signature verification happened before this lock.
func (p keptBox) withCurrent(ctx context.Context, state string, image *oasetup.HeldApplicationManifest, program string, held *heldBoxDeclaration, choice *appBoxChoice, effect func() error) error {
	var runtime *oasetup.RunningImageHold
	var declaring *oasetup.HeldApplicationManifest
	if held != nil {
		runtime, declaring = held.runtime, held.declaring
	}
	if p.digest == "" || !sameBoxProgram(image.Program, program) {
		return errKeptBoxImage
	}
	release, err := lockKeptBoxes(ctx, state)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errKeptBoxImage
	}
	defer release()
	commit := func() error {
		key, err := identity.FileKey(program)
		if err != nil || key != p.fileKey {
			return errKeptBoxImage
		}
		// An effect may use the program's path: the strict hold is back and
		// the name rechecked before it runs.
		recheck := image.Recheck
		if effect != nil {
			recheck = image.HoldStrictly
		}
		entry, _, index, err := readKeptBoxLocked(ctx, state, p.app)
		if err != nil || entry.Revision != p.revision || entry.FileHash != p.record || recheck(ctx) != nil {
			return errKeptBoxImage
		}
		if runtime != nil && ((runtime.Signed || p.declared) && !bytes.Equal(p.index, index) || runtime.Recheck(ctx) != nil) {
			return errKeptBoxImage
		}
		if declaring != nil && declaring.Recheck(ctx) != nil || p.declared && (runtime == nil || declaring == nil) && effect != nil {
			return errKeptBoxImage
		}
		if effect != nil && ctx.Err() == nil {
			return effect()
		}
		return ctx.Err()
	}
	if choice == nil {
		return commit()
	}
	// The descriptor CAS precedes box.json when a launch requires both.
	// SetBox owns the box.json CAS alone. The wait between grant and start
	// holds neither lock.
	return withCurrentBoxChoice(ctx, state, p.app, *choice, commit)
}

func withCurrentBoxChoice(ctx context.Context, state, app string, expected appBoxChoice, effect func() error) error {
	path := appBoxPath(state)
	release, err := cas.LockContext(ctx, path, true)
	if err != nil {
		return unreadableBoxSettings(ctx, path)
	}
	defer release()
	current, err := appBoxSelection(ctx, state, app)
	var undecodable *appBoxUndecodable
	if err != nil && !errors.As(err, &undecodable) {
		return unreadableBoxSettings(ctx, path)
	}
	if current != expected {
		return errors.New("box open: the box choice changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return effect()
}

// errKeptBoxImage refuses a box program that is not the box app's kept or
// pinned program.
var errKeptBoxImage = errors.New("The box's program is not the app's kept or pinned program.")

var errBoxSettingsUnreadable = errors.New("waiting for your sandbox settings to be readable")

func unreadableBoxSettings(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	complain("box open: unreadable sandbox settings file", path)
	return errBoxSettingsUnreadable
}

// heldBoxDeclaration holds, through the box's start, the proof its
// widenings rest on: the running runtime's image and, on a signed runtime,
// the kept declaring image (proofs-and-sources 4.3).
type heldBoxDeclaration struct {
	app       string
	widenings []box.Widening
	runtime   *oasetup.RunningImageHold
	declaring *oasetup.HeldApplicationManifest
}

func (h *heldBoxDeclaration) close() error {
	var err error
	if h.runtime != nil {
		err = h.runtime.Close()
	}
	if h.declaring != nil {
		err = errors.Join(err, h.declaring.Close())
	}
	h.runtime, h.declaring = nil, nil
	return err
}

func (p keptBox) holdBoxDeclaration(ctx context.Context, image *oasetup.HeldApplicationManifest) (_ heldBoxDeclaration, err error) {
	runtime, authority, err := oasetup.HoldRuntimeAuthority(ctx)
	if err != nil {
		return heldBoxDeclaration{}, errKeptBoxImage
	}
	if authority.TrustsDeclarations() != p.declared {
		return heldBoxDeclaration{}, errors.Join(errKeptBoxImage, runtime.Close())
	}
	if !authority.TrustsDeclarations() {
		complain("box open: this runtime trusts no app's declaration, so the box of", p.app, "opens with no widening")
		return heldBoxDeclaration{app: p.app, runtime: runtime}, nil
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, runtime.Close())
		}
	}()
	declaring, err := holdPanelAdopterDeclaration(ctx, p.file, authority)
	if err != nil {
		return heldBoxDeclaration{}, errKeptBoxImage
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, declaring.Close())
		}
	}()
	panel, err := oasetup.ParseApplicationPanel(p.file.Panel, p.app, p.file.Raw)
	if err != nil || panel == nil || panel.Box == nil || panel.Box.Host == nil || image.Recheck(ctx) != nil {
		return heldBoxDeclaration{}, errKeptBoxImage
	}
	widenings := make([]box.Widening, 0, len(panel.Box.Widenings))
	for _, w := range panel.Box.Widenings {
		widenings = append(widenings, box.Widening{Kind: w.Kind, Reason: w.Reason})
	}
	return heldBoxDeclaration{app: panel.Name, widenings: widenings, runtime: runtime, declaring: declaring}, nil
}

func lockKeptBoxes(ctx context.Context, state string) (func(), error) {
	return cas.LockContext(ctx, filepath.Join(state, "applications", "descriptors.json"), true)
}

// The launcher and serving runtime read the same immutable registration
// publication under its existing lock. This read verifies the retained
// record's structure and digest. It does not project or change the registry.
func readKeptBox(ctx context.Context, state, app string) (applicationV3Registration, applicationV3ManifestFile, []byte, error) {
	release, err := lockKeptBoxes(ctx, state)
	if err != nil {
		return applicationV3Registration{}, applicationV3ManifestFile{}, nil, err
	}
	defer release()
	return readKeptBoxLocked(ctx, state, app)
}

func readKeptBoxLocked(ctx context.Context, state, name string) (applicationV3Registration, applicationV3ManifestFile, []byte, error) {
	store := &applicationV3Registrations{dir: nativeRegistrationPath(state), decode: keptBoxManifest(name)}
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(store.dir, "index.json"), applicationV3IndexLimit)
	if err != nil {
		return applicationV3Registration{}, applicationV3ManifestFile{}, nil, err
	}
	entries, _, err := store.readProgramIndexTolerant(ctx, raw)
	entry, found := entries[name]
	if err != nil || !found || entry.State != "enabled" || !entry.servesApplication(name) {
		return applicationV3Registration{}, applicationV3ManifestFile{}, nil, errKeptBoxImage
	}
	file, err := store.readEntryLocked(ctx, name, entry)
	return entry, file, raw, err
}

// keptBoxManifest decodes only the box app's own kept manifest.
func keptBoxManifest(app string) func([]byte, string, *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
	return func(raw []byte, program string, _ *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
		normalized, _ := oasetup.ApplicationV3RetainedManifest(raw)
		m, err := registration.DecodeManifest(normalized)
		if err != nil || m.Name != app {
			return wire.ApplicationDescriptor{}, "", errKeptBoxImage
		}
		canonical := applicationV3PriorCanonical(registration.EncodeManifest(m), raw)
		return wire.ApplicationDescriptor{Name: m.Name, Title: m.Title, Program: program}, applicationV3Hash(canonical), nil
	}
}

// The job root's Keep is immutable for this suspended launch. check reads
// the current registration under its descriptor lock and verifies the image.
func (p keptBox) checkJobRoot(ctx context.Context, state string, image *oasetup.HeldApplicationManifest, root box.JobRoot) error {
	if root.Keep == "" || root.Revision == "" || root.Keep != p.record || root.Revision != p.revision {
		return errKeptBoxImage
	}
	return p.check(ctx, state, image, root.Program)
}

// title is the kept declaration's person-facing title, else its app name.
func (p keptBox) title() string {
	normalized, _ := oasetup.ApplicationV3RetainedManifest(p.file.Raw)
	if m, err := registration.DecodeManifest(normalized); err == nil && m.Name == p.app && strings.TrimSpace(m.Title) != "" {
		return strings.TrimSpace(m.Title)
	}
	return p.app
}
