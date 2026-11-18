package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A held file whose plain copy has no place in one of the runtime's stores
// gets one in the runtime's own folder of held names: a hard link at
// <root>/<the hex of its digest>/<its file name>. The store
// "oa-models" names that folder in a provider's store list, and the link's
// path below the folder is the object a recipe names. A link is never a
// copy: where the operating system cannot link the file into the folder,
// as across volumes, the file has no place. Each link is recorded as
// another name of its plain file, so packing, cleanup and the person's
// removal take it with the file.

// heldPlaceStore is the store a held name's recipe object names.
const heldPlaceStore = packageStoreName

// heldPlaceModelExts are the file name extensions a held name keeps: the
// model formats the provider's store reader lists.
var heldPlaceModelExts = []string{".gguf", ".safetensors", ".sft", ".pth", ".onnx", ".pt", ".ckpt"}

// heldNameRecorder records a file's other name with its plain file
// (modelpack Catalogue.RecordName).
type heldNameRecorder interface {
	RecordName(path string) ([]string, error)
}

// heldPlaces is the runtime's folder of held names.
type heldPlaces struct {
	// root is the folder, inside the runtime's own folder on the volume
	// where Download keeps its results.
	root string
	// names records each link it makes; nil records none.
	names heldNameRecorder
	logf  func(format string, args ...any)
	// link makes a hard link; nil is the operating system's.
	link func(oldname, newname string) error
}

func (h heldPlaces) log(format string, args ...any) {
	if h.logf != nil {
		h.logf(format, args...)
	}
}

// place gives the plain file at plain, which holds digest, a name in the
// folder and answers the store and the object a recipe names for it. name
// is the file name the offer gives the file; a name of the same file
// already in the digest's folder is kept, whatever the offer spells. ok is
// false, with one log line, when the file has no place there. Each step
// inside the folder goes through the folder opened as a root, so a link
// or junction put in its way leads nowhere outside it.
func (h heldPlaces) place(digest, plain, name string) (store, object string, ok bool) {
	key := heldPlaceKey(digest)
	if key == "" || h.root == "" || !filepath.IsAbs(h.root) || !filepath.IsAbs(plain) {
		h.log("held files: %s has no place: its digest, its file or the folder is out of bounds", digest)
		return "", "", false
	}
	st, err := os.Lstat(plain)
	if err != nil || !st.Mode().IsRegular() {
		h.log("held files: %s has no place: its plain file is not a regular file", digest)
		return "", "", false
	}
	base := heldPlaceName(name, key[:16], plain)
	if base == "" {
		h.log("held files: %s has no place: its file is no model file", digest)
		return "", "", false
	}
	root, err := heldPlaceRoot(h.root)
	if err != nil {
		h.log("held files: %s has no place: %v", digest, err)
		return "", "", false
	}
	defer root.Close()
	if err := heldPlaceFolder(root, key); err != nil {
		h.log("held files: %s has no place: %v", digest, err)
		return "", "", false
	}
	if existing := heldPlaceExisting(root, h.root, key, plain); existing != "" {
		return heldPlaceStore, key + "/" + existing, true
	}
	object = key + "/" + base
	if cur, err := root.Lstat(filepath.FromSlash(object)); err == nil {
		// A name of the folder's own that leads elsewhere is replaced; a
		// link or junction is removed itself and never followed. The last
		// name of a file is never removed.
		h.removeName(root, filepath.FromSlash(object), cur)
		if _, err := root.Lstat(filepath.FromSlash(object)); err == nil {
			h.log("held files: %s has no place: the name there stays", digest)
			return "", "", false
		}
	}
	link := h.link
	if link == nil {
		link = os.Link
	}
	target := filepath.Join(h.root, key, base)
	if err := link(plain, target); err != nil {
		h.log("held files: %s has no place: the file cannot be linked into the held folder: %v", digest, err)
		return "", "", false
	}
	// The name is read back through the root: a folder swapped for a
	// junction between the check and the link leaves no name inside it.
	if heldPlaceExisting(root, h.root, key, plain) != base {
		h.log("held files: %s has no place: its link %s is not in the held folder", digest, target)
		return "", "", false
	}
	if h.names != nil {
		if _, err := h.names.RecordName(target); err != nil {
			h.log("held files: the name %s of %s is not recorded: %v", object, digest, err)
		}
	}
	return heldPlaceStore, object, true
}

// heldPlaceRoot opens the held folder as a root, making it first; a folder
// that is a link or a junction is refused.
func heldPlaceRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, fmt.Errorf("%s is no plain folder", dir)
	}
	return os.OpenRoot(dir)
}

// heldPlaceFolder makes the digest folder key inside root, refusing it when
// it is a link or a junction.
func heldPlaceFolder(root *os.Root, key string) error {
	if err := root.Mkdir(key, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := root.Lstat(key)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%s is no plain folder", key)
	}
	return nil
}

// heldPlaceExisting is the name in root's digest folder key, whose folder
// is dir, that is plain itself, or empty.
func heldPlaceExisting(root *os.Root, dir, key, plain string) string {
	names, err := heldPlaceList(root, key)
	if err != nil {
		return ""
	}
	for _, n := range names {
		if !n.Type().IsRegular() {
			continue
		}
		info, err := root.Lstat(filepath.Join(key, n.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if same, err := identity.SameFile(filepath.Join(dir, key, n.Name()), plain); err == nil && same {
			return n.Name()
		}
	}
	return ""
}

// heldPlaceName is the name a held file takes: the offer's base name when it
// is a safe model file name, else short plus the extension the file's
// header shows, and empty when the header shows no model file.
func heldPlaceName(name, short, plain string) string {
	if heldPlaceSafeName(name) {
		return name
	}
	switch heldPlaceHeader(plain) {
	case "gguf":
		return short + ".gguf"
	case "safetensors":
		return short + ".safetensors"
	}
	return ""
}

// heldPlaceSafeName reports a plain file name with a model extension: no
// separator, drive or stream mark, control character or trailing dot or
// space, and no name Windows reserves for a device.
func heldPlaceSafeName(name string) bool {
	if name == "" || len(name) > 200 || name == "." || name == ".." || strings.ContainsAny(name, `/\:*?"<>|`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.HasPrefix(name, " ") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !slices.Contains(heldPlaceModelExts, ext) || len(name) == len(ext) {
		return false
	}
	stem := strings.ToUpper(strings.TrimRight(strings.SplitN(name, ".", 2)[0], " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
		return false
	}
	return true
}

// heldPlaceHeader is the model format a regular file's first bytes show:
// gguf, safetensors, or empty.
func heldPlaceHeader(path string) string {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var head [9]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return ""
	}
	if string(head[:4]) == "GGUF" {
		return "gguf"
	}
	if n := binary.LittleEndian.Uint64(head[:8]); n >= 2 && n <= maxSafetensorsHeader && head[8] == '{' {
		return "safetensors"
	}
	return ""
}

// sweep removes every held name whose digest folder keep does not name: the
// names of recipes that left, and a link a pass made before it stopped. It
// works inside the folder alone, through the folder opened as a root: an
// entry that is a link or a junction is removed itself and never followed,
// and a folder inside a digest folder is left as it is. A file whose held
// name is its last name stays, with one log line: a pass never removes the
// last name of a file.
func (h heldPlaces) sweep(keep map[string]bool) {
	if h.root == "" || !filepath.IsAbs(h.root) {
		return
	}
	st, err := os.Lstat(h.root)
	if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	root, err := os.OpenRoot(h.root)
	if err != nil {
		h.log("held files: the held folder could not be opened: %v", err)
		return
	}
	defer root.Close()
	entries, err := heldPlaceList(root, ".")
	if err != nil {
		h.log("held files: the held folder could not be read: %v", err)
		return
	}
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		info, err := root.Lstat(e.Name())
		if err != nil {
			continue
		}
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			h.removeName(root, e.Name(), info)
			continue
		}
		names, err := heldPlaceList(root, e.Name())
		if err != nil {
			continue
		}
		for _, n := range names {
			child := filepath.Join(e.Name(), n.Name())
			ci, err := root.Lstat(child)
			if err != nil || (ci.IsDir() && ci.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0) {
				continue
			}
			h.removeName(root, child, ci)
		}
		//unchecked: a folder that still holds an entry stays until a later sweep
		_ = root.Remove(e.Name())
	}
}

// removeName removes name, inside root, whose own information is info: a
// link or junction itself, or a regular file's name while the file has
// another name.
func (h heldPlaces) removeName(root *os.Root, name string, info os.FileInfo) {
	if info.Mode().IsRegular() {
		id, err := fileid.Resolve(context.Background(), fileid.Self, filepath.Join(h.root, name), fileid.Options{})
		if err != nil || id.Links() < 2 {
			if _, said := heldLastNameLogged.LoadOrStore(filepath.Join(h.root, name), true); !said {
				h.log("held files: %s stays: it is the last name of its file", filepath.ToSlash(name))
			}
			return
		}
	}
	if err := root.Remove(name); err != nil {
		h.log("held files: %s could not be removed: %v", filepath.ToSlash(name), err)
	}
}

// heldLastNameLogged keeps one log line per held name kept as the last
// name of its file.
var heldLastNameLogged sync.Map

// heldPlaceList lists the folder dir inside root.
func heldPlaceList(root *os.Root, dir string) ([]os.DirEntry, error) {
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// heldPlaceKey is the digest folder of digest's held name: its whole hex.
func heldPlaceKey(digest string) string {
	hex, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || !packageContentDigest.MatchString(hex) {
		return ""
	}
	return hex
}
