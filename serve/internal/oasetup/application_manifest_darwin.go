//go:build darwin && cgo

package oasetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

const applicationManifestSealedResource = "Resources/OA_APPLICATION_MANIFEST.json"

// The evidence authenticates captured bytes and native generations. Open file
// identities retain the locator association used for registration and launch.
type HeldApplicationManifest struct {
	Bytes         []byte
	Panel         []byte
	Code          identity.Code
	Proof         identity.Proof
	Signed        bool
	ImageSHA256   string
	ImageSize     int64
	Pinned        bool
	Mu            sync.Mutex
	bundle, Image fileid.Handle
	sealed        *identity.SealedResourceEvidence
	Program, Key  string
	// File holds an image read only for its trust, with no sealed manifest.
	File *os.File
	// Stamp is the held installed host file's status at its hold; Recheck
	// compares the held descriptor with it and opens no path.
	Stamp *syscall.Stat_t
}

func (h *HeldApplicationManifest) Close() error {
	if h == nil {
		return nil
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.File != nil {
		f := h.File
		h.File = nil
		return f.Close()
	}
	if h.sealed == nil {
		return nil
	}
	err := errors.Join(h.sealed.Close(), h.Image.Close(), h.bundle.Close())
	h.sealed = nil
	return err
}

func (h *HeldApplicationManifest) Recheck(ctx context.Context) error {
	if h == nil {
		return errors.New("application manifest: file hold closed")
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.sealed == nil && h.Stamp != nil && h.File != nil {
		var now syscall.Stat_t
		if err := syscall.Fstat(int(h.File.Fd()), &now); err != nil {
			return err
		}
		if now.Dev != h.Stamp.Dev || now.Ino != h.Stamp.Ino || now.Size != h.Stamp.Size || now.Ctimespec != h.Stamp.Ctimespec || now.Nlink != 1 {
			return errors.New("application manifest: held host file changed")
		}
		return nil
	}
	if h.sealed == nil {
		return errors.New("application manifest: file hold closed")
	}
	for _, held := range []fileid.Handle{h.bundle, h.Image} {
		if _, err := held.File().Stat(); err != nil {
			return err
		}
		named, err := fileid.Open(ctx, fileid.Self, held.FileID().Path(), fileid.Options{Links: fileid.RefuseLinks})
		if err != nil {
			return err
		}
		same := named.FileID().Equal(held.FileID())
		closeErr := named.Close()
		if !same {
			return errors.New("application manifest: locator no longer names held object")
		}
		if closeErr != nil {
			return closeErr
		}
	}
	// Active mapped-image generation is separately checked through the retained
	// started-process binding before every protected operation.
	return nil
}

func OpenSignedApplicationManifest(ctx context.Context, peer fileid.Peer, program string) (_ *HeldApplicationManifest, err error) {
	image, err := fileid.Open(ctx, peer, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	h := &HeldApplicationManifest{Image: image, Program: image.FileID().Path(), Key: image.FileID().Key()}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Image.Close(), h.bundle.Close())
			if h.sealed != nil {
				err = errors.Join(err, h.sealed.Close())
			}
		}
	}()
	macos := filepath.Dir(h.Program)
	contents := filepath.Dir(macos)
	if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" {
		return nil, errors.New("application manifest: native bundle main executable required")
	}
	h.bundle, err = fileid.Open(ctx, peer, filepath.Dir(contents), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	h.sealed, h.Code, h.Proof, err = identity.VerifySealedResource(ctx, h.bundle, h.Image, applicationManifestSealedResource, ApplicationManifestMaxBytes)
	if err != nil {
		return nil, err
	}
	if !h.Code.Trusted || h.Proof != identity.ProofBound {
		return nil, errors.New("application manifest: program signature not trusted")
	}
	h.Signed = true
	h.Bytes, err = h.sealed.Bytes()
	if err != nil {
		return nil, err
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

// ApplicationHeldPin is the held image's SHA-256 and size, read through the
// held file between two Rechecks.
func ApplicationHeldPin(ctx context.Context, h *HeldApplicationManifest) (string, int64, error) {
	if h == nil {
		return "", 0, errors.New("application manifest: file hold closed")
	}
	if h.ImageSHA256 != "" {
		return h.ImageSHA256, h.ImageSize, nil
	}
	if err := h.Recheck(ctx); err != nil {
		return "", 0, err
	}
	h.Mu.Lock()
	file := h.File
	if file == nil && h.sealed != nil {
		file = h.Image.File()
	}
	h.Mu.Unlock()
	if file == nil {
		return "", 0, errors.New("application manifest: file hold closed")
	}
	st, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(file, 0, st.Size())); err != nil {
		return "", 0, err
	}
	if err := h.Recheck(ctx); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), st.Size(), nil
}

// OpenHeldApplicationImage holds a program image for PROGRAM review. macOS
// reviews bundles through their sealed resource, so an image read is
// unsupported here.
func OpenHeldApplicationImage(context.Context, fileid.Peer, string) (*HeldApplicationManifest, error) {
	return nil, ErrApplicationManifestUnsupported
}
