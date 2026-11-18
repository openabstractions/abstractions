package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// A wanted package is a catalogue package the person chose that has no root
// yet: `engine install` records it in the account's engine folder before it
// submits the download, and removes the record once the root is placed or
// the download job was cancelled. The Presenter's start runs
// `engine install --wanted` once, which installs every wanted package and
// every package a registration waiting for its program needs.

// wantedDir is the account engine folder's subfolder of wanted records.
const wantedDir = ".wanted"

// wantedRecord is one wanted package: a catalogue package name and nothing
// else. Address, version and hashes come from the catalogue.
type wantedRecord struct {
	Package string `json:"package"`
}

// wantedPath is the record file of the catalogue package name.
func wantedPath(account, name string) (string, bool) {
	if name == "" || filepath.Base(name) != name || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\:`) {
		return "", false
	}
	return filepath.Join(account, wantedDir, name+".json"), true
}

// recordWanted writes the wanted record of name. A record that cannot be
// written writes one log line; the install goes on.
func recordWanted(account, name string) {
	path, ok := wantedPath(account, name)
	if !ok {
		return
	}
	data, err := json.Marshal(wantedRecord{Package: name})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = os.WriteFile(path, append(data, '\n'), 0o600)
	}
	if err != nil {
		slog.Warn("engine install: the wanted package record is not written", "package", name, "cause", err)
	}
}

// dropWanted removes the wanted record of name, if there is one.
func dropWanted(account, name string) {
	path, ok := wantedPath(account, name)
	if !ok {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("engine install: the wanted package record is not removed", "package", name, "cause", err)
	}
}

// wantedPackages are the catalogue package names the account's wanted
// records hold. A record that names no catalogue package counts as absent,
// with one log line.
func wantedPackages(account string) []string {
	entries, err := os.ReadDir(filepath.Join(account, wantedDir))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := readLimited(filepath.Join(account, wantedDir, e.Name()), 4096)
		var r wantedRecord
		if err == nil {
			err = json.Unmarshal(data, &r)
		}
		if err == nil && r.Package+".json" != e.Name() {
			err = errors.New("its name and its package differ")
		}
		if err == nil {
			if _, ok := catalogEntry(r.Package, ""); !ok {
				err = errors.New("it names no catalogue package")
			}
		}
		if err != nil {
			slog.Warn("engine install: a wanted package record is left out", "record", e.Name(), "cause", err)
			continue
		}
		names = append(names, r.Package)
	}
	return names
}

// waitingPackages are the catalogue packages whose offers hold a model of a
// registration that waits for its program (program:missing).
func waitingPackages(list wire.DeclarationList) []string {
	var names []string
	for _, state := range list.Declarations {
		if !strings.HasPrefix(state.Why, "program:missing") {
			continue
		}
		for _, entry := range engineCatalog {
			if slices.Contains(names, entry.Name) {
				continue
			}
			for _, offer := range entry.Offers {
				if slices.ContainsFunc(state.Declaration.Models, func(m string) bool { return strings.EqualFold(m, offer.Model) }) {
					names = append(names, entry.Name)
					break
				}
			}
		}
	}
	return names
}

// catalogueRank orders package roots by the catalogue's admission of their
// manifest: 2 for the manifest the catalogue pins now, 1 for one an earlier
// release pinned, 0 for none.
func catalogueRank(dir string) int {
	name, sum, ok := rootManifest(dir)
	if !ok {
		return 0
	}
	rank := 0
	for _, e := range engineCatalog {
		if e.Name != name {
			continue
		}
		if e.ManifestSHA256 == sum {
			return 2
		}
		if slices.Contains(e.EarlierManifestSHA256, sum) {
			rank = 1
		}
	}
	return rank
}

// steadyWriter passes writes on until one fails, then takes every later
// write without passing it on. A command whose reader went away goes on.
type steadyWriter struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (s *steadyWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		if _, err := s.w.Write(p); err != nil {
			s.closed = true
		}
	}
	return len(p), nil
}

// keepRunningWhenOutputCloses makes the command go on when its reader goes
// away: a closed pipe ends no write and raises no signal.
func keepRunningWhenOutputCloses(output, diagnostics io.Writer) (io.Writer, io.Writer) {
	signal.Ignore(syscall.SIGPIPE)
	return &steadyWriter{w: output}, &steadyWriter{w: diagnostics}
}

// progressLine is one line `engine install --json` writes per change of a
// download: the package, the bytes received of the total and the job state.
type progressLine struct {
	Package  string `json:"package"`
	Received int64  `json:"received"`
	Total    int64  `json:"total"`
	State    string `json:"state"`
}

// packageProgress reports a download job as progress lines on output: each
// change of state, and of the bytes received by at least a hundredth of the
// total or to its end.
func packageProgress(output io.Writer, pkg string) func(pinnedFile) func(*api.OperationSnapshot) error {
	return func(f pinnedFile) func(*api.OperationSnapshot) error {
		var said progressLine
		first := true
		return func(s *api.OperationSnapshot) error {
			line := progressLine{Package: pkg, Received: s.Progress.Done, Total: s.Progress.Total, State: strings.ToLower(s.State.String())}
			if line.Total <= 0 {
				line.Total = f.size
			}
			step := line.Total / 100
			if !first && line.State == said.State && (line.Received == said.Received ||
				line.Received < line.Total && line.Received-said.Received < step) {
				return nil
			}
			first, said = false, line
			return writeJSON(output, line)
		}
	}
}

// jobCancelled reports a download that ended because its job was cancelled.
func jobCancelled(err error) bool {
	return errors.Is(err, errJobCancelled)
}

// installWanted is `engine install --wanted`: engine install for every
// wanted package and every package a waiting registration needs, each once.
// The packages download side by side; one that waits or fails writes its
// reason and keeps no other from finishing.
func installWanted(in *engineInstallRun, self string) error {
	account, err := accountEnginePackagesRoot()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: the account's engine folder: %w", in.command, err)}
	}
	names := wantedPackages(account)
	if list, err := wantedDeclarations(in); err == nil {
		for _, name := range waitingPackages(list) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	} else {
		slog.Warn("engine install: the waiting registrations are not read", "cause", err)
	}
	var (
		failed error
		mu     sync.Mutex
		runs   sync.WaitGroup
	)
	for _, name := range names {
		entry, ok := catalogEntry(name, "")
		if !ok {
			continue
		}
		run := *in
		run.entry, run.w, run.wanted = entry, nil, true
		runs.Go(func() {
			if err := run.install("", self); err != nil {
				fmt.Fprintf(in.diagnostics, "openabstractions %s: %s: %v\n", in.command, name, err)
				mu.Lock()
				failed = errors.Join(failed, err)
				mu.Unlock()
			}
		})
	}
	runs.Wait()
	if failed != nil {
		return &oasetup.ExitError{Code: oasetup.ExitFailed, Err: &oasetup.AlreadyReported{Err: failed}}
	}
	return nil
}

// wantedDeclarations reads the declarations --wanted looks for waiting
// registrations in; a test replaces it.
var wantedDeclarations = (*engineInstallRun).declarations

// declarations reads the runtime's provider declarations.
func (in *engineInstallRun) declarations() (wire.DeclarationList, error) {
	if err := in.connect(); err != nil {
		return wire.DeclarationList{}, err
	}
	w := newWaiting(in.options.budget)
	defer w.stop()
	call, done := w.call()
	registry, err := in.machine.ResolveRegistry(call, client.Requirements{})
	done()
	if err != nil {
		return wire.DeclarationList{}, err
	}
	call, done = w.call()
	defer done()
	return registry.WithContext(call).Declarations()
}
