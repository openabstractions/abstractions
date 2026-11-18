//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/unix"
)

// heldApplicationManifest on Linux is a held program image: an open
// descriptor of a regular file in any folder, with the standing its detached
// signature <program>.p7s gives it. Linux images carry no embedded manifest;
// Bytes holds <program>.OA_APPLICATION_MANIFEST.json and Panel stays empty.
type heldApplicationManifest struct {
	Bytes       []byte
	Panel       []byte
	Code        identity.Code
	Proof       identity.Proof
	Signed      bool
	ImageSHA256 string
	ImageSize   int64
	Pinned      bool
	mu          sync.Mutex
	file        *os.File
	program     string
	key         string
	stamp       unix.Stat_t
	// leaf is the DER of the certificate whose signature stands, nil for an
	// unsigned image.
	leaf []byte
	// manifest is the held <program>.OA_APPLICATION_MANIFEST.json, nil when
	// the program declares nothing.
	manifest      *os.File
	manifestPath  string
	manifestStamp unix.Stat_t
}

func (h *heldApplicationManifest) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file == nil {
		return nil
	}
	err := h.file.Close()
	h.file = nil
	if h.manifest != nil {
		err = errors.Join(err, h.manifest.Close())
		h.manifest = nil
	}
	return err
}

// Recheck reports a held image or manifest whose identity or metadata
// changed since it was opened.
func (h *heldApplicationManifest) Recheck(ctx context.Context) error {
	if h == nil {
		return errors.New("application manifest: file hold closed")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file == nil {
		return errors.New("application manifest: file hold closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var now unix.Stat_t
	if err := unix.Fstat(int(h.file.Fd()), &now); err != nil {
		return err
	}
	if !sameStat(now, h.stamp) {
		return errors.New("application manifest: held file metadata changed")
	}
	if h.manifest != nil {
		var m unix.Stat_t
		if err := unix.Fstat(int(h.manifest.Fd()), &m); err != nil {
			return err
		}
		if !sameStat(m, h.manifestStamp) {
			return errors.New("application manifest: held manifest metadata changed")
		}
	}
	return nil
}

func sameStat(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim &&
		a.Mode == b.Mode && a.Uid == b.Uid
}

// applicationManifestBeside is the leaf a Linux program's manifest file adds
// to the program's path: the macOS sealed resource's name.
const applicationManifestBeside = ".OA_APPLICATION_MANIFEST.json"

// openSignedApplicationManifest holds a Linux program image
// (openHeldApplicationImage) and reads its manifest from
// <program>.OA_APPLICATION_MANIFEST.json: opened without following links, a
// regular file read through the descriptor it keeps open with the image. A
// signed image's manifest counts only when its own .p7s carries the image's
// certificate. A missing, linked or unsigned manifest of a signed image
// declares nothing, with one log line. The image's SHA-256 and size are its
// pin.
func openSignedApplicationManifest(ctx context.Context, peer fileid.Peer, program string) (_ *heldApplicationManifest, err error) {
	h, err := openHeldApplicationImage(ctx, peer, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if h.ImageSHA256, h.ImageSize, err = applicationHeldPin(ctx, h); err != nil {
		return nil, err
	}
	path := h.program + applicationManifestBeside
	file, stamp, err := openHeldRegularFile(path)
	if err != nil {
		log.Printf("application manifest %s declares nothing: %v", path, err)
		return h, h.Recheck(ctx)
	}
	h.mu.Lock()
	h.manifest, h.manifestStamp, h.manifestPath = file, stamp, path
	h.mu.Unlock()
	if stamp.Size > applicationManifestMaxBytes {
		return nil, fmt.Errorf("application manifest: %s is larger than %d bytes", path, applicationManifestMaxBytes)
	}
	data, err := io.ReadAll(io.NewSectionReader(file, 0, stamp.Size))
	if err != nil {
		return nil, err
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	if h.Signed {
		sig, sigErr := readDetachedSignature(path + identity.DetachedSignatureSuffix)
		if sigErr != nil || !identity.DetachedSignedBy(data, sig, h.leaf) {
			log.Printf("application manifest %s declares nothing: it is not signed by its program's certificate (%v)", path, sigErr)
			return h, nil
		}
	}
	h.Bytes = data
	return h, nil
}

// openHeldRegularFile opens path without following a link and admits it when
// it is a regular file.
func openHeldRegularFile(path string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, st, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		file.Close()
		return nil, st, errors.Join(errors.New("not a regular file"), err)
	}
	return file, st, nil
}

// readDetachedSignature reads the regular file at path, opened without
// following a link, at most identity.MaxDetachedSignatureBytes.
func readDetachedSignature(path string) ([]byte, error) {
	file, st, err := openHeldRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if st.Size > identity.MaxDetachedSignatureBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, identity.MaxDetachedSignatureBytes)
	}
	return io.ReadAll(io.NewSectionReader(file, 0, st.Size))
}

// applicationHeldPin is the held image's SHA-256 and size, read through the
// held descriptor between two Rechecks.
func applicationHeldPin(ctx context.Context, h *heldApplicationManifest) (string, int64, error) {
	if h == nil {
		return "", 0, errors.New("application manifest: file hold closed")
	}
	if h.ImageSHA256 != "" {
		return h.ImageSHA256, h.ImageSize, nil
	}
	if err := h.Recheck(ctx); err != nil {
		return "", 0, err
	}
	h.mu.Lock()
	file, size := h.file, h.stamp.Size
	h.mu.Unlock()
	if file == nil {
		return "", 0, errors.New("application manifest: file hold closed")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(file, 0, size)); err != nil {
		return "", 0, err
	}
	if err := h.Recheck(ctx); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

// openHeldApplicationImage holds program without following links, takes its
// FileKey from the held descriptor, and reads its standing from its detached
// signature through that descriptor (identity.DetachedCode). An image
// without a standing signature is held unsigned.
func openHeldApplicationImage(ctx context.Context, peer fileid.Peer, program string) (_ *heldApplicationManifest, err error) {
	admitted, err := fileid.Open(ctx, peer, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	defer admitted.Close()
	if admitted.FileID().IsDir() {
		return nil, errors.New("application manifest: program is a directory")
	}
	program = filepath.Clean(admitted.FileID().Path())
	fd, err := unix.Open(program, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	h := &heldApplicationManifest{file: os.NewFile(uintptr(fd), program), program: program,
		Code: identity.Code{}, Proof: identity.ProofUnsigned}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if err = unix.Fstat(fd, &h.stamp); err != nil {
		return nil, err
	}
	if h.stamp.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, errors.New("application manifest: program is not an ordinary regular file")
	}
	if h.key, err = fileid.FileKeyOf(h.file); err != nil {
		return nil, err
	}
	if h.key != admitted.FileID().Key() {
		return nil, errors.New("application manifest: program replaced during open")
	}
	h.Code, h.Proof, h.leaf = identity.DetachedCode(h.file, program)
	h.Signed = h.Proof == identity.ProofBound && h.Code.Trusted
	if !h.Signed {
		h.Code, h.Proof, h.leaf = identity.Code{Status: h.Code.Status}, identity.ProofUnsigned, nil
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	return h, nil
}
