// Package userpackage installs, updates and removes an app's OpenAbstractions
// package in the person's own integrations folder, the integrations folder of
// layout.AccountInstallRoot, as the person, with no question. Setup's
// package installer and `openabstractions applications install` and
// `uninstall` call it.
//
// A package folder holds one helper: <helper>, <helper>.p7s and its two
// documents, <helper>.OA_APPLICATION_MANIFEST.json and
// <helper>.OA_PANEL_MANIFEST.json, each with its .p7s. On macOS it holds
// the signed app bundle <helper>.app, whose documents are sealed resources. Install copies them
// into a staging folder beside the integrations folder, writes connect.json,
// and exchanges the staged folder with <helper>/ in one step, so discovery
// sees one change. A running helper keeps the file it opened.
package userpackage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// ErrNoOpenAbstractions refuses an install into an account without
// OpenAbstractions.
var ErrNoOpenAbstractions = errors.New("OpenAbstractions is not installed")

// ErrOlderVersion refuses a package older than the installed one.
var ErrOlderVersion = errors.New("an older version than the installed one")

// documents are the two documents beside a helper, each with its .p7s.
var documents = []string{".OA_APPLICATION_MANIFEST.json", ".OA_PANEL_MANIFEST.json"}

const (
	signatureSuffix = ".p7s"
)

// Tests replace these.
var (
	integrationsFolder = func() string {
		root, err := layout.AccountInstallRoot()
		if err != nil {
			return ""
		}
		return filepath.Join(root, "integrations")
	}
	// coreInstalled reports whether this account has OpenAbstractions.
	coreInstalled = func() bool {
		root, err := layout.AccountInstallRoot()
		if err != nil {
			return false
		}
		for _, candidate := range []string{
			filepath.Join(root, "tools", "openabstractions"),
			// ~/.local/bin, beside the install's ~/.local/lib.
			filepath.Join(root, "..", "..", "bin", "openabstractions"),
		} {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				return true
			}
		}
		return false
	}
)

// Install places the package in folder, whose base name is its helper's file
// name, into the account's integrations folder as its first version, an
// update or a repair at the same version, and returns the installed
// helper's path. version is the package's version, such as 0.9.1, and title
// names it in sentences, such as "OpenAbstractions for <App>".
func Install(folder, version, title string) (string, error) {
	p := struct{ Folder, Version string }{folder, version}
	if title == "" {
		title = "This package"
	}
	if !coreInstalled() {
		return "", fmt.Errorf("%w: %s needs OpenAbstractions %s, which is not installed. Install it, then run this installer again",
			ErrNoOpenAbstractions, title, p.Version)
	}
	root := integrationsFolder()
	if root == "" {
		return "", errors.New("userpackage: this system has no per-user integrations folder")
	}
	if p.Version == "" {
		return "", errors.New("userpackage: the package names no version")
	}
	helper := filepath.Base(filepath.Clean(p.Folder))
	files := packageFiles(helper)
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(p.Folder, name))
		if err != nil || !(info.Mode().IsRegular() || bundled && info.IsDir()) {
			return "", fmt.Errorf("userpackage: %s lacks %s, one of the helper's signed files", p.Folder, name)
		}
	}
	target := filepath.Join(root, helper)
	prior, hadPrior := programfiles.ReadInstallRecord(target)
	if hadPrior && prior.Version != "" && compareVersions(p.Version, prior.Version) < 0 {
		return "", fmt.Errorf("%w: %s is %s, the installed one is %s", ErrOlderVersion, title, p.Version, prior.Version)
	}
	staging, release, err := stagingFolder(root, helper)
	if err != nil {
		return "", err
	}
	defer release()
	stage, err := os.MkdirTemp(staging, helper+"-")
	if err != nil {
		return "", err
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := os.Chmod(stage, 0o755); err != nil {
		return "", err
	}
	for _, name := range files {
		mode := os.FileMode(0o644)
		if name == helper {
			mode = 0o755
		}
		if err := copyEntry(filepath.Join(p.Folder, name), filepath.Join(stage, name), mode); err != nil {
			return "", err
		}
	}
	r := programfiles.InstallRecord{Format: 3, Program: filepath.Join(target, integrations.HelperProgram(hostOS, helper)), Install: prior.Install, Version: p.Version}
	if r.Install == "" {
		r.Install = programfiles.NewInstallID()
	}
	raw, err := programfiles.EncodeInstallRecord(r)
	if err != nil {
		return "", err
	}
	if err := writeSynced(filepath.Join(stage, programfiles.InstallRecordFile), raw, 0o644); err != nil {
		return "", err
	}
	if err := syncFolder(stage); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil {
		if err := programfiles.ExchangeFolder(stage, target); err != nil {
			return "", err
		}
		// stage now holds the old version.
	} else if errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(stage, target); err != nil {
			return "", err
		}
		done = true
	} else {
		return "", err
	}
	_ = syncFolder(root)
	replacePreviewCopy(target, helper)
	return r.Program, nil
}

// previewCopies is the folder where an OpenAbstractions preview kept its own
// copy of each helper; tests replace it.
var previewCopies = func() string {
	config, err := layout.SetupConfig()
	if err != nil {
		return ""
	}
	return filepath.Join(config, "agent-integrations")
}

// replacePreviewCopy gives a preview's copy of helper, when one exists, the
// installed package's exact files: each file beside it first, the program
// last, each through a new file renamed over the name, so a running copy
// keeps the file it opened. A failure leaves that file as it was, with one
// log line.
func replacePreviewCopy(installed, helper string) {
	root := previewCopies()
	if root == "" || bundled {
		return
	}
	copyPath := filepath.Join(root, helper)
	if info, err := os.Lstat(copyPath); err != nil || !info.Mode().IsRegular() {
		return
	}
	files := packageFiles(helper)
	order := append(files[1:], files[0])
	for _, name := range order {
		mode := os.FileMode(0o644)
		if name == helper {
			mode = 0o755
		}
		staged := filepath.Join(root, ".oa-package-"+programfiles.NewInstallID())
		err := copyFile(filepath.Join(installed, name), staged, mode)
		if err == nil {
			err = os.Rename(staged, filepath.Join(root, name))
		}
		if err != nil {
			_ = os.Remove(staged)
			log.Printf("userpackage: the preview copy %s keeps its old %s: %v", copyPath, name, err)
		}
	}
	_ = syncFolder(root)
}

// Uninstall removes helper's folder from the account's integrations folder.
// The app's permissions stay; running helpers finish. A helper that is not
// installed is no error.
func Uninstall(helper string) error {
	if helper == "" || helper != filepath.Base(helper) || helper == "." || helper == ".." {
		return fmt.Errorf("userpackage: %q is not a helper name", helper)
	}
	root := integrationsFolder()
	if root == "" {
		return errors.New("userpackage: this system has no per-user integrations folder")
	}
	target := filepath.Join(root, helper)
	if _, err := os.Lstat(target); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	staging, release, err := stagingFolder(root, helper)
	if err != nil {
		return err
	}
	defer release()
	aside := filepath.Join(staging, helper+"-removed-"+programfiles.NewInstallID())
	if err := os.Rename(target, aside); err != nil {
		return err
	}
	_ = syncFolder(root)
	return os.RemoveAll(aside)
}

// hostOS is the system this program runs on.
var hostOS = runtime.GOOS

// bundled: a package holds the helper's app bundle, as on macOS.
var bundled = runtime.GOOS == "darwin"

// packageFiles are the entries of helper's package folder.
func packageFiles(helper string) []string {
	if bundled {
		return []string{helper + ".app"}
	}
	files := []string{helper, helper + signatureSuffix}
	for _, d := range documents {
		files = append(files, helper+d, helper+d+signatureSuffix)
	}
	return files
}

// stagingFolder is <root>/../staging, private to the account, emptied of
// what an earlier install or removal of helper left, and holds helper's
// staging lock until the caller calls release. Other entries belong to other
// packages' installs, which may be running.
func stagingFolder(root, helper string) (staging string, release func(), err error) {
	staging = filepath.Join(filepath.Dir(root), "staging")
	if err := privatedir.Ensure(staging); err != nil {
		return "", nil, err
	}
	release, err = holdStagingLock(staging, helper)
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		release()
		return "", nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), helper+"-") {
			_ = os.RemoveAll(filepath.Join(staging, e.Name()))
		}
	}
	return staging, release, nil
}

// stagingLockWait, when a test sets it, runs before an install waits for
// helper's staging lock.
var stagingLockWait func()

// copyEntry copies a file with mode, or a folder such as an app bundle with
// its files' own modes. A link inside a folder is copied as the same link.
func copyEntry(from, to string, mode os.FileMode) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyFile(from, to, mode)
	}
	return fs.WalkDir(os.DirFS(from), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		path, dest := filepath.Join(from, filepath.FromSlash(name)), filepath.Join(to, filepath.FromSlash(name))
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(dest, 0o755)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, dest)
		case info.Mode().IsRegular():
			return copyFile(path, dest, info.Mode().Perm())
		}
		return fmt.Errorf("userpackage: %s is neither a file nor a folder", path)
	})
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

func writeSynced(path string, data []byte, mode os.FileMode) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

func syncFolder(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// compareVersions orders two versions such as 0.9.1 and 0.9.1-preview.3:
// numeric parts compare as numbers, and a version with a pre-release part
// sorts below the same version without one.
func compareVersions(a, b string) int {
	an, ap, _ := strings.Cut(strings.TrimPrefix(a, "v"), "-")
	bn, bp, _ := strings.Cut(strings.TrimPrefix(b, "v"), "-")
	if c := compareParts(an, bn); c != 0 {
		return c
	}
	switch {
	case ap == bp:
		return 0
	case ap == "":
		return 1
	case bp == "":
		return -1
	}
	return compareParts(ap, bp)
}

func compareParts(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y string
		if i < len(as) {
			x = as[i]
		}
		if i < len(bs) {
			y = bs[i]
		}
		xn, xerr := strconv.Atoi(x)
		yn, yerr := strconv.Atoi(y)
		switch {
		case xerr == nil && yerr == nil:
			if xn != yn {
				if xn < yn {
					return -1
				}
				return 1
			}
		case x != y:
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
