//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/enginebuild"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// catalogEntryFor pins the zipped package folder pkg as a catalogue entry
// named name, version 0.1.0, and returns the entry and the archive.
func catalogEntryFor(t *testing.T, pkg, name string) (engineCatalogEntry, string) {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	entry := engineCatalogEntry{Name: name, Title: "Invented " + name, Version: "0.1.0", Publisher: "OpenAbstractions tests", ManifestSHA256: sumOf(manifest)}
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = filepath.Base(archive), size, digest
	return entry, archive
}

// withEnginePackagesRoot gives OA's engine folder a test folder.
func withEnginePackagesRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	saved := enginePackagesRoot
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { enginePackagesRoot = saved })
	return root
}

// A package whose host launches its engine is placed as proven build
// folders and answers that its host launches it; nothing is declared, no
// runtime is asked, and a second run answers from the placed folder.
func TestEngineInstallPlacesAHostLaunchedPackage(t *testing.T) {
	newInstallationDir(t)
	pkg := boundPackageFixture(t, "placed-engine", "cpu", map[string]any{"kind": "http-inherited", "reason": "its host starts it and serves it over HTTP"})
	entry, archive := catalogEntryFor(t, pkg, "placed-engine")
	account := withCatalogEntries(t, entry)
	root := withEnginePackagesRoot(t)

	var output, diagnostics bytes.Buffer
	if err := engineInstall([]string{entry.Name, "--archive", archive}, &output, &diagnostics); err != nil {
		t.Fatalf("engine install: %v\n%s", err, diagnostics.String())
	}
	if !strings.Contains(output.String(), "its host launches it") {
		t.Fatalf("engine install printed %q", output.String())
	}
	dir := filepath.Join(root, entry.Name, entry.Version)
	data, ok := admittedAt(dir, entry)
	if !ok {
		t.Fatalf("no placed package at %s", dir)
	}
	m, err := modelhost.DecodeEnginePackage(data, "placed")
	if err != nil {
		t.Fatal(err)
	}
	b := m.Builds[0]
	if err := enginebuild.Check(context.Background(), engineFiles, "check", filepath.Join(dir, enginebuildFolder(b)), filepath.Join(t.TempDir(), "r.files"), b); err != nil {
		t.Fatalf("the placed build does not prove against its pins: %v", err)
	}
	if _, err := os.Stat(account); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a host-launched package wrote the account's package roots: %v", err)
	}

	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := engineInstall([]string{entry.Name, "--json"}, &output, &diagnostics); err != nil {
		t.Fatalf("second engine install: %v\n%s", err, diagnostics.String())
	}
	var answer installedPackageAnswer
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil || answer.Folder != dir || answer.Providers == nil || len(answer.Providers) != 0 {
		t.Fatalf("answer %s (%v)", output.String(), err)
	}
}

// A package whose binding needs a provider program of its own and that
// brings none is refused with one sentence, before anything is written.
func TestEngineInstallRefusesAPackageWithoutAProvider(t *testing.T) {
	newInstallationDir(t)
	pkg := enginePackageFixture(t, "bare-engine", "cpu")
	entry, archive := catalogEntryFor(t, pkg, "bare-engine")
	account := withCatalogEntries(t, entry)
	root := withEnginePackagesRoot(t)

	var output, diagnostics bytes.Buffer
	err := engineInstall([]string{entry.Name, "--archive", archive}, &output, &diagnostics)
	if code := exitCode(err); code != oasetup.ExitRefusedCall {
		t.Fatalf("exit %d (%v)\n%s", code, err, diagnostics.String())
	}
	want := "Invented bare-engine 0.1.0 has no provider program. Install a version of it that has one."
	if !strings.Contains(diagnostics.String(), want) {
		t.Fatalf("diagnostics %q, want %q", diagnostics.String(), want)
	}
	for _, dir := range []string{account, root} {
		if names, _ := os.ReadDir(dir); len(names) != 0 {
			t.Fatalf("%s was written: %v", dir, names)
		}
	}
}

// releaseTableFor writes the installation's release table with one engine
// package row for archive at its release address, and makes engine install
// read it for release 0.9.1 with the address of the local file server at
// served.
func releaseTableFor(t *testing.T, entry engineCatalogEntry, archive, served string) {
	t.Helper()
	body, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	url := "https://github.com/openabstractions/redist/releases/download/v0.9.1/" + filepath.Base(archive)
	row := map[string]any{"name": entry.Name, "version": entry.Version, "file": filepath.Base(archive), "url": url,
		"sha256": sumOf(body), "bytes": len(body)}
	raw, err := json.Marshal(map[string]any{"release_tag": "v0.9.1", "integrations": []any{}, "engine_packages": []any{row}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), releases.InstalledTableName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	withReleaseTable(t, path)
	read := engineReleaseRow
	engineReleaseRow = func(name, version string) (releases.EnginePackageRow, bool) {
		row, ok := read(name, version)
		if ok {
			row.URL = served
		}
		return row, ok
	}
}

// withReleaseTable makes engine install read the table at path for release
// 0.9.1; "" is an installation without one.
func withReleaseTable(t *testing.T, path string) {
	t.Helper()
	savedRow, savedVersion := engineReleaseRow, releaseVersion
	t.Cleanup(func() { engineReleaseRow, releaseVersion = savedRow, savedVersion })
	releaseVersion = func() string { return "0.9.1" }
	engineReleaseRow = func(name, version string) (releases.EnginePackageRow, bool) {
		for _, row := range releases.EnginePackagesAt(path, "0.9.1") {
			if row.Name == name && row.Version == version {
				return row, true
			}
		}
		return releases.EnginePackageRow{}, false
	}
}

// rootEntry is a catalogue package that carries its provider, with its root
// zipped as the release names it.
func rootEntry(t *testing.T, name string) (engineCatalogEntry, string) {
	t.Helper()
	entry, archive := providerPackageArchive(t, name, nil)
	entry.Root, entry.Title = true, "OpenAbstractions for "+name
	named := filepath.Join(t.TempDir(), "OpenAbstractions-for-"+name+"-0.9.1.zip")
	if err := os.Rename(archive, named); err != nil {
		t.Fatal(err)
	}
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = "engine-bundle.zip", 1, strings.Repeat("0", 64)
	return entry, named
}

// A package root that the installation's release table lists comes through
// the runtime's Download service from its address, lands whole in the
// account's engine folder, and installation discovery reads its
// declaration. A download whose bytes differ from the row installs nothing.
func TestEngineInstallFetchesARootByThePin(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	_, declarations := newInstallationDir(t)
	entry, archive := rootEntry(t, "fetched")
	body, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	served := body
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, filepath.Base(archive), time.Time{}, bytes.NewReader(served))
	}))
	t.Cleanup(origin.Close)
	releaseTableFor(t, entry, archive, origin.URL+"/"+filepath.Base(archive))
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	account := withCatalogEntries(t, entry)
	withEnginePackagesRoot(t)

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	install := func() (string, string, error) {
		var output, diagnostics bytes.Buffer
		err := engineInstall([]string{entry.Name, "--json", "--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}, &output, &diagnostics)
		return output.String(), diagnostics.String(), err
	}
	changed := append([]byte(nil), body...)
	changed[len(changed)/2] ^= 1
	served = changed
	if _, diagnostics, err := install(); err == nil {
		t.Fatalf("a changed download installed:\n%s", diagnostics)
	}
	if _, err := os.Stat(filepath.Join(account, entry.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a changed download left a root: %v", err)
	}
	served = body
	output, diagnostics, err := install()
	if err != nil {
		t.Fatalf("engine install: %v\n%s", err, diagnostics)
	}
	var answer installedPackageAnswer
	want := filepath.Join(account, entry.Name)
	if err := json.Unmarshal([]byte(lastLine(output)), &answer); err != nil || answer.Folder != want || !slices.Equal(answer.Providers, []string{"fetched"}) {
		t.Fatalf("answer %s (%v), want folder %s", output, err, want)
	}
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	files := p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].Declaration.Name != "fetched" || files[0].PackageRoot != want {
		t.Fatalf("installation discovery read %+v", files)
	}
}

// Without a release table row, as in a preview, a root package installs from
// the file of its release name beside the command, by the pinned manifest
// inside; with no such file it says this version offers no download and
// writes nothing.
func TestEngineInstallWithoutARowTakesOnlyALocalRoot(t *testing.T) {
	newInstallationDir(t)
	entry, archive := rootEntry(t, "preview")
	withReleaseTable(t, filepath.Join(t.TempDir(), "absent.json"))
	account := withCatalogEntries(t, entry)
	withEnginePackagesRoot(t)
	var output, diagnostics bytes.Buffer
	err := engineInstall([]string{entry.Name}, &output, &diagnostics)
	if code := exitCode(err); code != exitPackageMissing {
		t.Fatalf("exit %d (%v)", code, err)
	}
	want := "This version of OpenAbstractions offers no download of OpenAbstractions for preview. Put OpenAbstractions-for-preview-0.9.1.zip beside it, or install OpenAbstractions-for-preview-0.9.1.msi."
	if !strings.Contains(diagnostics.String(), want) {
		t.Fatalf("diagnostics %q", diagnostics.String())
	}
	if _, err := os.Stat(account); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the account folder was written: %v", err)
	}
	diagnostics.Reset()
	if err := engineInstall([]string{entry.Name, "--archive", archive}, &output, &diagnostics); err != nil {
		t.Fatalf("engine install from the local root: %v\n%s", err, diagnostics.String())
	}
	if _, err := os.Stat(filepath.Join(account, entry.Name, packageDeclarationFile)); err != nil {
		t.Fatalf("no root written: %v", err)
	}
}
