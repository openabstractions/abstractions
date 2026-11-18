//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"golang.org/x/sys/unix"
)

// heldApplicationManifest on Linux is a held program image: an open
// descriptor of a regular file in any folder, with the standing its detached
// signature <program>.p7s gives it. Linux images carry no embedded manifest:
// Bytes holds <program>.OA_APPLICATION_MANIFEST.json and Panel holds
// <program>.OA_PANEL_MANIFEST.json, each read beside the program.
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
	// beside holds the documents read beside the program, kept open with the
	// image so Recheck sees a change to any of them.
	beside []besideDocument
}

// besideDocument is one document held open beside a Linux program.
type besideDocument struct {
	file  *os.File
	path  string
	stamp unix.Stat_t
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
	for _, d := range h.beside {
		err = errors.Join(err, d.file.Close())
	}
	h.beside = nil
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
	for _, d := range h.beside {
		var m unix.Stat_t
		if err := unix.Fstat(int(d.file.Fd()), &m); err != nil {
			return err
		}
		if !sameStat(m, d.stamp) {
			return fmt.Errorf("application manifest: held document %s changed", d.path)
		}
	}
	return nil
}

func sameStat(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim &&
		a.Mode == b.Mode && a.Uid == b.Uid
}

// applicationManifestBeside and panelManifestBeside are the leaves a Linux
// program's documents add to the program's path: the macOS sealed
// resources' names.
const (
	applicationManifestBeside = ".OA_APPLICATION_MANIFEST.json"
	panelManifestBeside       = ".OA_PANEL_MANIFEST.json"
)

// openSignedApplicationManifest holds a Linux program image
// (openHeldApplicationImage) and reads its application manifest and Panel
// manifest beside it (readBesideDocument). The image's SHA-256 and size are
// its pin.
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
	if h.Bytes, err = h.readBesideDocument(ctx, applicationManifestBeside, applicationManifestMaxBytes); err != nil {
		return nil, err
	}
	if h.Panel, err = h.readBesideDocument(ctx, panelManifestBeside, manifest.MaxPanelManifestBytes); err != nil {
		return nil, err
	}
	return h, nil
}

// readBesideDocument reads <program><leaf>: opened without following links,
// a regular file of at most limit bytes, read through the descriptor the
// hold keeps open with the image. A signed image's document counts only when
// its own .p7s verifies by the image's certificate. A linked or unsigned
// document of a signed image declares nothing (nil data), with one log line.
// An unsigned image's document is read as it is; the registration pins its
// bytes. A document under a folder another account may change declares
// nothing, with one log line; one whose folder chain does not read answers
// errFolderChainUnread.
func (h *heldApplicationManifest) readBesideDocument(ctx context.Context, leaf string, limit int64) ([]byte, error) {
	path := h.program + leaf
	file, stamp, err := openHeldRegularFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("application manifest %s declares nothing: %v", path, err)
		}
		return nil, h.Recheck(ctx)
	}
	if err := privatedir.CheckHeldChain(file, path); err != nil {
		_ = file.Close()
		if unread := chainUnread(err); unread != nil {
			return nil, unread
		}
		log.Printf("application manifest %s declares nothing: %v", path, err)
		return nil, h.Recheck(ctx)
	}
	h.mu.Lock()
	h.beside = append(h.beside, besideDocument{file: file, path: path, stamp: stamp})
	h.mu.Unlock()
	if stamp.Size > limit {
		if limit == manifest.MaxPanelManifestBytes {
			log.Printf("application manifest %s declares nothing: it is larger than %d bytes", path, limit)
			return nil, h.Recheck(ctx)
		}
		return nil, fmt.Errorf("application manifest: %s is larger than %d bytes", path, limit)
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
			return nil, nil
		}
	}
	return data, nil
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
