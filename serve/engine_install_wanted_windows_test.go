//go:build windows

package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// closingOutput is a command's output whose reader goes away after the first
// progress line: that write and every later one fail.
type closingOutput struct {
	mu       sync.Mutex
	got      bytes.Buffer
	closed   bool
	progress chan struct{}
	seen     func()
}

func (c *closingOutput) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, errors.New("the pipe is being closed")
	}
	c.got.Write(p)
	var line progressLine
	if json.Unmarshal(bytes.TrimSpace(p), &line) == nil && line.State != "" {
		c.closed = true
		if c.seen != nil {
			c.seen()
		}
		close(c.progress)
		return 0, errors.New("the pipe is being closed")
	}
	return len(p), nil
}

// releaseRows makes engine install read a release table row for each root
// archive, at the address addresses gives at the time of the call.
func releaseRows(t *testing.T, archives map[string]string, addresses func(name string) string) {
	t.Helper()
	savedRow, savedVersion := engineReleaseRow, releaseVersion
	t.Cleanup(func() { engineReleaseRow, releaseVersion = savedRow, savedVersion })
	releaseVersion = func() string { return "0.9.1" }
	engineReleaseRow = func(name, version string) (releases.EnginePackageRow, bool) {
		archive, ok := archives[name]
		if !ok {
			return releases.EnginePackageRow{}, false
		}
		body, err := os.ReadFile(archive)
		if err != nil {
			return releases.EnginePackageRow{}, false
		}
		return releases.EnginePackageRow{Name: name, Version: version, File: filepath.Base(archive), URL: addresses(name),
			SHA256: sumOf(body), Bytes: int64(len(body))}, true
	}
}

// lastLine is the answer line of engine install --json output.
func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return lines[len(lines)-1]
}

// Setup's download step through the person's runtime: engine install
// records the wanted package before it submits, writes progress lines, and
// goes on when its output closes midway; the root is placed and declared and
// the record is gone. A second run downloads nothing. A cancelled download
// drops the record, so nothing starts again by itself. With no internet the
// record stays, and engine install --wanted installs it once the address
// answers. A changed archive byte and a changed manifest are each refused
// with no root left.
func TestSetupDownloadThroughOAOutlivesItsOutput(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	_, declarations := newInstallationDir(t)
	entry, archive := rootEntry(t, "fetched")
	later, laterArchive := rootEntry(t, "later")
	tampered, pinnedArchive := rootEntry(t, "tampered")
	// The tampered root's served archive carries a manifest other than the
	// pinned one; the release row pins that archive's bytes.
	_, changedArchive := providerPackageArchive(t, "tampered", map[string][]byte{
		enginePackageManifest: append(zipFile(t, pinnedArchive, enginePackageManifest), ' ')})
	tamperedArchive := filepath.Join(t.TempDir(), filepath.Base(pinnedArchive))
	if err := os.Rename(changedArchive, tamperedArchive); err != nil {
		t.Fatal(err)
	}
	bodies := map[string][]byte{}
	for _, a := range []string{archive, laterArchive, tamperedArchive} {
		bodies[filepath.Base(a)] = readBytes(t, a)
	}
	var hits atomic.Int64
	var mode atomic.Value // "whole", "changed", "hold"
	mode.Store("whole")
	arrived := make(chan struct{}, 4)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		name := filepath.Base(r.URL.Path)
		served := bodies[name]
		switch mode.Load() {
		case "changed":
			served = slices.Clone(served)
			served[len(served)/2] ^= 1
		case "hold":
			select {
			case arrived <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(served)))
			w.WriteHeader(http.StatusOK)
			w.Write(served[:len(served)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(served))
	}))
	t.Cleanup(origin.Close)
	offline, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	offlineURL := "http://" + offline.Addr().String() + "/"
	offline.Close()
	online := atomic.Bool{}
	releaseRows(t, map[string]string{"fetched": archive, "later": laterArchive, "tampered": tamperedArchive}, func(name string) string {
		file := "OpenAbstractions-for-" + name + "-0.9.1.zip"
		if name == "later" && !online.Load() {
			return offlineURL + file
		}
		return origin.URL + "/" + file
	})
	account := withCatalogEntries(t, entry, later, tampered)
	withEnginePackagesRoot(t)
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	runtimeArgs := []string{"--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}
	install := func(output io.Writer, args ...string) (string, error) {
		var diagnostics bytes.Buffer
		err := engineInstall(append(append(args, "--json"), runtimeArgs...), output, &diagnostics)
		return diagnostics.String(), err
	}
	record := func(name string) bool {
		path, _ := wantedPath(account, name)
		_, err := os.Stat(path)
		return err == nil
	}
	rootAt := func(name string) bool {
		_, err := os.Stat(filepath.Join(account, name))
		return err == nil
	}

	// A changed archive byte and a changed manifest are refused.
	mode.Store("changed")
	if diagnostics, err := install(io.Discard, "fetched"); err == nil {
		t.Fatalf("a changed download installed:\n%s", diagnostics)
	}
	if rootAt("fetched") {
		t.Fatal("a changed download left a root")
	}
	mode.Store("whole")
	if diagnostics, err := install(io.Discard, "tampered"); err == nil {
		t.Fatalf("a root with another manifest installed:\n%s", diagnostics)
	}
	if rootAt("tampered") {
		t.Fatal("a root with another manifest was left")
	}
	dropWanted(account, "fetched")
	dropWanted(account, "tampered")

	// A cancelled download drops the record.
	mode.Store("hold")
	done := make(chan error, 1)
	go func() {
		_, err := install(io.Discard, "fetched")
		done <- err
	}()
	select {
	case <-arrived:
	case <-t.Context().Done():
		t.Fatal("the download never reached the origin")
	}
	if !record("fetched") {
		t.Fatal("no wanted record while the download runs")
	}
	cancelOperationOf(t, runtimeArgs, filepath.Base(archive))
	if err := <-done; err == nil || !jobCancelled(err) {
		t.Fatalf("a cancelled download answered %v", err)
	}
	if record("fetched") || rootAt("fetched") || slices.Contains(wantedPackages(account), "fetched") {
		t.Fatal("a cancelled download kept its record or left a root")
	}

	// The output closes at the first progress line; the command goes on and
	// places the root.
	mode.Store("whole")
	out := &closingOutput{progress: make(chan struct{})}
	out.seen = func() {
		if !record("fetched") {
			t.Error("no wanted record when the first progress line came")
		}
	}
	if diagnostics, err := install(out, "fetched"); err != nil {
		t.Fatalf("engine install after its output closed: %v\n%s", err, diagnostics)
	}
	if !rootAt("fetched") || record("fetched") {
		t.Fatalf("after the download: root %v, record %v", rootAt("fetched"), record("fetched"))
	}
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	if files := p.readPackageDeclarations(nil, nil, nil); !slices.ContainsFunc(files, func(f providerFile) bool {
		return f.Declaration.Name == "fetched" && f.PackageRoot == filepath.Join(account, "fetched")
	}) {
		t.Fatalf("installation discovery read %+v", files)
	}

	// A second run downloads nothing.
	mode.Store("whole")
	before := hits.Load()
	var second bytes.Buffer
	if diagnostics, err := install(&second, "fetched"); err != nil {
		t.Fatalf("second engine install: %v\n%s", err, diagnostics)
	}
	var answer installedPackageAnswer
	if err := json.Unmarshal([]byte(lastLine(second.String())), &answer); err != nil || answer.Folder != filepath.Join(account, "fetched") {
		t.Fatalf("second answer %s (%v)", second.String(), err)
	}
	if hits.Load() != before {
		t.Fatalf("the second run reached the origin %d times", hits.Load()-before)
	}

	// With no internet the record stays; --wanted installs it later.
	// The Download service waits for the network; this run's budget ends
	// while the job waits.
	if diagnostics, err := install(io.Discard, "later", "--timeout", "3s"); err == nil {
		t.Fatalf("an offline download installed:\n%s", diagnostics)
	}
	if !slices.Contains(wantedPackages(account), "later") || rootAt("later") {
		t.Fatal("an offline download dropped its record or left a root")
	}
	online.Store(true)
	var wanted bytes.Buffer
	if diagnostics, err := install(&wanted, "--wanted"); err != nil {
		t.Fatalf("engine install --wanted: %v\n%s", err, diagnostics)
	}
	if !rootAt("later") || record("later") {
		t.Fatalf("--wanted: root %v, record %v\n%s", rootAt("later"), record("later"), wanted.String())
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// zipFile is the bytes of the file name inside the ZIP archive.
func zipFile(t *testing.T, archive, name string) []byte {
	t.Helper()
	r, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f, err := r.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// cancelOperationOf cancels this caller's running download job labelled
// with file, as the Downloads page's cancel does, and answers its operation.
func cancelOperationOf(t *testing.T, runtimeArgs []string, file string) string {
	t.Helper()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for t.Context().Err() == nil {
		var listed, diagnostics bytes.Buffer
		if err := jobsCommand(append([]string{"list", "--json"}, runtimeArgs...), &listed, &diagnostics); err != nil {
			t.Fatalf("jobs list: %v\n%s", err, diagnostics.String())
		}
		var document struct {
			Snapshots []jsonSnapshot `json:"snapshots"`
		}
		if err := json.Unmarshal(listed.Bytes(), &document); err != nil {
			t.Fatal(err)
		}
		for _, s := range document.Snapshots {
			if strings.Contains(s.Label, strings.TrimSuffix(file, ".zip")) && s.Progress.Done > 0 {
				if err := jobsCommand(append([]string{"cancel", s.Receipt.OperationID}, runtimeArgs...), io.Discard, &diagnostics); err != nil {
					t.Fatalf("jobs cancel: %v\n%s", err, diagnostics.String())
				}
				return s.Receipt.OperationID
			}
		}
		select {
		case <-t.Context().Done():
		case <-poll.C:
		}
	}
	t.Fatal("the download job never showed progress")
	return ""
}

// A registration waiting for its program names the catalogue package whose
// offers hold one of its models; a served one names none.
func TestWaitingRegistrationNamesItsCataloguePackage(t *testing.T) {
	var entry engineCatalogEntry
	entry.Name = "invented-chat"
	entry.Offers = append(entry.Offers, struct {
		Model string `json:"model"`
		Title string `json:"title"`
		Files []struct {
			Name     string `json:"name"`
			Artifact struct {
				Digest string `json:"digest"`
			} `json:"artifact"`
		} `json:"files"`
	}{Model: "Invented-7B"})
	withCatalogEntries(t, entry)
	list := wire.DeclarationList{Declarations: []wire.DeclarationState{
		{Declaration: wire.Declaration{Name: "modelhost", Models: []string{"invented-7b"}}, Why: "program:missing"},
		{Declaration: wire.Declaration{Name: "served", Models: []string{"Invented-7B"}}},
	}}
	if got := waitingPackages(list); !slices.Equal(got, []string{"invented-chat"}) {
		t.Fatalf("waiting packages %q", got)
	}
	list.Declarations = list.Declarations[1:]
	if got := waitingPackages(list); len(got) != 0 {
		t.Fatalf("a served registration named %q", got)
	}
}

// A root the account holds at the catalogue's current pin stands over the
// installation's root at an earlier pin, for engine install and for
// installation discovery; at the same pin the installation's root wins.
func TestNewestCatalogueRootWins(t *testing.T) {
	tools, declarations := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	protected := filepath.Join(tools, enginePackagesDir)
	staged, err := writePackageRoot(entry, archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(protected, 0o700); err != nil {
		t.Fatal(err)
	}
	machine := filepath.Join(protected, "invented")
	if err := os.Rename(staged, machine); err != nil {
		t.Fatal(err)
	}
	own, err := writePackageRoot(entry, archive, account)
	if err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	read := func() []string {
		var roots []string
		for _, f := range p.readPackageDeclarations(nil, nil, nil) {
			roots = append(roots, f.PackageRoot)
		}
		return roots
	}
	if dir, _ := installedPackageRoot(entry, protected, account); dir != machine {
		t.Fatalf("at the same pin engine install found %s, want %s", dir, machine)
	}
	if roots := read(); !slices.Equal(roots, []string{machine}) {
		t.Fatalf("at the same pin discovery read %q", roots)
	}
	// A later catalogue pins the account's manifest; the machine copy's is earlier.
	if err := os.WriteFile(filepath.Join(machine, enginePackageManifest), append(zipFile(t, archive, enginePackageManifest), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	_, machineSum, _ := rootManifest(machine)
	newer := entry
	newer.EarlierManifestSHA256 = []string{machineSum}
	engineCatalog[len(engineCatalog)-1] = newer
	// The account program has standing while it holds the archive's bytes.
	program := filepath.Join(own, "invented-provider.exe")
	original := readBytes(t, program)
	savedImage := standingPackageImage
	t.Cleanup(func() { standingPackageImage = savedImage })
	standingPackageImage = func(candidate string, protected bool) bool {
		if protected || !identity.SamePathName(candidate, program) {
			return protected
		}
		got, err := os.ReadFile(candidate)
		return err == nil && bytes.Equal(got, original)
	}
	if dir, _ := installedPackageRoot(newer, protected, account); dir != own {
		t.Fatalf("engine install found %s, want the newer account root %s", dir, own)
	}
	if roots := read(); !slices.Equal(roots, []string{own}) {
		t.Fatalf("discovery read %q, want the newer account root", roots)
	}
	// A newer account root that is not whole, or whose program lost its
	// standing, leaves the installation's root standing.
	offers := filepath.Join(own, packageOffersFile)
	for _, damage := range []struct {
		name          string
		change, undo  func()
		discoveryRead bool
	}{
		{"a models.json the manifest does not pin",
			func() { os.WriteFile(offers, []byte("[]"), 0o600) }, func() { os.Remove(offers) }, true},
		{"a changed program",
			func() { os.WriteFile(program, append(slices.Clone(original), 0), 0o700) },
			func() { os.WriteFile(program, original, 0o700) }, true},
		{"a missing program",
			func() { os.Remove(program) }, func() { os.WriteFile(program, original, 0o700) }, false},
	} {
		damage.change()
		if dir, _ := installedPackageRoot(newer, protected, account); dir != machine {
			t.Errorf("%s: engine install found %s, want the installation's root", damage.name, dir)
		}
		if roots := read(); !slices.Contains(roots, machine) {
			t.Errorf("%s: discovery read %q, want the installation's root", damage.name, roots)
		}
		damage.undo()
	}
	if dir, _ := installedPackageRoot(newer, protected, account); dir != own {
		t.Fatalf("after the repairs engine install found %s, want the account root", dir)
	}
}

// A download retried after a cancel, whose origin now serves changed bytes,
// ends with the digest refusal and leaves no root.
func TestRetryAfterCancelRefusesChangedBytes(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	newInstallationDir(t)
	entry, archive := rootEntry(t, "fetched")
	body := readBytes(t, archive)
	var mode atomic.Value // "hold", "changed"
	mode.Store("hold")
	arrived := make(chan struct{}, 4)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served := body
		if mode.Load() == "hold" {
			select {
			case arrived <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(served)))
			w.WriteHeader(http.StatusOK)
			w.Write(served[:len(served)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		served = slices.Clone(served)
		served[len(served)/2] ^= 1
		http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(served))
	}))
	t.Cleanup(origin.Close)
	releaseRows(t, map[string]string{"fetched": archive}, func(name string) string {
		return origin.URL + "/OpenAbstractions-for-" + name + "-0.9.1.zip"
	})
	account := withCatalogEntries(t, entry)
	withEnginePackagesRoot(t)
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	runtimeArgs := []string{"--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}
	install := func() (string, error) {
		var diagnostics bytes.Buffer
		err := engineInstall(append([]string{"fetched", "--json"}, runtimeArgs...), io.Discard, &diagnostics)
		return diagnostics.String(), err
	}

	done := make(chan error, 1)
	go func() {
		_, err := install()
		done <- err
	}()
	select {
	case <-arrived:
	case <-t.Context().Done():
		t.Fatal("the download never reached the origin")
	}
	cancelOperationOf(t, runtimeArgs, filepath.Base(archive))
	if err := <-done; err == nil || !jobCancelled(err) {
		t.Fatalf("a cancelled download answered %v", err)
	}

	mode.Store("changed")
	diagnostics, err := install()
	if err == nil {
		t.Fatalf("changed bytes installed:\n%s", diagnostics)
	}
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code == oasetup.ExitNotResolved {
		t.Fatalf("changed bytes answered %v\n%s", err, diagnostics)
	}
	if _, err := os.Stat(filepath.Join(account, "fetched")); err == nil {
		t.Fatal("changed bytes left a root")
	}
}

// engine install --wanted downloads its packages side by side: a package
// whose origin holds its bytes keeps no other from finishing, and each
// package writes its own progress lines.
func TestWantedPackagesFinishSideBySide(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	newInstallationDir(t)
	held, heldArchive := rootEntry(t, "aheld")
	served, servedArchive := rootEntry(t, "served")
	bodies := map[string][]byte{filepath.Base(heldArchive): readBytes(t, heldArchive), filepath.Base(servedArchive): readBytes(t, servedArchive)}
	release := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if name == filepath.Base(heldArchive) {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(bodies[name]))
	}))
	t.Cleanup(origin.Close)
	releaseRows(t, map[string]string{"aheld": heldArchive, "served": servedArchive}, func(name string) string {
		return origin.URL + "/OpenAbstractions-for-" + name + "-0.9.1.zip"
	})
	account := withCatalogEntries(t, held, served)
	withEnginePackagesRoot(t)
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	recordWanted(account, "aheld")
	recordWanted(account, "served")
	runtimeArgs := []string{"--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}
	var output syncBuffer
	done := make(chan error, 1)
	go func() {
		var diagnostics bytes.Buffer
		err := engineInstall(append([]string{"--wanted", "--json"}, runtimeArgs...), &output, &diagnostics)
		if err != nil {
			t.Log(diagnostics.String())
		}
		done <- err
	}()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(filepath.Join(account, "served")); err == nil {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("the served package waited for the held one")
		case <-poll.C:
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("engine install --wanted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(account, "aheld")); err != nil || slices.Contains(wantedPackages(account), "aheld") {
		t.Fatalf("the held package: root %v, records %q", err, wantedPackages(account))
	}
	states := map[string][]string{}
	for line := range strings.SplitSeq(output.String(), "\n") {
		var p progressLine
		if json.Unmarshal([]byte(line), &p) == nil && p.State != "" {
			states[p.Package] = append(states[p.Package], p.State)
		}
	}
	for _, pkg := range []string{"aheld", "served"} {
		if len(states[pkg]) == 0 {
			t.Fatalf("no progress lines for %s in\n%s", pkg, output.String())
		}
		for i := 1; i < len(states[pkg]); i++ {
			if states[pkg][i] == states[pkg][i-1] && states[pkg][i] != "running" {
				t.Fatalf("%s repeats state %s: %q", pkg, states[pkg][i], states[pkg])
			}
		}
	}
}

// syncBuffer is a buffer that takes writes from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// Two runs that place the same pinned root at once both answer the one
// root and leave no staging folder.
func TestTwoRunsPlaceOneRoot(t *testing.T) {
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	start := make(chan struct{})
	var runs sync.WaitGroup
	answers := make([]string, 2)
	errs := make([]error, 2)
	for i := range answers {
		runs.Go(func() {
			<-start
			answers[i], errs[i] = writePackageRoot(entry, archive, account)
		})
	}
	close(start)
	runs.Wait()
	for i := range answers {
		if errs[i] != nil || answers[i] != filepath.Join(account, "invented") {
			t.Fatalf("run %d answered %s, %v", i, answers[i], errs[i])
		}
	}
	entries, err := os.ReadDir(account)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".invented") {
			t.Fatalf("a staging folder %s was left", e.Name())
		}
	}
}

// A download cancelled while no command follows it stays cancelled: the next
// engine install --wanted drops the record and asks the origin nothing. An
// elevated engine install downloads nothing.
func TestWantedKeepsACancel(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	newInstallationDir(t)
	entry, archive := rootEntry(t, "fetched")
	body := readBytes(t, archive)
	var hits atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(origin.Close)
	releaseRows(t, map[string]string{"fetched": archive}, func(name string) string {
		return origin.URL + "/OpenAbstractions-for-" + name + "-0.9.1.zip"
	})
	account := withCatalogEntries(t, entry)
	withEnginePackagesRoot(t)
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	runtimeArgs := []string{"--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}
	install := func(args ...string) (string, error) {
		var diagnostics bytes.Buffer
		err := engineInstall(append(append(args, "--json"), runtimeArgs...), io.Discard, &diagnostics)
		return diagnostics.String(), err
	}

	savedElevated := installElevated
	t.Cleanup(func() { installElevated = savedElevated })
	installElevated = func() bool { return true }
	if diagnostics, err := install("fetched"); err == nil || hits.Load() != 0 {
		t.Fatalf("an elevated engine install answered %v after %d requests\n%s", err, hits.Load(), diagnostics)
	}
	installElevated = func() bool { return false }

	// The command's budget ends while the origin holds the bytes; the job
	// goes on with no command following it.
	if diagnostics, err := install("fetched", "--timeout", "3s"); err == nil {
		t.Fatalf("a held download installed:\n%s", diagnostics)
	}
	// The job ends cancelled before any command looks again.
	operation := cancelOperationOf(t, runtimeArgs, filepath.Base(archive))
	jobsCommand(append([]string{"wait", operation}, runtimeArgs...), io.Discard, io.Discard)
	if !slices.Contains(wantedPackages(account), "fetched") {
		t.Fatal("the record went while no command followed the job")
	}
	before := hits.Load()
	install("--wanted")
	if slices.Contains(wantedPackages(account), "fetched") || hits.Load() != before {
		t.Fatalf("after the cancel --wanted kept the record %v or asked the origin %d times",
			slices.Contains(wantedPackages(account), "fetched"), hits.Load()-before)
	}
}

// A run that finds an earlier root in place, and whose final rename loses to
// another run that placed the same pinned root, answers that root and leaves
// no staging or set-aside folder.
func TestRootPlacedByAnotherRunDuringTheSwapStands(t *testing.T) {
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	final := filepath.Join(account, "invented")
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "earlier.txt"), []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	placed, err := writePackageRoot(entry, archive, other)
	if err != nil {
		t.Fatal(err)
	}
	saved := renamePackageRoot
	t.Cleanup(func() { renamePackageRoot = saved })
	renamePackageRoot = func(from, to string) error {
		if to == final && strings.HasPrefix(filepath.Base(from), ".invented-") && !strings.Contains(filepath.Base(from), "-old-") {
			// The other run's root lands first.
			if err := saved(placed, final); err != nil {
				t.Fatal(err)
			}
		}
		return saved(from, to)
	}
	got, err := writePackageRoot(entry, archive, account)
	if err != nil || got != final {
		t.Fatalf("the run answered %s, %v", got, err)
	}
	entries, err := os.ReadDir(account)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "invented" {
			t.Fatalf("%s was left", e.Name())
		}
	}
}
