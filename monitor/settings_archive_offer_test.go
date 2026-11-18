package main

import (
	"encoding/json"
	"net/http"
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// B4: a person who set a network job folder on a share and no archive sees
// that share's root offered; nothing is saved until Use sends it. A device
// path and a drive's root are refused before anything is saved.
func TestSettingsArchiveOffersTheRetiredJobFolderShareAndRefusesDevicePaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("network job folders were UNC shares on Windows")
	}
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	settings := useMemoryArchiveConfig(t)
	settings.nasStore = `\\nas.test\share\oa\jobs`
	p := &servicePanel{}
	if code, reply := archiveRequest(t, p, http.MethodGet, ""); code != http.StatusOK || reply.Folder != "" || reply.Offer != `\\nas.test\share` {
		t.Fatalf("arrival %d %+v, want the share offered", code, reply)
	}
	if settings.writes != 0 {
		t.Fatalf("the offer saved a setting: %d writes", settings.writes)
	}
	for _, folder := range []string{`C:\`, `\\.\pipe\archive`, `\\?\C:\Archive`, `D:\Archive\NUL`} {
		body, _ := json.Marshal(map[string]string{"folder": folder})
		if code, _ := archiveRequest(t, p, http.MethodPost, string(body)); code != http.StatusBadRequest {
			t.Fatalf("%s was accepted: %d", folder, code)
		}
	}
	if settings.writes != 0 {
		t.Fatalf("a refused folder reached the setting: %d writes", settings.writes)
	}
	body, _ := json.Marshal(map[string]string{"folder": `\\nas.test\share`})
	if code, reply := archiveRequest(t, p, http.MethodPost, string(body)); code != http.StatusOK || reply.Folder != `\\nas.test\share` || reply.Offer != "" {
		t.Fatalf("Use %d %+v", code, reply)
	}
	if settings.folder != `\\nas.test\share` {
		t.Fatalf("the setting holds %q", settings.folder)
	}
	for _, retired := range []string{`D:\jobs`, `\\.\pipe\x`, `\\?\UNC\nas\share`, `\\nas`, `\\localhost\C$\jobs`, `\\host\pipe\x`} {
		if offer := archiveOffer(retired); offer != "" {
			t.Fatalf("%s offered %q", retired, offer)
		}
	}
}
