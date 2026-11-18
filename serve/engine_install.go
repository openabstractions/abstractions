package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// engineInstallProvider is the declaration name an installed package's
// provider takes: engine-<name>, as engineCheckProvider spells a name.
func engineInstallProvider(name string) string {
	return "engine-" + strings.TrimPrefix(engineCheckProvider(name), "engine-check-")
}

// engineInstall is "openabstractions engine install NAME [--archive ZIP]":
// it admits the Catalog's package NAME into OA's engine folder and declares
// it on the runtime as engine-<name>, served by the modelhostd beside this
// command with the model's parts and options. Without --archive the
// runtime's Download service fetches the archive the Catalog pins
// (fetchEngineArchive). A declaration of an admitted package is no package
// served by path (admittedEnginePackage).
// engineInstallHost is the modelhostd beside this command, which serves
// every package the engine installer declares.
var engineInstallHost = func() string { return siblingProgram(modelHostProgram) }

// installableCatalogEntry is catalogEntry without the packages modelhost
// stages itself from the engine package Setup installs, such as
// llama.cpp-vulkan: their archives carry no oa-engine.json, so this command
// neither offers nor installs them.
func installableCatalogEntry(name, version string) (engineCatalogEntry, bool) {
	if modelhost.BundledPackage()[name] != nil {
		return engineCatalogEntry{}, false
	}
	return catalogEntry(name, version)
}

func engineInstall(args []string, output, diagnostics io.Writer) error {
	const command = "engine install"
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var options serviceOptions
	options.bind(flags)
	archive := flags.String("archive", "", "the package's archive, as the Catalog pins it; empty downloads it")
	version := flags.String("version", "", "the Catalog version; empty takes its only one")
	var parts, opts repeated
	flags.Var(&parts, "part", "the model's part file, ROLE=PATH")
	flags.Var(&opts, "option", "a manifest option, NAME=VALUE")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, engineUsage, args, err)
	}
	if len(positional) != 1 {
		return flagMistake(diagnostics, command, engineUsage, "name one Catalog package")
	}
	entry, ok := installableCatalogEntry(positional[0], *version)
	if !ok {
		return flagMistake(diagnostics, command, engineUsage, fmt.Sprintf("the engine Catalog has no package %q %s", positional[0], *version))
	}
	var extra []string
	for _, v := range parts {
		role, file, ok := strings.Cut(v, "=")
		abs, err := filepath.Abs(file)
		if !ok || role == "" || file == "" || err != nil {
			return flagMistake(diagnostics, command, engineUsage, fmt.Sprintf("--part %q is not ROLE=PATH", v))
		}
		extra = append(extra, "--part", role+"="+abs)
	}
	for _, v := range opts {
		if name, _, ok := strings.Cut(v, "="); !ok || name == "" {
			return flagMistake(diagnostics, command, engineUsage, fmt.Sprintf("--option %q is not NAME=VALUE", v))
		}
		extra = append(extra, "--option", v)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	host := engineInstallHost()
	if host == "" {
		return &exitError{exitNotResolved, fmt.Errorf("%s: no %s beside this command", command, modelHostProgram)}
	}
	root, err := enginePackagesRoot()
	if err != nil {
		return &exitError{exitNotResolved, fmt.Errorf("%s: OA's engine folder: %w", command, err)}
	}
	machine, source, err := options.machine(diagnostics, command, engineUsage)
	if err != nil {
		return err
	}
	w := newWaiting(options.budget)
	defer w.stop()
	from := *archive
	if from == "" {
		if from, err = fetchEngineArchive(w, command, source, machine, entry, root, output); err != nil {
			return err
		}
		//unchecked: the Download service keeps its own copy; a leftover staged archive is replaced by the next fetch
		defer os.Remove(from)
	}
	fetch := func(a engine.PackageArchive) (string, error) {
		return fetchBuildArchiveFor(w, command, source, machine, a, root, output)
	}
	call, done := w.call()
	dir, m, err := installEnginePackageFrom(call, entry, from, root, fetch)
	done()
	if err != nil {
		return &exitError{exitRefusedCall, fmt.Errorf("%s: %s: %w", command, entry.Name, err)}
	}
	if k := m.Binding.Kind; k != engine.EngineBindingKindOAIPC && k != engine.EngineBindingKindOAEngine {
		// The host whose offers name the package's engine IDs launches it,
		// after holding and checking each file against its pin; OA's model
		// host never starts it.
		_, err = fmt.Fprintf(output, "installed %s %s by %s in %s for %s/%s; its host launches it\n", m.Name, m.Version, m.Publisher, dir, runtime.GOOS, runtime.GOARCH)
		return err
	}
	provider := engineInstallProvider(entry.Name)
	d := fwire.Declaration{Name: provider, Program: identity.CanonicalProgramPath(filepath.Clean(host)), Endpoint: provider,
		Arguments: append([]string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", dir, "--runtime-program", self}, extra...),
		Transport: fwire.DeclarationTransportNative, Contracts: slices.Clone(m.Serves),
		Guarantees: []string{inference.GuaranteeLocalOnly}, Models: []string{m.Name}, Activation: fwire.ActivationOnDemand}
	for _, profile := range packageProfiles(m.Serves) {
		d.Resources = append(d.Resources, "profile:"+profile)
	}
	if card, ok := strings.CutPrefix(enginePackageResource(m), "card:"); ok {
		d.Resources = append(d.Resources, ResourceCard(card))
	}
	if err := declareEnginePackage(w, machine, d); err != nil {
		return notResolved(command, source, err)
	}
	_, err = fmt.Fprintf(output, "installed %s %s by %s in %s for %s/%s and declared it as %s\n", m.Name, m.Version, m.Publisher, dir, runtime.GOOS, runtime.GOARCH, provider)
	return err
}

// fetchEngineArchive has the runtime's Download service fetch the archive
// entry pins, by its SHA-256 and size from its publisher's URL, into
// <root>/.downloads. The service reads the download archive first (DL-R44).
func fetchEngineArchive(w *waiting, command string, source endpointSource, machine *client.Machine, entry engineCatalogEntry, root string, output io.Writer) (string, error) {
	name := entry.Archive.Name
	if name == "" || filepath.Base(name) != name || entry.Archive.URL == "" {
		return "", &exitError{exitNotResolved, fmt.Errorf("%s: the Catalog names no archive to download for %s", command, entry.Name)}
	}
	f := pinnedFile{url: entry.Archive.URL, sha256: entry.Archive.SHA256, size: entry.Archive.Size, name: name}
	dest := filepath.Join(root, ".downloads", name)
	if _, err := fmt.Fprintf(output, "downloading %s (%s)\n", name, humanBytes(f.size)); err != nil {
		return "", err
	}
	if err := fetchPinned(w, command, source, machine, f, dest, "", fileProgress(output, f)); err != nil {
		return "", err
	}
	return dest, nil
}

// fetchBuildArchiveFor has the runtime's Download service fetch a build's
// publisher archive, by the SHA-256 and size its package's manifest pins,
// into <root>/.downloads.
func fetchBuildArchiveFor(w *waiting, command string, source endpointSource, machine *client.Machine, a engine.PackageArchive, root string, output io.Writer) (string, error) {
	if a.Name == "" || filepath.Base(a.Name) != a.Name || a.URL == "" {
		return "", fmt.Errorf("the package names no publisher archive to download")
	}
	f := pinnedFile{url: a.URL, sha256: a.SHA256, size: a.Size, name: a.Name}
	dest := filepath.Join(root, ".downloads", a.Name)
	if _, err := fmt.Fprintf(output, "downloading %s (%s)\n", a.Name, humanBytes(f.size)); err != nil {
		return "", err
	}
	if err := fetchPinned(w, command, source, machine, f, dest, "", fileProgress(output, f)); err != nil {
		return "", err
	}
	return dest, nil
}

// declareEnginePackage writes d on machine's registry, replacing an earlier
// declaration of the same name.
func declareEnginePackage(w *waiting, machine *client.Machine, d fwire.Declaration) error {
	call, done := w.call()
	defer done()
	registry, err := machine.ResolveRegistry(call, client.Requirements{})
	if err != nil {
		return err
	}
	list, err := registry.WithContext(call).Declarations()
	if err == nil && list.Outcome != fwire.DeclarationListOutcomePage {
		err = errors.New(list.Outcome.String())
	}
	if err != nil {
		return err
	}
	change, err := registry.WithContext(call).Declare(list.Revision, d)
	if err != nil {
		return err
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		return fmt.Errorf("the runtime refused the declaration of %s: %s %s", d.Name, change.Outcome, change.Reason)
	}
	return nil
}
