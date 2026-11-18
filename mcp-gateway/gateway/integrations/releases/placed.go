package releases

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// PlacedRelease is the release a helper copy an earlier core placed reads
// as. It is below every release of the table, so such a copy always needs
// the update: the copy's file version cannot name the release it came from.
const PlacedRelease = "0.0.0"

// PlacedFunc reads whether a helper an earlier core placed for app in this
// account counts as that integration installed, and at which release.
type PlacedFunc func(ctx context.Context, app string) (version string, ok bool, err error)

// EnrolledFunc reads the agent enrollment of application: the program it
// names and whether that program is enrolled.
type EnrolledFunc func(ctx context.Context, application string) (program string, enrolled bool, err error)

// InstalledOrPlaced reads the installed release of an upgrade code through
// installed and, when no package records one, takes the helper an earlier
// core placed in this account for the code's app as that integration
// installed, at PlacedRelease.
func InstalledOrPlaced(ctx context.Context, table []Release, installed InstalledFunc, placed PlacedFunc) InstalledFunc {
	return func(upgradeCode string) (string, string, bool, error) {
		version, title, ok, err := installed(upgradeCode)
		if ok || err != nil {
			return version, title, ok, err
		}
		for _, release := range table {
			if release.UpgradeCode != upgradeCode || release.App == "" {
				continue
			}
			version, ok, err := placed(ctx, release.App)
			if !ok || err != nil {
				return "", "", false, err
			}
			title := upgradeCode
			if release.Title != "" {
				title = "OpenAbstractions for " + release.Title
			}
			return version, title, true, nil
		}
		return "", "", false, nil
	}
}

// PlacedEnrolled reads a helper an earlier core copied for agent app into
// this account's private Setup folder. The copy counts only while its own
// agent enrollment, read through enrolled, names it as enrolled. A folder
// that is missing or not private, a link, and an enrollment that cannot be
// read count as none and write a log line.
func PlacedEnrolled(enrolled EnrolledFunc) PlacedFunc {
	return func(ctx context.Context, app string) (string, bool, error) {
		path, application, ok := placedPath(app)
		if !ok || enrolled == nil {
			return "", false, nil
		}
		if !placedCopyHeld(ctx, path) || placedPackaged(ctx, path) {
			return "", false, nil
		}
		program, isEnrolled, err := enrolled(ctx, application)
		if err != nil {
			log.Printf("integration releases: the enrollment of %s cannot be read, its helper copy reads as none: %v", application, err)
			return "", false, nil
		}
		if !isEnrolled || !identity.SameSubjectProgram(identity.NormalizeSubjectProgram(program), identity.NormalizeSubjectProgram(path)) {
			return "", false, nil
		}
		return PlacedRelease, true, nil
	}
}

// ErrPlacedInUse is RetirePlaced's answer while the copy's agent enrollment
// still names it or cannot be read, or a process runs it: the copy stays.
var ErrPlacedInUse = errors.New("the helper copy is still in use")

// RetirePlaced moves the helper an earlier core placed for app aside under
// a name the helper cleanup removes, once its agent enrollment, read through
// enrolled, names another program and no process runs the copy. A process
// list that cannot be read counts as running it. With no copy it does
// nothing.
func RetirePlaced(ctx context.Context, app string, enrolled EnrolledFunc) error {
	path, application, ok := placedPath(app)
	if !ok || !placedCopyHeld(ctx, path) {
		return nil
	}
	if enrolled == nil {
		return ErrPlacedInUse
	}
	program, _, err := enrolled(ctx, application)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPlacedInUse, err)
	}
	if identity.SameSubjectProgram(identity.NormalizeSubjectProgram(program), identity.NormalizeSubjectProgram(path)) {
		return fmt.Errorf("%w: the agent enrollment names it", ErrPlacedInUse)
	}
	if running, err := placedCopyRunning(ctx, path); err != nil {
		return fmt.Errorf("%w: the processes that run it cannot be read: %v", ErrPlacedInUse, err)
	} else if running {
		return fmt.Errorf("%w: a process runs it", ErrPlacedInUse)
	}
	aside := filepath.Join(filepath.Dir(path), fmt.Sprintf(".oa-helper-old-%d", time.Now().UnixNano()))
	if err := os.Rename(path, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("move the helper copy %s aside: %w", path, err)
	}
	if err := os.Remove(path + packagedSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("integration releases: the package note of %s stays: %v", path, err)
	}
	return nil
}

// PlacedServes reports whether the helper an earlier core placed for app
// stands in this account and its agent enrollment, read through enrolled,
// names it: the connection it serves keeps working.
func PlacedServes(ctx context.Context, app string, enrolled EnrolledFunc) bool {
	path, application, ok := placedPath(app)
	if !ok || enrolled == nil || !placedCopyHeld(ctx, path) {
		return false
	}
	program, isEnrolled, err := enrolled(ctx, application)
	return err == nil && isEnrolled && identity.SameSubjectProgram(identity.NormalizeSubjectProgram(program), identity.NormalizeSubjectProgram(path))
}

// packagedSuffix names the note beside a placed helper copy whose integration
// package Setup installed. The copy then no longer counts as its integration
// installed, and a package the person removes stays removed.
const packagedSuffix = ".packaged"

// MarkPlacedPackaged notes beside the helper an earlier core placed for app
// that its integration package is installed. The note is a new regular file
// holding the copy's file identity; a note of an earlier copy gives way.
// With no copy it does nothing.
func MarkPlacedPackaged(ctx context.Context, app string) error {
	path, _, ok := placedPath(app)
	if !ok || !placedCopyHeld(ctx, path) {
		return nil
	}
	held, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	note := path + packagedSuffix
	if info, err := os.Lstat(note); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("the package note %s is not a regular file", note)
		}
		if placedPackaged(ctx, path) {
			return nil
		}
		if err := os.Remove(note); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(note, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(held.Key())
	return errors.Join(err, f.Close())
}

// placedPackaged reports whether a regular package note beside path holds
// the file identity of the copy at path.
func placedPackaged(ctx context.Context, path string) bool {
	note := path + packagedSuffix
	info, err := os.Lstat(note)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return false
	}
	raw, err := os.ReadFile(note)
	if err != nil {
		return false
	}
	held, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	return err == nil && string(raw) == held.Key()
}

// placedPlatform is the system this runs on; tests replace it.
var placedPlatform = runtime.GOOS

// placedPath is where an earlier core placed app's helper in this account,
// and the helper's enrollment name.
func placedPath(app string) (path, application string, ok bool) {
	// Earlier cores placed helper copies on Windows only; elsewhere the
	// per-user helper is the current connection.
	entry, found := integrations.Named(app)
	image := integrations.HelperImage(entry, placedPlatform)
	if placedPlatform != "windows" || !found || image == "" {
		return "", "", false
	}
	config, err := layout.SetupConfig()
	if err != nil {
		log.Printf("integration releases: no Setup folder, the helper copy of %s reads as none: %v", app, err)
		return "", "", false
	}
	return filepath.Join(config, "agent-integrations", image), integrations.HelperBase(entry, placedPlatform), true
}

// placedCopyHeld reports whether a regular file, reached without links,
// stands at path inside a private folder.
func placedCopyHeld(ctx context.Context, path string) bool {
	folder := filepath.Dir(path)
	if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err := privatedir.CheckDir(folder); err != nil {
		log.Printf("integration releases: the helper folder %s is not private, its copies read as none: %v", folder, err)
		return false
	}
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		log.Printf("integration releases: the helper copy %s cannot be read, read as none: %v", path, err)
		return false
	}
	//unchecked: a presence check's read handle; closing it reports nothing a caller acts on
	held.Close()
	return true
}
