package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// An administrator connects a program on a machine with no person at the
// Panel by writing one file in the admin Connect folder:
//
//	{"format":1,"program":"/opt/vendor/app"}
//
// The entry says only "connect". The program's names and permissions come
// from its own manifest and certificate when it registers through the
// applications@3 manifest path. The entry answers the name question once,
// only where the rights decision is "not granted", and completes what the
// Panel's Connect completes, recorded as the administrator's. A folder or
// entry another account could write connects nothing. On Windows and macOS
// the program must be signed. Removing the app records every entry naming
// it, so those files never connect it again; a changed file does. Each step
// and each refusal writes an Activity line.

// adminConnectDecision names the Keep an admin Connect entry made.
const adminConnectDecision = "administrator"

// adminConnectWhy is the reason the name permit records.
const adminConnectWhy = "Connected by the administrator"

const (
	adminConnectEntryLimit   = 4 << 10
	adminConnectEntriesLimit = 256
	// adminConnectDeclinedFile lists the digests of entries whose app the
	// person removed; adminConnectAnsweredFile lists those whose name
	// question an entry answered.
	adminConnectDeclinedFile = "admin-connect-declined.json"
	adminConnectAnsweredFile = "admin-connect-answered.json"
	adminConnectRecordLimit  = 4 << 20
)

// adminConnectFolder is the machine's admin Connect folder.
var adminConnectFolder = defaultAdminConnectFolder

func defaultAdminConnectFolder() string {
	switch runtime.GOOS {
	case "windows":
		base, err := layout.ProgramData()
		if err != nil {
			slog.Warn("admin Connect folder unknown", "error", err)
			return ""
		}
		return filepath.Join(base, "OpenAbstractions", "connect")
	case "darwin":
		return "/Library/Application Support/OpenAbstractions/connect"
	default:
		return "/etc/openabstractions/connect"
	}
}

type adminConnectPathKey struct{}

// withAdminConnectPath marks a registration on the applications@3 manifest
// path whose held image an admin Connect entry may connect: on Linux the
// root-only custody holds it, elsewhere its signature does.
func withAdminConnectPath(ctx context.Context, h *oasetup.HeldApplicationManifest) context.Context {
	return context.WithValue(ctx, adminConnectPathKey{}, runtime.GOOS == "linux" || h != nil && oasetup.HeldSigned(h))
}

func adminConnectPath(ctx context.Context) (eligible, marked bool) {
	eligible, marked = ctx.Value(adminConnectPathKey{}).(bool)
	return eligible, marked
}

// adminConnectEntry is one entry file naming a program.
type adminConnectEntry struct {
	File    string
	Program string
	Digest  string
}

type adminConnectFile struct {
	Format  int    `json:"format"`
	Program string `json:"program"`
}

// adminConnectRefused writes the Activity and log line of an entry that
// connects nothing.
func (d *applicationDirectory) adminConnectRefused(msg string, attrs map[string]string) {
	args := make([]any, 0, 2*len(attrs))
	for k, v := range attrs {
		args = append(args, k, v)
	}
	slog.Warn("applications: "+msg, args...)
	if d != nil && d.activity != nil {
		d.activity("application.connect.administrator.refused", msg, attrs)
	}
}

// readAdminConnect reads the entries of folder. With checked, the folder
// and every entry must be ones only the machine's administrators can write;
// one that fails is skipped with a refusal line. Without checked, an entry
// that cannot be read in an administrators-only folder is an error. A folder
// that exists and cannot be read is an error.
func (d *applicationDirectory) readAdminConnect(folder string, checked bool) ([]adminConnectEntry, error) {
	if folder == "" {
		return nil, nil
	}
	if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	owners := trustedpath.MachineOwners()
	// Entries of a folder other accounts can change connect nothing, and an
	// unreadable entry there never holds up a removal.
	trusted := trustedpath.CheckFolderWithin(folder, owners)
	if checked && trusted != nil {
		d.adminConnectRefused("The admin Connect folder is ignored: an account other than the administrators can change it", map[string]string{"folder": folder, "error": trusted.Error()})
		return nil, nil
	}
	items, err := os.ReadDir(folder)
	if err != nil {
		slog.Warn("applications: the admin Connect folder could not be read", "folder", folder, "error", err)
		return nil, err
	}
	var out []adminConnectEntry
	for _, item := range items {
		if checked && len(out) == adminConnectEntriesLimit {
			slog.Warn("applications: the admin Connect folder holds more entries than are read", "folder", folder, "limit", adminConnectEntriesLimit)
			break
		}
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".json") {
			continue
		}
		path := filepath.Join(folder, item.Name())
		entry, err := readAdminConnectEntry(path, folder, owners, checked)
		if err != nil {
			if !checked && trusted == nil && errors.Is(err, errAdminConnectUnread) {
				// A removal must see every entry that could name the app.
				return nil, err
			}
			if checked {
				d.adminConnectRefused("An admin Connect entry is ignored", map[string]string{"file": path, "error": err.Error()})
			}
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// errAdminConnectUnread marks an entry file that exists and could not be
// read, as distinct from one that reads and is malformed.
var errAdminConnectUnread = errors.New("the entry could not be read")

func readAdminConnectEntry(path, folder string, owners trustedpath.Owners, checked bool) (adminConnectEntry, error) {
	if named, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return adminConnectEntry{}, err
		}
		return adminConnectEntry{}, fmt.Errorf("%w: %w", errAdminConnectUnread, err)
	} else if !named.Mode().IsRegular() {
		return adminConnectEntry{}, errors.New("the entry is not a regular file")
	}
	// A file swapped for a pipe after the check never blocks the read.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return adminConnectEntry{}, fmt.Errorf("%w: %w", errAdminConnectUnread, err)
	} else if err != nil {
		return adminConnectEntry{}, err
	}
	defer f.Close()
	if checked {
		// The handle read is the file the check passed.
		if err := trustedpath.CheckFileWithin(path, folder, owners); err != nil {
			return adminConnectEntry{}, err
		}
		held, err := f.Stat()
		if err != nil {
			return adminConnectEntry{}, err
		}
		named, err := os.Lstat(path)
		if err != nil {
			return adminConnectEntry{}, err
		}
		if !named.Mode().IsRegular() || !os.SameFile(held, named) {
			return adminConnectEntry{}, errors.New("the entry changed while it was read")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, adminConnectEntryLimit+1))
	if err != nil {
		return adminConnectEntry{}, fmt.Errorf("%w: %w", errAdminConnectUnread, err)
	}
	if len(raw) > adminConnectEntryLimit {
		return adminConnectEntry{}, errors.New("entry too large")
	}
	var v adminConnectFile
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return adminConnectEntry{}, err
	}
	if dec.More() {
		return adminConnectEntry{}, errors.New("trailing data")
	}
	program := identity.NormalizeSubjectProgram(v.Program)
	if v.Format != 1 || program == "" || !filepath.IsAbs(program) || filepath.Clean(v.Program) != v.Program {
		return adminConnectEntry{}, errors.New("entry needs format 1 and an absolute program path")
	}
	sum := sha256.Sum256(raw)
	return adminConnectEntry{File: path, Program: program, Digest: hex.EncodeToString(sum[:])}, nil
}

// adminConnectFor is the admin Connect entry naming program, when one stands:
// it was read from an administrators-only folder, its program has
// administrator path standing, and the person has not removed the app it
// connected. A removal list that cannot be read stands for every entry.
func (d *applicationDirectory) adminConnectFor(ctx context.Context, program string) (adminConnectEntry, bool) {
	program = identity.NormalizeSubjectProgram(program)
	if program == "" {
		return adminConnectEntry{}, false
	}
	entries, _ := d.readAdminConnect(adminConnectFolder(), true)
	for _, e := range entries {
		if !identity.SameSubjectProgram(e.Program, program) {
			continue
		}
		declined, err := d.adminConnectRecorded(ctx, adminConnectDeclinedFile, e.Digest)
		if err != nil {
			d.adminConnectRefused("An admin Connect entry is unused: the record of removed apps could not be read", map[string]string{"file": e.File, "program": program, "error": err.Error()})
			continue
		}
		if declined {
			slog.Info("applications: an admin Connect entry names an app the person removed and stays unused until it changes", "file", e.File, "program", program)
			continue
		}
		if err := trustedpath.CheckExecutable(program, trustedpath.MachineOwners()); err != nil {
			d.adminConnectRefused("An admin Connect entry names a program an account other than the administrators can change", map[string]string{"file": e.File, "program": program, "error": err.Error()})
			continue
		}
		return e, true
	}
	return adminConnectEntry{}, false
}

// adminConnectAnswer answers program's name question once per entry, on the
// applications@3 manifest path only. The answer is recorded before it is
// given; a record that cannot be written answers nothing.
func (d *applicationDirectory) adminConnectAnswer(ctx context.Context, program string) bool {
	eligible, marked := adminConnectPath(ctx)
	if !marked {
		return false
	}
	e, ok := d.adminConnectFor(ctx, program)
	if !ok {
		return false
	}
	if !eligible {
		d.adminConnectRefused("An admin Connect entry names an unsigned program; on this system the program must be signed", map[string]string{"file": e.File, "program": program})
		return false
	}
	answered, err := d.adminConnectRecorded(ctx, adminConnectAnsweredFile, e.Digest)
	if err != nil || answered {
		if err != nil {
			d.adminConnectRefused("An admin Connect entry is unused: its earlier answers could not be read", map[string]string{"file": e.File, "program": program, "error": err.Error()})
		}
		return false
	}
	if err := d.adminConnectRecord(ctx, adminConnectAnsweredFile, e.Digest); err != nil {
		d.adminConnectRefused("An admin Connect entry is unused: its answer could not be recorded", map[string]string{"file": e.File, "program": program, "error": err.Error()})
		return false
	}
	return true
}

func (d *applicationDirectory) adminConnectRecorded(ctx context.Context, file, digest string) (bool, error) {
	if d == nil || d.dir == "" {
		return false, errors.New("no applications folder")
	}
	raw, err := rawcas.ReadLimitContext(ctx, filepath.Join(d.dir, file), adminConnectRecordLimit)
	if err != nil {
		return false, err
	}
	if raw == nil {
		return false, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return false, fmt.Errorf("%s: %w", file, err)
	}
	return slices.Contains(list, digest), nil
}

func (d *applicationDirectory) adminConnectRecord(ctx context.Context, file string, digests ...string) error {
	if d == nil || d.dir == "" {
		return errors.New("no applications folder")
	}
	return rawcas.ChangeLimitContext(ctx, filepath.Join(d.dir, file), adminConnectRecordLimit, func(current []byte) ([]byte, error) {
		var list []string
		if current != nil {
			if err := json.Unmarshal(current, &list); err != nil {
				return nil, fmt.Errorf("%s: %w", file, err)
			}
		}
		changed := false
		for _, digest := range digests {
			if !slices.Contains(list, digest) {
				list, changed = append(list, digest), true
			}
		}
		if !changed {
			return current, nil
		}
		return json.Marshal(list)
	})
}

// declineAdminConnect records every entry naming program as the person
// removes its app, whether or not the entry or the program still stands.
func (d *applicationDirectory) declineAdminConnect(ctx context.Context, program string) error {
	program = identity.NormalizeSubjectProgram(program)
	var digests, files []string
	entries, err := d.readAdminConnect(adminConnectFolder(), false)
	if err != nil {
		// Unread entries could connect the removed app again: the removal waits.
		d.adminConnectRefused("The removed app's admin Connect entries could not be read; the app stays until they are", map[string]string{"program": program, "error": err.Error()})
		return err
	}
	for _, e := range entries {
		if identity.SameSubjectProgram(e.Program, program) {
			digests, files = append(digests, e.Digest), append(files, e.File)
		}
	}
	if len(digests) == 0 {
		return nil
	}
	attrs := map[string]string{"program": program, "files": strings.Join(files, ", ")}
	if err := d.adminConnectRecord(ctx, adminConnectDeclinedFile, digests...); err != nil {
		attrs["error"] = err.Error()
		d.adminConnectRefused("The removed app's admin Connect entries could not be recorded; the app stays until they are", attrs)
		return err
	}
	slog.Info("applications: the removed app's admin Connect entries stay unused until they change", "program", program, "files", attrs["files"])
	if d.activity != nil {
		d.activity("application.connect.administrator.removed", "The removed app's admin Connect entries stay unused until they change", attrs)
	}
	return nil
}

// adminKept reports that an admin Connect already kept name's image sha256.
func (d *applicationDirectory) adminKept(ctx context.Context, name, sha256 string) bool {
	raw, err := rawcas.ReadLimitContext(ctx, filepath.Join(d.dir, connectKeptFile), connectKeptLimit)
	kept := map[string]connectKept{}
	if err != nil || raw == nil || json.Unmarshal(raw, &kept) != nil {
		return false
	}
	k, ok := kept[name]
	return ok && k.Decision == adminConnectDecision && k.SHA256 == strings.ToLower(sha256)
}

// holdAdminRevision runs apply while name's registration is still the
// enabled entry at revision.
func (d *applicationDirectory) holdAdminRevision(ctx context.Context, name, revision string, apply func() error) error {
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	return d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		if d.v3 == nil {
			return errConnectRevision
		}
		e, ok := d.v3.entries[name]
		if !ok || e.Revision != revision || e.State != "enabled" || !e.servesApplication(name) {
			return errConnectRevision
		}
		return apply()
	})
}
