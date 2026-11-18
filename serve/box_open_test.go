package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBoxGuestFillsTheRuntimesValues: the guest data an app's launcher names
// sets the app's own folders, variables and files in the box's home, the
// runtime's values filled in by name (JSON text in a template seed), and
// refuses a variable the box sets itself, a path outside the home and an
// unknown field.
func TestBoxGuestFillsTheRuntimesValues(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	template := filepath.Join(base, "config.json")
	if err := os.WriteFile(template, []byte(`{"endpoint":"{oa.runtime.endpoint}","program":"{oa.runtime.program}"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(base, "guest.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	guest, err := readBoxGuest(t.Context(), write(boxGuest{Folders: []string{"config", "data/state"},
		Env:  map[string]string{"APP_CONFIG": "{box.home}/config/app.json", "APP_LAUNCHER": "{oa.launcher}", "APP_OFFLINE": "true"},
		Seed: []boxSeed{{To: "config/app.json", From: template, Template: "json"}, {To: "config/plain.json", From: template}}}))
	if err != nil {
		t.Fatal(err)
	}
	values := boxValues{Home: home, Subject: "box:app/0123456789abcdef", Launch: "launch", Launcher: `C:\OA\openabstractions.exe`,
		Account: "S-1-5-21-1", RuntimeEndpoint: `\.\pipe\runtime`, RuntimeProgram: `C:\OA\runtime.exe`, RuntimeAccount: "S-1-5-21-1"}
	env, err := guest.apply(t.Context(), []string{"PATH=" + os.Getenv("PATH"), "OA_UNRELATED_SECRET=never"}, values)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		got[name] = value
	}
	if got["APP_CONFIG"] != home+"/config/app.json" || got["APP_LAUNCHER"] != values.Launcher || got["APP_OFFLINE"] != "true" {
		t.Fatalf("the guest environment %v", got)
	}
	if _, found := got["OA_UNRELATED_SECRET"]; found {
		t.Fatal("a variable the guest data does not name entered the box")
	}
	if info, err := os.Stat(filepath.Join(home, "data", "state")); err != nil || !info.IsDir() {
		t.Fatalf("the guest folder %v %v", info, err)
	}
	var config struct{ Endpoint, Program string }
	if raw, err := os.ReadFile(filepath.Join(home, "config", "app.json")); err != nil || json.Unmarshal(raw, &config) != nil ||
		config.Endpoint != values.RuntimeEndpoint || config.Program != values.RuntimeProgram {
		t.Fatalf("the template seed %+v %v", config, err)
	}
	if raw, err := os.ReadFile(filepath.Join(home, "config", "plain.json")); err != nil || !strings.Contains(string(raw), "{oa.runtime.endpoint}") {
		t.Fatalf("the plain seed changed: %s %v", raw, err)
	}
	for name, bad := range map[string]any{
		"the box's own variable": boxGuest{Env: map[string]string{"USERPROFILE": "x"}},
		"a folder outside":       boxGuest{Folders: []string{"../outside"}},
		"a seed outside":         boxGuest{Seed: []boxSeed{{To: "../x", From: template}}},
		"a relative source":      boxGuest{Seed: []boxSeed{{To: "x", From: "config.json"}}},
		"another template":       boxGuest{Seed: []boxSeed{{To: "x", From: template, Template: "yaml"}}},
		"a multi-line value":     boxGuest{Env: map[string]string{"APP": "a\nb"}},
		"an unknown field":       map[string]any{"env": map[string]string{}, "runtime": "mine"},
	} {
		if _, err := readBoxGuest(t.Context(), write(bad)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
