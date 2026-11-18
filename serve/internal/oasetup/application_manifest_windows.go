//go:build windows

package oasetup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// ApplicationImagePublisher is the verdict on a held application image: its
// path's Authenticode verification, as the held file names it. Tests that
// inject a signer for the held image replace it.
var ApplicationImagePublisher = func(_ *os.File, program string) (identity.Code, identity.Proof, string, error) {
	return identity.VerifyFilePublisher(program, nil)
}

// HeldApplicationManifest owns the file until the runtime has completed its
// later exact-process activation check. Parsing Bytes grants no authority.
// The caller must Close on every failure and after the activation owner has
// finished with this hold, and Recheck before that owner starts the program.
type HeldApplicationManifest struct {
	Bytes []byte
	// Panel is the image's Panel manifest, OA_PANEL_MANIFEST, read in the
	// same pass as Bytes; nil when the image declares none.
	Panel        []byte
	Code         identity.Code
	Proof        identity.Proof
	PublisherKey string
	// Signed is a trusted Authenticode signature bound to this held image. An
	// unsigned or untrusted image carries its pin instead: the SHA-256 and size
	// of these held bytes. Pinned is set only after a registration compared
	// that pin with the one the person kept.
	Signed       bool
	ImageSHA256  string
	ImageSize    int64
	Pinned       bool
	File         *os.File
	Program, Key string
	Stamp        windows.ByHandleFileInformation
	// pkg is the installed package image this hold came from; its folder
	// holds replace the path recheck, which a standard account cannot walk.
	Pkg PackageImage
	// Shared is set once the hold lets another program rename or delete the
	// file after the image's checks; holdStrictly clears it.
	Shared bool
	// ownedShared is set when the hold shares deletion from its open
	// because only machine owners can change its folders. It keeps sharing
	// through every start.
	OwnedShared bool
}

func (h *HeldApplicationManifest) Close() error {
	if h == nil || h.File == nil {
		return nil
	}
	f, pkg := h.File, h.Pkg
	h.File, h.Pkg = nil, nil
	err := f.Close()
	if pkg != nil {
		err = errors.Join(err, pkg.Close())
	}
	return err
}

func (h *HeldApplicationManifest) Recheck(ctx context.Context) error {
	if h == nil || h.File == nil {
		return errors.New("application manifest: file hold closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var now windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(h.File.Fd()), &now); err != nil {
		return err
	}
	if now != h.Stamp { // Access time is excluded below: reading may advance it.
		now.LastAccessTime = h.Stamp.LastAccessTime
		if now != h.Stamp {
			return ErrHeldProgramChanged
		}
	}
	key, err := fileid.FileKeyOf(h.File)
	if err != nil {
		return err
	}
	if key != h.Key {
		return fmt.Errorf("%w: another file identity", ErrHeldProgramChanged)
	}
	if h.Pkg != nil {
		return h.Pkg.Check(ctx)
	}
	named, err := fileid.Open(ctx, fileid.Self, h.Program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer named.Close()
	if named.FileID().Key() != h.Key {
		return ErrHeldProgramReplaced
	}
	return nil
}

// OpenSignedApplicationManifest composes the existing fileid locality/link
// admission, serve's FILE_SHARE_READ-only hold pattern and native verification.
// A trusted signature sets Signed. An unsigned image, or one whose signature
// Windows refuses, is returned with Signed false and its held SHA-256 and size;
// the registration owner decides what such an image may do.
// The ordinary local namespace is revalidated after the final hold. On Windows
// this non-delete-shared file also blocks renaming its ordinary ancestors; the
// native counterexample tests retain that property. Reparse paths are refused.
// Where the program and every folder above it can be changed or added to by
// machine owners alone, the hold shares deletion instead (shareHeldImageDeletion):
// there no other account can put a file at the name, so the path still names
// the held object for every caller this check protects against.
// Consequently the verifier's path and this reader's handle name the same object
// throughout verification. The verifier uses its ordinary cached/offline policy;
// this call requests no revocation network access and never executes the PE.
func OpenSignedApplicationManifest(ctx context.Context, peer fileid.Peer, program string) (_ *HeldApplicationManifest, err error) {
	h, err := OpenHeldApplicationImage(ctx, peer, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	program = h.Program

	size := int64(uint64(h.Stamp.FileSizeHigh)<<32 | uint64(h.Stamp.FileSizeLow))
	if size <= 0 {
		return nil, errApplicationManifestResource
	}
	// Read twice across actual signature verification. Byte equality supplements
	// native write exclusion and the stable file/namespace evidence.
	before, readErr := ReadApplicationManifestResource(h.File, size)
	panelBefore, panelErr := ReadApplicationPanelResource(h.File, size)
	h.Code, h.Proof, h.PublisherKey, err = ApplicationImagePublisher(h.File, program)
	if err != nil {
		return nil, err
	}
	h.Code, h.Proof = PublisherVerdict(h.Code, h.Proof)
	h.Signed = HeldSigned(h)
	if !h.Signed {
		if !ApplicationImageUnsigned(h.Code, h.Proof) {
			if VerdictNotRead(h.Code) {
				return nil, fmt.Errorf("application manifest: program signature %w: %s", ErrTrustNotRead, h.Code.Status)
			}
			return nil, errors.New("application manifest: program signature unavailable")
		}

		if h.ImageSHA256, err = RegistryHeldImageSHA256(ctx, h); err != nil {
			return nil, err
		}
		h.ImageSize = size
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, readErr
	}
	if panelErr != nil {
		return nil, panelErr
	}
	after, err := ReadApplicationManifestResource(h.File, size)
	if err != nil {
		return nil, err
	}
	panelAfter, err := ReadApplicationPanelResource(h.File, size)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(before, after) || !bytes.Equal(panelBefore, panelAfter) {
		return nil, errors.New("application manifest: resource changed during verification")
	}
	h.Panel = panelAfter
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	h.Bytes = after
	h.ShareDeletion()
	return h, nil
}

func OpenHeldApplicationImage(ctx context.Context, peer fileid.Peer, program string) (_ *HeldApplicationManifest, err error) {
	admitted, err := fileid.Open(ctx, peer, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	defer admitted.Close()
	if admitted.FileID().IsDir() {
		return nil, errors.New("application manifest: program is a directory")
	}
	program = admitted.FileID().Path()
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return nil, err
	}
	fd, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, err
	}
	h := &HeldApplicationManifest{File: os.NewFile(uintptr(fd), program), Program: program}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if err = windows.GetFileInformationByHandle(fd, &h.Stamp); err != nil {
		return nil, err
	}
	if h.Stamp.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, errors.New("application manifest: program is not an ordinary regular file")
	}
	h.Key, err = fileid.FileKeyOf(h.File)
	if err != nil {
		return nil, err
	}
	if h.Key != admitted.FileID().Key() {
		return nil, errors.New("application manifest: program replaced during open")
	}
	if shared := ShareHeldImageDeletion(h.File, program, h.Key); shared != nil {
		strict := h.File
		h.File, h.OwnedShared = shared, true
		if err = strict.Close(); err != nil {
			return nil, err
		}
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

// ApplicationHeldPin is the held image's SHA-256 and size, read from this
// same write-excluding hold when the reader did not already record them.
func ApplicationHeldPin(ctx context.Context, h *HeldApplicationManifest) (string, int64, error) {
	if h == nil || h.File == nil {
		return "", 0, errors.New("application manifest: file hold closed")
	}
	if h.ImageSHA256 != "" {
		return h.ImageSHA256, h.ImageSize, nil
	}
	digest, err := RegistryHeldImageSHA256(ctx, h)
	if err != nil {
		return "", 0, err
	}
	return digest, int64(uint64(h.Stamp.FileSizeHigh)<<32 | uint64(h.Stamp.FileSizeLow)), nil
}
