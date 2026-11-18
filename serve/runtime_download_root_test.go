package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/listen"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

const explicitDownloadAccessAvailable = runtime.GOOS == "windows" || runtime.GOOS == "linux"

// downloadRootFlags executes downloads at root under a runtime endpoint of
// the test's own. The download executor names its resource service from it;
// these tests never reach that service.
func downloadRootFlags(root string) runtimeFlags {
	return runtimeFlags{jobRoot: root, executeDownloads: true, endpoint: listen.Endpoint(fmt.Sprintf("download-root-%d-%d", os.Getpid(), downloadRootSeq.Add(1)))}
}

var downloadRootSeq atomic.Int64

func TestConfiguredDownloadExecutorCreatesPrivateMissingFolders(t *testing.T) {
	if !explicitDownloadAccessAvailable {
		t.Skip("the local effective ACL owner is not available on this platform")
	}
	root := filepath.Join(t.TempDir(), "explicit jobs")
	options := downloadRootFlags(root)
	executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) { t.Error(err) })
	if err != nil || executor == nil {
		t.Fatalf("configure missing root: %v", err)
	}
	for _, name := range []string{"", "acceptance", "acceptance/requests", "jobs", "work", "results"} {
		if err := privatedir.CheckDir(filepath.Join(root, name)); err != nil {
			t.Errorf("configured folder %q isn't private: %v", name, err)
		}
	}
	if _, found, err := readDownloadProviderPin(root); err != nil || !found {
		t.Fatalf("provider binding was not pinned after validation: %v", err)
	}
}

func TestConfiguredDownloadExecutorKeepsSafeExistingFolders(t *testing.T) {
	if !explicitDownloadAccessAvailable {
		t.Skip("the local effective ACL owner is not available on this platform")
	}
	parent := filepath.Join(t.TempDir(), "private")
	if err := privatedir.Make(parent); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "explicit jobs")
	dirs := []string{"", "acceptance", "acceptance/requests", "work"}
	type folderState struct {
		info   fs.FileInfo
		access layout.Entry
	}
	before := map[string]folderState{}
	for _, name := range dirs {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "linux" {
			if err := os.Chmod(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		access, err := layout.Inspect(path)
		if err != nil {
			t.Fatal(err)
		}
		if action, refusal := layout.JudgeOwnerOnly(runtime.GOOS, access); refusal != nil || action != layout.Tighten {
			t.Fatalf("ordinary folder %q did not require a safe inheritance check: %v, %v", name, action, refusal)
		}
		before[name] = folderState{info, access}
	}
	retained := filepath.Join(root, "acceptance", "requests", "ordinary.txt")
	const contents = "keep this fixture file"
	if err := os.WriteFile(retained, []byte(contents), 0o666); err != nil {
		t.Fatal(err)
	}
	access, err := layout.Inspect(retained)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(access.Writers, layout.Other) {
		t.Skip("this process's ordinary child permissions allow other writers")
	}

	options := downloadRootFlags(root)
	executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) { t.Error(err) })
	if err != nil || executor == nil {
		t.Fatalf("configure existing safe root: %v", err)
	}
	for name, original := range before {
		path := filepath.Join(root, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		access, err := layout.Inspect(path)
		if err != nil || !os.SameFile(info, original.info) || info.Mode() != original.info.Mode() || !reflect.DeepEqual(access, original.access) {
			t.Errorf("configuration changed existing access or identity at %q: %v", name, err)
		}
	}
	if got, err := os.ReadFile(retained); err != nil || string(got) != contents {
		t.Fatalf("configuration changed the existing acceptance file: %q, %v", got, err)
	}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(entry.Name(), ".oa-download-probe-") {
			t.Errorf("configuration left its probe at %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"jobs", "results"} {
		if err := privatedir.CheckDir(filepath.Join(root, name)); err != nil {
			t.Errorf("new folder %q isn't private: %v", name, err)
		}
	}
	want := downloadProviderConfig{Backend: downloadBackendNative}
	if got, found, err := readDownloadProviderPin(root); err != nil || !found || got != want {
		t.Fatalf("configured provider binding = %+v, found %t, %v", got, found, err)
	}
}

func TestConfiguredDownloadExecutorRefusesInvalidAcceptanceBeforeCreatingAnything(t *testing.T) {
	if !explicitDownloadAccessAvailable {
		t.Skip("the local effective ACL owner is not available on this platform")
	}
	root := filepath.Join(t.TempDir(), "explicit jobs")
	acceptance := filepath.Join(root, "acceptance")
	for _, path := range []string{root, acceptance} {
		if err := privatedir.Make(path); err != nil {
			t.Fatal(err)
		}
	}
	invalid := filepath.Join(acceptance, "requests")
	retained := []byte("ordinary fixture file")
	if err := os.WriteFile(invalid, retained, 0o600); err != nil {
		t.Fatal(err)
	}
	options := downloadRootFlags(root)
	executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) { t.Error(err) })
	if executor != nil || err == nil || err.Error() != "OpenAbstractions couldn't check this jobs folder: "+invalid {
		t.Fatalf("configured invalid acceptance: %v, %v", executor, err)
	}
	for _, name := range []string{downloadProviderFile, "acceptance/host.lock", "jobs", "work", "results"} {
		if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("configuration changed %q: %v", name, err)
		}
	}
	got, err := os.ReadFile(invalid)
	if err != nil || string(got) != string(retained) {
		t.Fatalf("configuration changed the existing acceptance file: %q, %v", got, err)
	}
}

func TestConfiguredDownloadExecutorRefusesExplicitMacRootsWithoutEffects(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the explicit-root refusal is the macOS startup result")
	}
	for _, shape := range []string{"existing", "missing", "linked", "unreadable"} {
		t.Run(shape, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "explicit jobs")
			fixture := root
			switch shape {
			case "missing":
				root = filepath.Join(parent, "missing parent", "explicit jobs")
			case "linked":
				fixture = filepath.Join(parent, "existing jobs")
			}
			if shape != "missing" {
				for _, item := range []string{"acceptance/requests/ordinary.txt", "work/retained.part", "results/retained.data"} {
					path := filepath.Join(fixture, item)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(item), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if shape == "linked" {
				if err := os.Symlink(fixture, root); err != nil {
					t.Fatal(err)
				}
			}
			before := observeDownloadRootFixture(t, parent)
			var originalMode fs.FileMode
			if shape == "unreadable" {
				originalMode = before[root].info.Mode().Perm()
				if err := os.Chmod(root, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(root, originalMode); err != nil {
						t.Error(err)
					}
				})
			}
			options := downloadRootFlags(root)
			executor, err := configuredDownloadExecutor(t.Context(), options, false, func(err error) {
				t.Errorf("refusal entered later startup work: %v", err)
			})
			if executor != nil || err == nil || err.Error() != "OpenAbstractions couldn't check this jobs folder: "+root {
				t.Fatalf("configured explicit macOS root: %v, %v", executor, err)
			}
			if shape == "unreadable" {
				if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0 {
					t.Fatalf("refusal changed the root's access: %v, %v", info, err)
				}
				if err := os.Chmod(root, originalMode); err != nil {
					t.Fatal(err)
				}
			}
			after := observeDownloadRootFixture(t, parent)
			if len(after) != len(before) {
				t.Fatalf("refusal changed the number of entries: before %d, after %d", len(before), len(after))
			}
			for path, entry := range before {
				current, found := after[path]
				if !found || !os.SameFile(entry.info, current.info) || entry.info.Mode() != current.info.Mode() ||
					!entry.info.ModTime().Equal(current.info.ModTime()) || entry.data != current.data {
					t.Errorf("refusal changed %q", path)
				}
			}
		})
	}
}

type downloadRootFixtureEntry struct {
	info fs.FileInfo
	data string
}

func observeDownloadRootFixture(t *testing.T, parent string) map[string]downloadRootFixtureEntry {
	t.Helper()
	entries := make(map[string]downloadRootFixtureEntry)
	if err := filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var info fs.FileInfo
		if runtime.GOOS == "windows" && entry.IsDir() {
			// Directory enumeration can retain a timestamp from before fixture setup.
			dir, openErr := os.Open(path)
			if openErr != nil {
				return openErr
			}
			info, err = dir.Stat()
			err = errors.Join(err, dir.Close())
		} else {
			info, err = entry.Info()
		}
		if err != nil {
			return err
		}
		observation := downloadRootFixtureEntry{info: info}
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			observation.data = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			observation.data = target
		}
		entries[path] = observation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestConfiguredDownloadExecutorKeepsManagedStartup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "managed jobs")
	options := downloadRootFlags(root)
	executor, err := configuredDownloadExecutor(t.Context(), options, true, func(err error) { t.Error(err) })
	if err != nil || executor == nil {
		t.Fatalf("configure managed jobs: %v", err)
	}
	want := downloadProviderConfig{Backend: downloadBackendNative}
	if got, found, err := readDownloadProviderPin(root); err != nil || !found || got != want {
		t.Fatalf("managed provider binding = %+v, found %t, %v", got, found, err)
	}
}

func TestManagedDownloadFilesKeepOwnerOnlyWriters(t *testing.T) {
	if !explicitDownloadAccessAvailable {
		t.Skip("the managed writer witness requires the Windows or Linux access classifier")
	}
	const body = "managed Download fixture"
	root, err := managedJobRoot(privateTestState(t))
	if err != nil {
		t.Fatal(err)
	}
	options := downloadRootFlags(root)
	executor, err := configuredDownloadExecutor(t.Context(), options, true, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	lease, err := acceptanceprovider.AcquireHost(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lease.Close(); err != nil {
			t.Error(err)
		}
	})
	provider, err := acceptanceprovider.OpenManaged(root, executor)
	if err != nil {
		t.Fatal(err)
	}

	// The stream opens its actual work file before it reads the source. Observe
	// the file while the response is still withheld, before delivery moves it.
	var partial string
	bound := make(chan struct{})
	workAccess := make(chan error, 1)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-bound:
		case <-r.Context().Done():
			return
		}
		select {
		case workAccess <- inspectManagedDownloadFile(partial):
		default:
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(source.Close)
	const scope = "managed-writer-fixture"
	caller := provider.Bind(scope)
	history, err := caller.GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	identity := api.RequestIdentity{Key: "download", HistoryEpoch: history.HistoryEpoch}
	input := request.Encode(&request.Request{Artifact: request.Artifact{Size: int64(len(body))},
		Sources: []request.Source{{Scheme: "http", Locator: source.URL}}})
	accepted, err := caller.Submit(api.Submission{Identity: identity, Kind: download.Kind, Spec: input})
	if err != nil || accepted.Receipt == nil || accepted.Receipt.OperationID == "" {
		t.Fatalf("submit managed download: %+v, %v", accepted, err)
	}
	id := accepted.Receipt.OperationID
	partial = filepath.Join(root, "work", id)
	close(bound)

	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- provider.Execute(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "managed download fixture"); err != nil && !errors.Is(err, ctx.Err()) {
			t.Error(err)
		}
	})
	operations := provider.BindOperations(scope)
	for cursor := ""; ; {
		if err := ctx.Err(); err != nil {
			t.Fatalf("managed download did not complete: %v", err)
		}
		observed, err := operations.FollowWork(identity, cursor, runtimeTestBudgetMillis(t, time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if snap := observed.Snapshot; snap != nil {
			if snap.State == api.WorkStateComplete {
				break
			}
			if snap.State == api.WorkStateFailed || snap.State == api.WorkStateCancelled {
				t.Fatalf("managed download ended before delivery: %+v", snap)
			}
		}
		cursor = observed.Next
	}
	select {
	case err := <-workAccess:
		if err != nil {
			t.Errorf("managed work file: %v", err)
		}
	default:
		t.Error("the source never observed the managed work file")
	}
	final := filepath.Join(root, "results", id)
	if err := inspectManagedDownloadFile(final); err != nil {
		t.Errorf("managed result file: %v", err)
	}
	if got, err := os.ReadFile(final); err != nil || string(got) != body {
		t.Fatalf("managed result bytes: %q, %v", got, err)
	}
}

func inspectManagedDownloadFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	entry, err := layout.Inspect(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !entry.Exists || entry.Dir || entry.Link {
		return fmt.Errorf("%s is not an ordinary managed file", path)
	}
	// Apply STO-L9's owner and writers decision to the observed regular file.
	entry.Dir = true
	if _, refusal := layout.JudgeOwnerOnly(runtime.GOOS, entry); refusal != nil {
		return refusal
	}
	return nil
}
