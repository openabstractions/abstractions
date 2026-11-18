package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// applicationDirectoryFake is an in-memory applications directory: Register
// adds an entry under a free name and updates the same program's entry, as
// the Applications service does; another program's name is a conflict.
// Remove deletes one.
type applicationDirectoryFake struct {
	entries   map[string]fwire.ApplicationDescriptor
	registers int
	removes   int
	// identity names entries whose program image changed: the same path
	// registering again meets conflict "identity" (serve's pin rule).
	identity map[string]bool
	// removed names apps the person removed: Register reads forbidden
	// reason removed.
	removed map[string]bool
}

func (f *applicationDirectoryFake) Register(_ context.Context, d fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
	f.registers++
	if f.removed[d.Name] {
		return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeForbidden, Reason: "removed"}, nil
	}
	if existing, ok := f.entries[d.Name]; ok && existing.Program != d.Program {
		return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeConflict}, nil
	}
	if _, ok := f.entries[d.Name]; ok && f.identity[d.Name] {
		return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeConflict, Reason: "identity"}, nil
	}
	f.entries[d.Name] = d
	return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied}, nil
}

func (f *applicationDirectoryFake) Remove(_ context.Context, name string) (fwire.ApplicationChange, error) {
	f.removes++
	if _, ok := f.entries[name]; !ok {
		return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeUnknown}, nil
	}
	delete(f.entries, name)
	return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied}, nil
}

func (f *applicationDirectoryFake) Observe(context.Context, string, int64) (fwire.ApplicationPage, error) {
	page := fwire.ApplicationPage{Outcome: fwire.ApplicationOutcomePage}
	for _, d := range f.entries {
		page.Applications = append(page.Applications, fwire.ApplicationEntry{Descriptor: d})
	}
	return page, nil
}

func (f *applicationDirectoryFake) Activate(context.Context, string) (fwire.ApplicationActivationResult, error) {
	return fwire.ApplicationActivationResult{}, nil
}

const applicationTestKey = "app-test-key"

// applicationTestPublisher stands in for the program's signature check.
const applicationTestPublisher = "Publisher: Example Corp, verified by its signature."

// applicationTestDirs holds each test's application folder: the folder its
// manifest is written to, which the manifest's program must lie in ({app}).
var applicationTestDirs sync.Map

func applicationTestDir(t *testing.T) string {
	if dir, ok := applicationTestDirs.Load(t); ok {
		return dir.(string)
	}
	dir := t.TempDir()
	applicationTestDirs.Store(t, dir)
	t.Cleanup(func() { applicationTestDirs.Delete(t) })
	return dir
}

func applicationTestProgram(t *testing.T) string {
	return filepath.Join(applicationTestDir(t), "example", "example.exe")
}

func writeApplicationManifest(t *testing.T, text string) string {
	path := filepath.Join(applicationTestDir(t), "manifest.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func manifestText(program, title string) string {
	raw, _ := json.Marshal(map[string]any{"name": "example", "program": program, "title": title,
		"activation": map[string]any{"arguments": []string{"--serve", "<b>"}, "readiness_timeout_ms": 1000,
			"readiness": map[string]string{"name": "ready", "protocol": "example", "contract": "example/ready@1"}}})
	return string(raw)
}

// applicationRequestsFor are a test's own removal facts: no Setup folder or
// Setup program for any app.
func applicationRequestsFor(t *testing.T) applicationRequestRecords {
	return applicationRequestRecords{appFolder: func(string) string { return "" }, setupProgram: func(string) string { return "" }}
}

// applicationPanel is a Panel over apps.
func applicationPanel(t *testing.T, apps setupApplications) (*servicePanel, http.Handler) {
	t.Helper()
	p := &servicePanel{setupApps: apps, appRequests: applicationRequestsFor(t)}
	return p, p.handler(applicationTestKey)
}

func applicationCall(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "127.0.0.1"
	req.Header.Set("X-Panel-Key", applicationTestKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMalformedManifestIsRefusedBeforeAnyPage(t *testing.T) {
	program := applicationTestProgram(t)
	for name, text := range map[string]string{
		"unknown field":   strings.TrimSuffix(manifestText(program, "Example"), "}") + `,"icon":"x"}`,
		"relative":        manifestText("example.exe", "Example"),
		"not json":        "{",
		"empty title":     manifestText(program, ""),
		"duplicate title": strings.TrimSuffix(manifestText(program, "Example"), "}") + `,"title":"Other"}`,
	} {
		if request, page, err := parseApplicationStart(t.Context(), writeApplicationManifest(t, text), "", "overview"); err == nil {
			t.Errorf("%s: accepted as %q %+v", name, page, request)
		}
	}
	if _, _, err := parseApplicationStart(t.Context(), filepath.Join(t.TempDir(), "absent.json"), "", "overview"); err == nil {
		t.Error("a missing manifest file was accepted")
	}
	if _, _, err := parseApplicationStart(t.Context(), "", "Not A Name", "overview"); err == nil {
		t.Error("a malformed removal name was accepted")
	}
	if _, _, err := parseApplicationStart(t.Context(), "", "", "register-application"); err == nil {
		t.Error("the application page opened with nothing to show")
	}
}

// A page named for an installer's request opens Apps; the registration,
// removal and Not connected pages are gone.
func TestARequestPageOpensApps(t *testing.T) {
	for _, name := range []string{"register-application", "remove-application"} {
		if start, err := parsePanelStartPage(name); err != nil || start.path != "/" {
			t.Fatalf("%s: start %+v %v", name, start, err)
		}
	}
	apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
	_, h := applicationPanel(t, apps)
	for _, path := range []string{"/application/register", "/application/register/confirm", "/application/register/cancel",
		"/application/remove", "/application/remove/confirm", "/application/remove/cancel", "/apps/pending", "/apps/pending/connect", "/apps/pending/allow"} {
		if rec := applicationCall(t, h, "GET", path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s answers %d", path, rec.Code)
		}
	}
}

// An installer owns the stdout of the Panel it starts; the keyed URL never
// reaches it, or the installer could confirm its own registration.
func TestAnInstallersPanelPrintsNoKey(t *testing.T) {
	program := applicationTestProgram(t)
	register, _, err := parseApplicationStart(t.Context(), writeApplicationManifest(t, manifestText(program, "Example")), "", "overview")
	if err != nil {
		t.Fatal(err)
	}
	remove, _, err := parseApplicationStart(t.Context(), "", "example", "overview")
	if err != nil {
		t.Fatal(err)
	}
	for name, request := range map[string]applicationStart{"register": register, "remove": remove} {
		var out strings.Builder
		if err := announcePanelURL(&out, "http://127.0.0.1:50000/?k=private-key", false, request); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: stdout carries %q", name, out.String())
		}
	}
	var out strings.Builder
	if err := announcePanelURL(&out, "http://127.0.0.1:8734/?k=private-key", false, applicationStart{}); err != nil || !strings.Contains(out.String(), "private-key") {
		t.Fatalf("an ordinary run no longer prints its URL: %q %v", out.String(), err)
	}
}

func TestApplicationRoutesNeedTheKey(t *testing.T) {
	apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{}}
	_, h := applicationPanel(t, apps)
	for _, path := range []string{"/activity/app-requests"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = "127.0.0.1"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s without the key: %d", path, rec.Code)
		}
	}
	if apps.registers != 0 {
		t.Fatal("a call without the key registered")
	}
}

type uncertainApplicationReplacement struct {
	*applicationDirectoryFake
	mode      string
	changed   bool
	reads     int
	old, next fwire.ApplicationDescriptor
}

func (f *uncertainApplicationReplacement) Observe(ctx context.Context, cursor string, wait int64) (fwire.ApplicationPage, error) {
	f.reads++
	if f.changed && strings.HasSuffix(f.mode, "read-error") {
		return fwire.ApplicationPage{}, errors.New("read failed")
	}
	return f.applicationDirectoryFake.Observe(ctx, cursor, wait)
}

func (f *uncertainApplicationReplacement) Remove(ctx context.Context, name string) (fwire.ApplicationChange, error) {
	if strings.HasPrefix(f.mode, "remove-") {
		f.changed = true
		f.removes++
		switch f.mode {
		case "remove-gone":
			delete(f.entries, name)
		case "remove-other":
			f.entries[name] = fwire.ApplicationDescriptor{Name: name, Title: "Other", Program: "other"}
		}
		return fwire.ApplicationChange{}, errors.New("Remove reply lost")
	}
	return f.applicationDirectoryFake.Remove(ctx, name)
}

func (f *uncertainApplicationReplacement) Register(ctx context.Context, d fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
	if d.Title == f.next.Title {
		f.changed = true
		f.registers++
		switch f.mode {
		case "register-new":
			f.entries[d.Name] = d
		case "register-shown":
			f.entries[d.Name] = f.old
		case "register-other":
			f.entries[d.Name] = fwire.ApplicationDescriptor{Name: d.Name, Title: "Other", Program: "other"}
		default:
			if strings.HasPrefix(f.mode, "remove-") {
				f.entries[d.Name] = d
				return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied}, nil
			}
		}
		return fwire.ApplicationChange{}, errors.New("Register reply lost")
	}
	return f.applicationDirectoryFake.Register(ctx, d)
}
