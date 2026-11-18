package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-download/go/archive"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// memoryArchiveConfig stands in for the runtime's config service: it keeps
// download.archive_folder and nas_store in memory.
type memoryArchiveConfig struct {
	folder, nasStore string
	writes           int
}

func (m *memoryArchiveConfig) read(context.Context) (string, string, error) {
	return m.folder, m.nasStore, nil
}

func (m *memoryArchiveConfig) write(_ context.Context, folder string) error {
	m.folder = folder
	m.writes++
	return nil
}

// useMemoryArchiveConfig makes the setting this process's archive folder
// source, as the Panel's run does, over an in-memory setting.
func useMemoryArchiveConfig(t *testing.T) *memoryArchiveConfig {
	t.Helper()
	saved := panelArchiveConfig
	m := &memoryArchiveConfig{}
	panelArchiveConfig = m
	panelArchiveFolder = &archiveFolderReading{}
	useArchiveSetting()
	t.Cleanup(func() {
		panelArchiveConfig = saved
		panelArchiveFolder = &archiveFolderReading{}
		archive.UseFolderSetting(nil)
	})
	return m
}

func archiveRequest(t *testing.T, p *servicePanel, method, body string) (int, settingsArchiveReply) {
	t.Helper()
	target := "/settings/archive"
	if method == "PROBE" {
		method, target = http.MethodGet, "/settings/archive?probe=1"
	}
	recorder := httptest.NewRecorder()
	p.settingsArchive(recorder, httptest.NewRequest(method, target, strings.NewReader(body)))
	var reply settingsArchiveReply
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
	}
	return recorder.Code, reply
}

// The Download archive row reads the stored setting on arrival without
// touching the folder; a probe adds whether it answers. A relative folder is
// refused.
func TestSettingsArchiveStateOnArrivalAndSave(t *testing.T) {
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	settings := useMemoryArchiveConfig(t)
	p := &servicePanel{}
	if code, reply := archiveRequest(t, p, http.MethodGet, ""); code != http.StatusOK || reply != (settingsArchiveReply{Keep: true}) {
		t.Fatalf("arrival %d %+v, want Not set", code, reply)
	}
	folder := t.TempDir()
	body, _ := json.Marshal(map[string]string{"folder": folder})
	if code, reply := archiveRequest(t, p, http.MethodPost, string(body)); code != http.StatusOK || reply.Folder != folder || reply.Network || reply.Reachable != nil || !reply.Keep {
		t.Fatalf("save %d %+v", code, reply)
	}
	if settings.folder != folder {
		t.Fatalf("the setting holds %q, want %q", settings.folder, folder)
	}
	listed := archiveListed(t, p)
	if listed.WalkedAt == "" || listed.Found != 0 || listed.Other != 0 || listed.Incomplete || listed.Unanswered {
		t.Fatalf("a chosen empty folder lists %+v", listed)
	}
	if code, reply := archiveRequest(t, p, "PROBE", ""); code != http.StatusOK || reply.Reachable == nil || !*reply.Reachable {
		t.Fatalf("probe %d %+v", code, reply)
	}
	missing := filepath.Join(folder, "asleep")
	body, _ = json.Marshal(map[string]string{"folder": missing})
	archiveRequest(t, p, http.MethodPost, string(body))
	if code, reply := archiveRequest(t, p, http.MethodGet, ""); code != http.StatusOK || reply.Folder != missing || reply.Reachable != nil {
		t.Fatalf("arrival probed the folder: %d %+v", code, reply)
	}
	if code, reply := archiveRequest(t, p, "PROBE", ""); code != http.StatusOK || reply.Reachable == nil || *reply.Reachable {
		t.Fatalf("an unreachable folder probes %d %+v", code, reply)
	}
	if runtime.GOOS == "windows" {
		body, _ = json.Marshal(map[string]string{"folder": `\\nas.test\archive`})
		if code, reply := archiveRequest(t, p, http.MethodPost, string(body)); code != http.StatusOK || !reply.Network {
			t.Fatalf("a share is not a network folder: %d %+v", code, reply)
		}
	}
	if code, _ := archiveRequest(t, p, http.MethodPost, `{"folder":"relative"}`); code != http.StatusBadRequest {
		t.Fatalf("a relative folder was accepted: %d", code)
	}
	if code, _ := archiveRequest(t, p, http.MethodPost, `{}`); code != http.StatusBadRequest {
		t.Fatalf("an empty change was accepted: %d", code)
	}
	if code, reply := archiveRequest(t, p, http.MethodPost, `{"folder":""}`); code != http.StatusOK || reply.Folder != "" || reply.WalkedAt != "" {
		t.Fatalf("stop %d %+v", code, reply)
	}
}

// archiveListed polls the row until the listing a change started ends.
func archiveListed(t *testing.T, p *servicePanel) settingsArchiveReply {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, reply := archiveRequest(t, p, http.MethodGet, "")
		if code != http.StatusOK {
			t.Fatalf("read %d", code)
		}
		if !reply.Looking {
			return reply
		}
		if time.Now().After(deadline) {
			t.Fatal("the listing did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Look again lists the folder: a model file that matches no reviewed pin
// counts as other. Keep a copy of new downloads here saves either way.
func TestSettingsArchiveLookAgainAndKeep(t *testing.T) {
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	settings := useMemoryArchiveConfig(t)
	p := &servicePanel{}
	folder := t.TempDir()
	body, _ := json.Marshal(map[string]string{"folder": folder})
	archiveRequest(t, p, http.MethodPost, string(body))
	if settings.writes != 1 {
		t.Fatalf("setting writes = %d", settings.writes)
	}
	archiveListed(t, p)
	if err := os.MkdirAll(filepath.Join(folder, "models", "qwen"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "models", "qwen", "x.gguf"), make([]byte, 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, reply := archiveRequest(t, p, http.MethodPost, `{"look":true}`); code != http.StatusOK || reply.Folder != folder {
		t.Fatalf("look %d %+v", code, reply)
	}
	if listed := archiveListed(t, p); listed.Other != 1 || listed.Found != 0 || listed.WalkedAt == "" {
		t.Fatalf("Look again listed %+v", listed)
	}
	if code, reply := archiveRequest(t, p, http.MethodPost, `{"keep":false}`); code != http.StatusOK || reply.Keep {
		t.Fatalf("keep off %d %+v", code, reply)
	}
	if code, reply := archiveRequest(t, p, http.MethodGet, ""); code != http.StatusOK || reply.Keep || reply.Folder != folder {
		t.Fatalf("keep off did not hold %d %+v", code, reply)
	}
	if code, reply := archiveRequest(t, p, http.MethodPost, `{"keep":true}`); code != http.StatusOK || !reply.Keep {
		t.Fatalf("keep on %d %+v", code, reply)
	}
	missing := filepath.Join(folder, "asleep")
	body, _ = json.Marshal(map[string]string{"folder": missing})
	archiveRequest(t, p, http.MethodPost, string(body))
	if listed := archiveListed(t, p); !listed.Unanswered || listed.WalkedAt != "" {
		t.Fatalf("a silent folder lists %+v", listed)
	}
	archiveRequest(t, p, http.MethodPost, `{"folder":""}`)
}

// stalledArchiveConfig answers a reading only once answer closes.
type stalledArchiveConfig struct {
	answer  chan struct{}
	folder  string
	bounded chan bool
}

func (s stalledArchiveConfig) read(ctx context.Context) (string, string, error) {
	_, bounded := ctx.Deadline()
	s.bounded <- bounded
	<-s.answer
	return s.folder, "", nil
}

func (stalledArchiveConfig) write(context.Context, string) error { return nil }

// The Panel's reading of the archive setting follows its caller's deadline:
// a stalled Config read answers a short deadline when that passes, the
// reading carries no budget of its own, and a caller that waits longer
// gets the folder (ruling 2026-12-06).
func TestArchiveFolderReadingFollowsTheCallersDeadline(t *testing.T) {
	stalled := stalledArchiveConfig{answer: make(chan struct{}), folder: filepath.Join(t.TempDir(), "archive"), bounded: make(chan bool, 1)}
	saved := panelArchiveConfig
	panelArchiveConfig = stalled
	t.Cleanup(func() { panelArchiveConfig = saved })
	reading := &archiveFolderReading{}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, ok := reading.get(short); ok {
		t.Fatal("a stalled reading answered a folder")
	}
	if waited := time.Since(started); waited >= archiveSettingFor {
		t.Fatalf("the caller waited %v for a 50ms deadline", waited)
	}
	if <-stalled.bounded {
		t.Fatal("the reading has a deadline of its own")
	}
	close(stalled.answer)
	if got, ok := reading.get(t.Context()); !ok || got != stalled.folder {
		t.Fatalf("the waiting caller read %q ok=%v", got, ok)
	}
}

// heldArchiveConfig holds a save until it is released or its caller's
// context ends.
type heldArchiveConfig struct {
	saving  chan context.Context
	release chan struct{}
	stopped chan error
}

func (heldArchiveConfig) read(context.Context) (string, string, error) { return "", "", nil }

func (h heldArchiveConfig) write(ctx context.Context, _ string) error {
	h.saving <- ctx
	select {
	case <-ctx.Done():
	case <-h.release:
	}
	h.stopped <- ctx.Err()
	return ctx.Err()
}

// A Panel save is a click: its service call has no deadline of its own and
// runs to its end after the browser's request ends (panelCall).
func TestPanelServiceCallOutlivesTheRequest(t *testing.T) {
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	useMemoryArchiveConfig(t)
	held := heldArchiveConfig{saving: make(chan context.Context, 1), release: make(chan struct{}), stopped: make(chan error, 1)}
	panelArchiveConfig = held
	request, cancel := context.WithCancel(t.Context())
	recorder := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		(&servicePanel{}).settingsArchive(recorder, httptest.NewRequestWithContext(request, http.MethodPost, "/settings/archive", strings.NewReader(`{"folder":""}`)))
	}()
	call := <-held.saving
	if _, bounded := call.Deadline(); bounded {
		t.Fatal("the service call has a deadline of its own")
	}
	cancel()
	if err := call.Err(); err != nil {
		t.Fatalf("the service call ended with its request: %v", err)
	}
	close(held.release)
	if err := <-held.stopped; err != nil {
		t.Fatalf("the released service call ended with %v", err)
	}
	<-served
}
