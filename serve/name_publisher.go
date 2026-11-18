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

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Another maker's integration name belongs to a publisher. The image an
// administrator placed in the name's machine integrations folder holds it by
// the folder check (placementDecides). Every other image holds it only when
// it is signed by the publisher of the name's holder: the image registered for
// the name, or with no registration the image in the name's machine folder.
// An image of another publisher registers nothing. An unsigned image holds no
// name a publisher or a machine folder holds: it is one exact file, its
// registration of that name is refused with one log line, and the Apps row
// shows the holder's copy. With no holder it registers through the
// person's question.

// errNameOtherPublisher refuses another maker's name to an image whose
// publisher is not the one holding the name. It is a known no.
var errNameOtherPublisher = fmt.Errorf("another publisher holds this name: %w", errProtectedNameUntrusted)

// codePublisher is the maker code and proof name, false for an unsigned
// image or a signature that names no maker.
func codePublisher(code identity.Code, proof identity.Proof) (identity.Maker, bool) {
	return identity.MakerOfCode(code, proof)
}

// nameImageChecked runs between the check of the path and its open; tests
// change the path there.
var nameImageChecked func(program string)

// verifyNameImage is the verdict on an image read by its path; tests replace
// it. A system that verifies only a held file gets the file held here.
// The held file is a regular file; a pipe, a folder or a link at the path
// is no image and answers an error before anything is opened. A local
// linked folder earlier on the path is followed, as merged system folders
// and ostree home folders are.
var verifyNameImage = func(ctx context.Context, program string) (identity.Code, identity.Proof, error) {
	code, proof, err := identity.VerifyFile(program, nil)
	if !errors.Is(err, identity.ErrUnimplemented) {
		return code, proof, err
	}
	named, err := os.Lstat(program)
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	if !named.Mode().IsRegular() {
		return identity.Code{}, identity.ProofNone, fmt.Errorf("%s is not a regular file", program)
	}
	if nameImageChecked != nil {
		nameImageChecked(program)
	}
	image, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Read: true, Links: fileid.FollowLocalLinks})
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	//unchecked: a read-only handle; closing it reports nothing a caller acts on
	defer image.Close()
	info, err := image.File().Stat()
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	namedKey, err := fileid.EntryKey(program)
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	heldKey, err := fileid.FileKeyOf(image.File())
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	// The entry at the path, read without following a link in its last
	// name, is the held regular file.
	if !info.Mode().IsRegular() || namedKey != heldKey {
		return identity.Code{}, identity.ProofNone, fmt.Errorf("%s changed while it was read", program)
	}
	return identity.VerifyHeldFile(image.File(), nil)
}

// imagePublisher is program's publisher: from held when the caller holds it,
// otherwise read for the check. err is a verdict not read now, a revocation
// or chain Windows could not check included.
func imagePublisher(ctx context.Context, program string, held *oasetup.HeldApplicationManifest) (identity.Maker, bool, error) {
	var code identity.Code
	var proof identity.Proof
	if held != nil {
		code, proof = held.Code, held.Proof
	} else {
		var err error
		if code, proof, err = verifyNameImage(ctx, program); err != nil {
			return identity.Maker{}, false, err
		}
	}
	m, ok := codePublisher(code, proof)
	if !ok && oasetup.VerdictNotRead(code) {
		return identity.Maker{}, false, errors.New(code.Status)
	}
	return m, ok, nil
}

// inNameMachineFolder reports whether program lies directly in name's folder
// under the machine integrations root.
func inNameMachineFolder(program, name string) bool {
	want, valid := applicationNameKey(strings.TrimSpace(name))
	held, ok := folderApplicationName(filepath.Dir(program))
	return valid && ok && held == want && inMachineIntegrations(program)
}

// integrationFolderName reports whether a folder under the machine or the
// account integrations root stands for name.
func integrationFolderName(name string) bool {
	if machineFolderName(name) {
		return true
	}
	root := oasetup.IntegrationAccountRoot()
	key, valid := applicationNameKey(strings.TrimSpace(name))
	if root == "" || !valid || key == "" {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		slog.Warn("applications: the account integrations folder is unreadable; every name counts as an integration's until it reads", "folder", root, "error", err)
		return true
	}
	for _, e := range entries {
		if held, ok := folderApplicationName(e.Name()); e.IsDir() && ok && held == key {
			return true
		}
	}
	return false
}

// fileNameHolder is the holder a stored registration f stands for, false
// when f is an unsigned program outside the name's machine folder, which
// holds the name for no other file.
func fileNameHolder(f applicationV3ManifestFile, name string) (oasetup.PublisherHolder, bool) {
	m, signed := codePublisher(f.Source.Code, f.Source.Proof)
	h := oasetup.PublisherHolder{Program: f.Source.Program, Maker: m, Signed: signed, Machine: inNameMachineFolder(f.Source.Program, name)}
	return h, h.HoldsByPublisherOrFolder()
}

// nameHolderOf reads the holder of another maker's name: the registration
// for it, else the image in its machine folder. held is false when no image
// holds the name by publisher or folder. err is a holder not read now.
func (d *applicationDirectory) nameHolderOf(ctx context.Context, name string) (holder oasetup.PublisherHolder, held bool, err error) {
	if d.v3 != nil {
		if !d.lock(ctx) {
			return oasetup.PublisherHolder{}, false, errors.New("the applications directory could not be read before the caller's deadline")
		}
		f, ok := d.v3.files[name]
		d.unlock()
		if ok {
			if h, holds := fileNameHolder(f, name); holds {
				return h, true, nil
			}
		}
	}
	if !machineFolderName(name) {
		return oasetup.PublisherHolder{}, false, nil
	}
	want, _ := applicationNameKey(strings.TrimSpace(name))
	for _, found := range oasetup.InstalledIntegrations() {
		if held, ok := folderApplicationName(found.Folder); !found.Machine || !ok || held != want {
			continue
		}
		for _, program := range found.Programs {
			code, proof, err := verifyNameImage(ctx, program)
			if err != nil {
				return oasetup.PublisherHolder{}, false, err
			}
			m, signed := codePublisher(code, proof)
			if !signed && oasetup.VerdictNotRead(code) {
				return oasetup.PublisherHolder{}, false, errors.New(code.Status)
			}
			return oasetup.PublisherHolder{Program: program, Maker: m, Signed: signed, Machine: true}, true, nil
		}
	}
	return oasetup.PublisherHolder{}, false, nil
}

// holderDecides answers for program's claim on another maker's name held by
// holder: nil for the holder's own publisher, errNameOtherPublisher for
// another, errProtectedNameUntrusted for an unsigned image or for any image
// claiming a name an unsigned machine image holds, and errTrustNotRead while
// program's publisher is not read. Each refusal writes one log line.
func holderDecides(ctx context.Context, program, name string, held *oasetup.HeldApplicationManifest, holder oasetup.PublisherHolder) error {
	if !holder.Signed {
		slog.Warn("applications: a program outside its machine integration folder claimed that folder's name; it is refused", "program", program, "app", name, "holder", holder.Program)
		return errProtectedNameUntrusted
	}
	maker, signed, err := imagePublisher(ctx, program, held)
	if err != nil {
		slog.Warn("applications: the publisher of a program claiming an integration's name could not be read now; nothing changes until it is", "program", program, "app", name, "cause", err)
		return fmt.Errorf("publisher of %s %w: %v", program, oasetup.ErrTrustNotRead, err)
	}
	if !signed {
		slog.Warn("applications: an unsigned program claimed a name its publisher holds; it is refused", "program", program, "app", name, "holder", holder.Program)
		return errProtectedNameUntrusted
	}
	if maker != holder.Maker {
		slog.Warn("applications: a program of another publisher claimed an integration's name; it registers nothing", "program", program, "app", name,
			"publisher", maker.Organization, "holder", holder.Program, "holder_publisher", holder.Maker.Organization)
		return errNameOtherPublisher
	}
	return nil
}

// nameHolderDecides answers for another maker's name, one with an
// integration folder: the folder check for an image in the name's machine
// folder, else the publisher rule against the name's holder. decided is
// false for one of our names, which needs a vouch, and for a name no image
// holds by publisher or folder. A holder not read now is decided with
// errTrustNotRead: neither admitted nor refused.
func (d *applicationDirectory) nameHolderDecides(ctx context.Context, program, name string, held *oasetup.HeldApplicationManifest) (decided bool, err error) {
	if ourName(name) || !integrationFolderName(name) {
		return false, nil
	}
	if inNameMachineFolder(program, name) {
		return placementDecides(program, name)
	}
	holder, holds, err := d.nameHolderOf(ctx, name)
	if err != nil {
		slog.Warn("applications: the holder of an integration's name could not be read now; nothing changes until it is", "program", program, "app", name, "cause", err)
		return true, fmt.Errorf("holder of %s %w: %v", name, oasetup.ErrTrustNotRead, err)
	}
	if !holds {
		return false, nil
	}
	return true, holderDecides(ctx, program, name, held, holder)
}

// storedNameHolderDecides is nameHolderDecides for a stored registration f
// of name whose image is held again: f is the name's holder, and the image
// there now must be the folder's own or of f's publisher.
func storedNameHolderDecides(ctx context.Context, held *oasetup.HeldApplicationManifest, f applicationV3ManifestFile, name string) (decided bool, err error) {
	if ourName(name) || !integrationFolderName(name) {
		return false, nil
	}
	if inNameMachineFolder(f.Source.Program, name) {
		return placementDecides(f.Source.Program, name)
	}
	holder, holds := fileNameHolder(f, name)
	if !holds {
		return false, nil
	}
	return true, holderDecides(ctx, f.Source.Program, name, held, holder)
}

// enrolledNameHolderDecides is nameHolderDecides for an agent's enrollment:
// the enrollment mark names the publisher that holds name, and the enrolled
// image must be the folder's own or of that publisher. A trusted mark and
// image compare their publisher subjects.
func enrolledNameHolderDecides(image applicationAgentImage, mark selfMark, name string) (decided bool, err error) {
	if ourName(name) || !integrationFolderName(name) {
		return false, nil
	}
	if inNameMachineFolder(image.Program, name) {
		return placementDecides(image.Program, name)
	}
	if !mark.Trusted || mark.Publisher == "" {
		if machineFolderName(name) {
			slog.Warn("applications: a program outside its machine integration folder claimed that folder's name; it is refused", "program", image.Program, "app", name)
			return true, errProtectedNameUntrusted
		}
		return false, nil
	}
	// A signature whose revocation could not be answered names its signer
	// when read without revocation; only a chain that cannot be built stays
	// unread, so it never reads as another maker or as not enrolled.
	if image.publisherNotRead && image.revocationNotRead && image.unreadSubject != "" {
		if image.unreadSubject == mark.Publisher {
			return true, nil
		}
		slog.Warn("applications: an enrolled helper whose revocation could not be read is signed by another publisher; it binds nothing", "program", image.Program, "app", name,
			"publisher", image.unreadSubject, "holder_publisher", mark.Publisher)
		return true, errNameOtherPublisher
	}
	if image.publisherNotRead {
		slog.Warn("applications: the publisher of an enrolled helper claiming an integration's name could not be read now; nothing changes until it is", "program", image.Program, "app", name)
		return true, fmt.Errorf("publisher of %s %w", image.Program, oasetup.ErrTrustNotRead)
	}
	if !image.Publisher.Trusted || image.Publisher.Subject != mark.Publisher {

		slog.Warn("applications: an enrolled helper of another publisher claimed an integration's name; it binds nothing", "program", image.Program, "app", name,
			"publisher", image.Publisher.Subject, "holder_publisher", mark.Publisher)
		return true, errNameOtherPublisher
	}
	return true, nil
}

// accountCopyCounts reports nil when an account copy of name takes part in
// the copy rule against machine, the machine copy: one of our names needs
// this runtime's authority, another maker's name the machine copy's
// publisher. An unsigned copy of another maker's name never counts.
func accountCopyCounts(ctx context.Context, name string, held *oasetup.HeldApplicationManifest, machine oasetup.PublisherHolder) error {
	if ourName(name) {
		return integrationCopyTrusted(ctx, held)
	}
	return holderDecides(ctx, applicationV3HeldProgram(held), name, held, machine)
}

// holderOfSamePublisher reports whether to, an account image of another
// maker's name held as held, may take the rules of the name's rights
// holder: nobody holds the name, to holds it, or the holder is of to's
// trusted publisher. A holder of another publisher, an unsigned holder, a
// holder whose file is gone and an image without a publisher answer false;
// the image then registers through the person's question. err is a holder
// not read now.
func (d *applicationDirectory) holderOfSamePublisher(ctx context.Context, name string, to rights.Subject, held *oasetup.HeldApplicationManifest) (bool, error) {
	if d.nameHolder == nil {
		return true, nil
	}
	holder, holds, err := d.nameHolder(ctx, name, to.Account)
	if err != nil {
		return false, err
	}
	if !holds || holder.Account == to.Account && identity.SameSubjectProgram(holder.Program, to.Program) {
		return true, nil
	}
	if holder.Account != to.Account {
		return false, nil
	}
	mine, signed := codePublisher(held.Code, held.Proof)
	if !signed {
		return false, nil
	}
	if p, ok := identity.ParsePublisherSubject(holder.Program); ok {
		return p.Maker() == mine.WithoutPlace(), nil
	}
	code, proof, err := verifyNameImage(ctx, holder.Program)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	theirs, ok := codePublisher(code, proof)
	if !ok && oasetup.VerdictNotRead(code) {
		return false, errors.New(code.Status)
	}
	return ok && theirs == mine, nil
}
