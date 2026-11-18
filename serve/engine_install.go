package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// engineInstall is "openabstractions engine install NAME [--archive ZIP]":
// it makes the catalogue's package NAME present on this PC and
// declares nothing itself. What it does follows what the pinned archive
// holds:
//   - A package root, with declaration.json at its top: an installed root at
//     the pin answers; otherwise the archive, a local copy first and the
//     Download service's fetch by the pin second, is written whole into the
//     account's engine folder, and the root's own declaration registers it
//     through installation discovery.
//   - A package whose engine its host launches: its proven, read-only build
//     folders are placed under <data>/engines/packages/<name>/<version> for
//     that host to find.
//   - A package whose binding needs a provider and that brings none is
//     refused before anything is written.
func engineInstall(args []string, output, diagnostics io.Writer) error {
	const command = "engine install"
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	archive := flags.String("archive", "", "the package's archive, as the Catalog pins it; empty downloads it")
	version := flags.String("version", "", "the Catalog version; empty takes its only one")
	wanted := flags.Bool("wanted", false, "install every wanted package and every package a waiting registration needs")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, engineUsage, args, err)
	}
	output, diagnostics = keepRunningWhenOutputCloses(output, diagnostics)
	if *wanted {
		if len(positional) != 0 || *archive != "" || *version != "" {
			return flagMistake(diagnostics, command, engineUsage, "--wanted names no package, archive or version")
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		in := &engineInstallRun{command: command, options: options, output: output, diagnostics: diagnostics}
		return installWanted(in, identity.CanonicalProgramPath(filepath.Clean(self)))
	}
	if len(positional) != 1 {
		return flagMistake(diagnostics, command, engineUsage, "name one Catalog package")
	}
	entry, ok := catalogEntry(positional[0], *version)
	if !ok {
		return flagMistake(diagnostics, command, engineUsage, fmt.Sprintf("the engine Catalog has no package %q %s", positional[0], *version))
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	in := &engineInstallRun{command: command, entry: entry, options: options, output: output, diagnostics: diagnostics}
	return in.install(*archive, self)
}

// engineInstallRun is one run of engine install.
type engineInstallRun struct {
	command             string
	entry               engineCatalogEntry
	options             serviceOptions
	output, diagnostics io.Writer
	w                   *waiting
	machine             *client.Machine
	source              endpointSource
	// wanted marks a run for a package already recorded as wanted.
	wanted bool
	// account is the account's engine folder, where the wanted record lives.
	account string
}

func (in *engineInstallRun) install(archive, self string) error {
	command, entry := in.command, in.entry
	protected := ""
	if declarations, err := installationDeclarationPath(); err == nil && declarations != "" {
		protected = filepath.Join(filepath.Dir(declarations), enginePackagesDir)
	}
	account, err := accountEnginePackagesRoot()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: the account's engine folder: %w", command, err)}
	}
	root, err := enginePackagesRoot()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: OA's engine folder: %w", command, err)}
	}
	in.account = account
	restoreAsideRoots(account, entry.Name)
	if dir, ok := installedPackageRoot(entry, protected, account); ok {
		dropWanted(account, entry.Name)
		return in.rootAnswer(dir)
	}
	if entry.Root {
		return in.installRoot(archive, self, account, root)
	}
	placed := filepath.Join(root, entry.Name, entry.Version)
	if data, ok := admittedAt(placed, entry); ok {
		m, err := modelhost.DecodeEnginePackage(data, filepath.Join(placed, enginePackageManifest))
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
		}
		if needsOwnProvider(m) {
			return in.noProvider()
		}
		dropWanted(account, entry.Name)
		return in.placedAnswer(placed, m)
	}
	from := archive
	if from != "" && !archiveMatchesPin(from, entry) {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s is not the archive the catalogue pins for %s", command, from, entry.Name)}
	}
	if from == "" {
		from = localPackageCopy(entry, []string{filepath.Dir(self), filepath.Join(account, ".downloads"), filepath.Join(root, ".downloads")})
	}
	in.w = newWaiting(in.options.budget)
	defer in.w.stop()
	if from == "" {
		if entry.Archive.URL == "" {
			sentence := fmt.Sprintf("OpenAbstractions for %s needs %s, which is neither installed, beside Setup, nor downloadable.", entry.title(), entry.Archive.Name)
			if _, err := fmt.Fprintln(in.diagnostics, "openabstractions "+command+": "+sentence); err != nil {
				return err
			}
			return &oasetup.ExitError{Code: exitPackageMissing, Err: &oasetup.AlreadyReported{Err: errors.New(sentence)}}
		}
		if err := in.connect(); err != nil {
			return err
		}
		if from, err = in.fetch(entry, root); err != nil {
			return err
		}
		//unchecked: the Download service keeps its own copy; a leftover staged archive is replaced by the next fetch
		defer os.Remove(from)
	}
	if archiveBringsProvider(in.w.ctx, entry, from) {
		dir, err := writePackageRoot(entry, from, account)
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
		}
		dropWanted(account, entry.Name)
		return in.rootAnswer(dir)
	}
	call, done := in.w.call()
	m, err := archiveManifest(call, entry, from)
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
	}
	if needsOwnProvider(m) {
		return in.noProvider()
	}
	fetch := func(a engine.PackageArchive) (string, error) {
		if installElevated() {
			return "", fmt.Errorf("a download runs as the person, never with administrator rights")
		}
		if err := in.connect(); err != nil {
			return "", err
		}
		if !in.wanted {
			recordWanted(account, entry.Name)
		}
		from, err := fetchBuildArchiveReporting(in.w, command, in.source, in.machine, a, root, in.progress(), in.report(), in.wanted)
		if err != nil && jobCancelled(err) {
			dropWanted(account, entry.Name)
		}
		return from, err
	}
	call, done = in.w.call()
	dir, m, err := installEnginePackageFrom(call, entry, from, root, fetch)
	done()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
	}
	dropWanted(account, entry.Name)
	return in.placedAnswer(dir, m)
}

// progress is where download progress goes: beside the answer, or on the
// diagnostics when the answer is one JSON document.
func (in *engineInstallRun) progress() io.Writer {
	if in.options.asJSON {
		return in.diagnostics
	}
	return in.output
}

// engineReleaseRow is the installed release table's row of an engine
// package's root archive; tests replace it.
var engineReleaseRow = releases.EnginePackageOf

// releaseVersion is this build's release version; tests replace it.
var releaseVersion = func() string { core, _ := releases.Table(); return core }

// rootArchiveFile is the file name a release gives the root archive of
// entry: OpenAbstractions-for-<title>-<version>.zip.
func rootArchiveFile(entry engineCatalogEntry) string {
	title := strings.TrimPrefix(entry.title(), "OpenAbstractions for ")
	return "OpenAbstractions-for-" + strings.ReplaceAll(title, " ", "-") + "-" + releaseVersion() + ".zip"
}

// installRoot installs a catalogue package that carries its own provider.
// Its archive's address, size and SHA-256 come from the release table this
// installation carries: a local copy of that name first, then the Download
// service. With no row, a local copy is taken as found, and the unpacked
// root must still carry the pinned manifest. With neither, it says so.
func (in *engineInstallRun) installRoot(archive, self, account, root string) error {
	command, entry := in.command, in.entry
	row, listed := engineReleaseRow(entry.Name, entry.Version)
	file := rootArchiveFile(entry)
	if listed {
		file = row.File
	}
	pinned := entry
	pinned.Archive.Name, pinned.Archive.URL, pinned.Archive.Size, pinned.Archive.SHA256 = file, row.URL, row.Bytes, row.SHA256
	from := archive
	if from == "" {
		for _, dir := range []string{filepath.Dir(self), filepath.Join(account, ".downloads"), filepath.Join(root, ".downloads")} {
			if info, err := os.Stat(filepath.Join(dir, file)); err == nil && info.Mode().IsRegular() {
				from = filepath.Join(dir, file)
				break
			}
		}
	}
	in.w = newWaiting(in.options.budget)
	defer in.w.stop()
	switch {
	case from != "" && listed:
		if !archiveMatchesPin(from, pinned) {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s is not the archive this release publishes for %s", command, from, entry.Name)}
		}
	case from != "":
		size, sum, err := fileDigest(from)
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, from, err)}
		}
		pinned.Archive.Size, pinned.Archive.SHA256 = size, sum
	case listed:
		if err := in.connect(); err != nil {
			return err
		}
		fetched, err := in.fetch(pinned, root)
		if err != nil {
			return err
		}
		//unchecked: the Download service keeps its own copy; a leftover staged archive is replaced by the next fetch
		defer os.Remove(fetched)
		from = fetched
	default:
		sentence := fmt.Sprintf("This version of OpenAbstractions offers no download of %s. Put %s beside it, or install %s.",
			entry.title(), file, strings.TrimSuffix(file, ".zip")+".msi")
		if _, err := fmt.Fprintln(in.diagnostics, "openabstractions "+command+": "+sentence); err != nil {
			return err
		}
		return &oasetup.ExitError{Code: exitPackageMissing, Err: &oasetup.AlreadyReported{Err: errors.New(sentence)}}
	}
	if !archiveBringsProvider(in.w.ctx, pinned, from) {
		return in.noProvider()
	}
	dir, err := writePackageRoot(pinned, from, account)
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
	}
	dropWanted(account, entry.Name)
	return in.rootAnswer(dir)
}

// fetch records entry as wanted and has the Download service fetch its
// archive by the pin. A cancelled job removes the record; any other failure
// keeps it for the next start.
func (in *engineInstallRun) fetch(entry engineCatalogEntry, root string) (string, error) {
	if installElevated() {
		return "", &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: a download runs as the person, never with administrator rights", in.command, entry.Name)}
	}
	if !in.wanted {
		recordWanted(in.account, in.entry.Name)
	}
	from, err := fetchEngineArchiveReporting(in.w, in.command, in.source, in.machine, entry, root, in.progress(), in.report(), in.wanted)
	if err != nil && jobCancelled(err) {
		dropWanted(in.account, in.entry.Name)
	}
	return from, err
}

// report is how a download's progress is told: progress lines on the
// answer's stream with --json, else lines of text.
func (in *engineInstallRun) report() func(pinnedFile) func(*api.OperationSnapshot) error {
	if in.options.asJSON {
		return packageProgress(in.output, in.entry.Name)
	}
	return func(f pinnedFile) func(*api.OperationSnapshot) error { return fileProgress(in.output, f) }
}

// connect resolves the runtime whose Download service fetches, once.
func (in *engineInstallRun) connect() error {
	if in.machine != nil {
		return nil
	}
	machine, source, err := in.options.machine(in.diagnostics, in.command, engineUsage)
	if err != nil {
		return err
	}
	in.machine, in.source = machine, source
	return nil
}

// rootAnswer names the installed package root and the providers its
// declaration gives.
func (in *engineInstallRun) rootAnswer(dir string) error {
	providers, err := packageRootProviders(dir)
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s: %w", in.command, in.entry.Name, err)}
	}
	a := installedPackageAnswer{Package: in.entry.Name, Version: in.entry.Version, Folder: dir, Provider: providers[0], Providers: providers}
	if in.options.asJSON {
		return writeJSON(in.output, a)
	}
	_, err = fmt.Fprintf(in.output, "installed %s %s in %s; it provides %s\n", in.entry.Name, in.entry.Version, dir, strings.Join(providers, ", "))
	return err
}

// placedAnswer names the placed package whose host launches its engine.
func (in *engineInstallRun) placedAnswer(dir string, m *engine.EngineManifest) error {
	if in.options.asJSON {
		return writeJSON(in.output, installedPackageAnswer{Package: m.Name, Version: m.Version, Folder: dir, Providers: []string{}})
	}
	_, err := fmt.Fprintf(in.output, "installed %s %s by %s in %s for %s/%s; its host launches it\n", m.Name, m.Version, m.Publisher, dir, runtime.GOOS, runtime.GOARCH)
	return err
}

// noProvider refuses a package whose binding needs a provider program of its
// own and that brings none.
func (in *engineInstallRun) noProvider() error {
	sentence := fmt.Sprintf("%s %s has no provider program. Install a version of it that has one.", in.entry.title(), in.entry.Version)
	if _, err := fmt.Fprintln(in.diagnostics, "openabstractions "+in.command+": "+sentence); err != nil {
		return err
	}
	return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: &oasetup.AlreadyReported{Err: errors.New(sentence)}}
}

// needsOwnProvider reports a package whose binding only a provider program
// of its own serves: an engine that talks OA IPC rather than one its host
// launches.
func needsOwnProvider(m *engine.EngineManifest) bool {
	k := m.Binding.Kind
	return k == engine.EngineBindingKindOAIPC || k == engine.EngineBindingKindOAEngine
}

// fetchEngineArchive has the runtime's Download service fetch the archive
// entry pins, by its SHA-256 and size from its publisher's URL, into
// <root>/.downloads. The service reads the download archive first (DL-R44).
func fetchEngineArchive(w *waiting, command string, source endpointSource, machine *client.Machine, entry engineCatalogEntry, root string, output io.Writer) (string, error) {
	return fetchEngineArchiveReporting(w, command, source, machine, entry, root, output,
		func(f pinnedFile) func(*api.OperationSnapshot) error { return fileProgress(output, f) }, false)
}

// fetchEngineArchiveReporting is fetchEngineArchive whose job progress goes
// to report. With keepCancelled a cancelled download stays cancelled.
func fetchEngineArchiveReporting(w *waiting, command string, source endpointSource, machine *client.Machine, entry engineCatalogEntry, root string, output io.Writer, report func(pinnedFile) func(*api.OperationSnapshot) error, keepCancelled bool) (string, error) {
	name := entry.Archive.Name
	if name == "" || filepath.Base(name) != name || entry.Archive.URL == "" {
		return "", &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: the Catalog names no archive to download for %s", command, entry.Name)}
	}
	f := pinnedFile{url: entry.Archive.URL, sha256: entry.Archive.SHA256, size: entry.Archive.Size, name: name, keepCancelled: keepCancelled}
	dest := filepath.Join(root, ".downloads", name)
	if _, err := fmt.Fprintf(output, "downloading %s (%s)\n", name, humanBytes(f.size)); err != nil {
		return "", err
	}
	if err := fetchPinned(w, command, source, machine, f, dest, "", report(f)); err != nil {
		return "", err
	}
	return dest, nil
}

// fetchBuildArchiveFor has the runtime's Download service fetch a build's
// publisher archive, by the SHA-256 and size its package's manifest pins,
// into <root>/.downloads.
func fetchBuildArchiveFor(w *waiting, command string, source endpointSource, machine *client.Machine, a engine.PackageArchive, root string, output io.Writer) (string, error) {
	return fetchBuildArchiveReporting(w, command, source, machine, a, root, output,
		func(f pinnedFile) func(*api.OperationSnapshot) error { return fileProgress(output, f) }, false)
}

// fetchBuildArchiveReporting is fetchBuildArchiveFor whose job progress goes
// to report. With keepCancelled a cancelled download stays cancelled.
func fetchBuildArchiveReporting(w *waiting, command string, source endpointSource, machine *client.Machine, a engine.PackageArchive, root string, output io.Writer, report func(pinnedFile) func(*api.OperationSnapshot) error, keepCancelled bool) (string, error) {
	if a.Name == "" || filepath.Base(a.Name) != a.Name || a.URL == "" {
		return "", fmt.Errorf("the package names no publisher archive to download")
	}
	f := pinnedFile{url: a.URL, sha256: a.SHA256, size: a.Size, name: a.Name, keepCancelled: keepCancelled}
	dest := filepath.Join(root, ".downloads", a.Name)
	if _, err := fmt.Fprintf(output, "downloading %s (%s)\n", a.Name, humanBytes(f.size)); err != nil {
		return "", err
	}
	if err := fetchPinned(w, command, source, machine, f, dest, "", report(f)); err != nil {
		return "", err
	}
	return dest, nil
}
