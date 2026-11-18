//go:build windows

package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestOpenCodeGuestUsesInstalledAdapterAndIndependentRuntimeProof(t *testing.T) {
	root := t.TempDir()
	plugin := filepath.Join(root, "verified-plugin")
	if err := os.Mkdir(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"package.json": `{"name":"@openabstractions/opencode","exports":{"./server":"./plugin.js"}}`, "index.js": "verified provider fixture", "plugin.js": "verified startup fixture"} {
		if err := os.WriteFile(filepath.Join(plugin, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeGuestJSON(t, filepath.Join(plugin, "installer", "guest-dependencies.json"), map[string]string{"@opencode-ai/plugin": "1.18.34"})
	config := filepath.Join(root, "original-config.json")
	original := []byte(`{"model":"my-oa/qwen","provider":{"my-oa":{"npm":"@openabstractions/opencode@1.0.0","options":{"credential":"chosen-model","runtimeEndpoint":"old endpoint","server":{"program":"old program"}}},"other":{"npm":"@other/provider"}},"plugin":[["@openabstractions/opencode@1.0.0",{"providerId":"my-oa"}]]}`)
	if err := os.WriteFile(config, original, 0o600); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "mutable")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeProgram := filepath.Join(root, "selected-runtime.exe")
	selection := bootstrap.Selection{Endpoint: `\\.\pipe\selected-runtime`, Server: listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: "S-1-5-21-123"}, Program: runtimeProgram}}
	t.Setenv("OA_UNRELATED_SECRET", "never enter guest")
	env, err := openCodeGuestEnvironment(t.Context(), &installedOpenCode{Config: config, Plugin: plugin}, data, os.Environ(), `\\.\pipe\session`, filepath.Join(root, "owner.exe"), "S-1-5-21-123", "native-launch", selection)
	if err != nil {
		t.Fatal(err)
	}
	if !installerSkips(t, filepath.Join(data, "config", "opencode"), "@opencode-ai/plugin") {
		t.Fatal("the selected adapter's dependency roster did not reach the box")
	}
	values := map[string]string{}
	for _, item := range env {
		key, value, _ := strings.Cut(item, "=")
		values[key] = value
	}
	if values["PATH"] != os.Getenv("PATH") {
		t.Fatalf("the guest PATH differs from the owner's: %q", values["PATH"])
	}
	if _, found := values["OA_UNRELATED_SECRET"]; found {
		t.Fatal("unrelated secret entered guest")
	}
	for key, want := range map[string]string{"OA_OPENCODE_RUNTIME_PROGRAM": runtimeProgram, "OA_OPENCODE_RUNTIME_ACCOUNT": "S-1-5-21-123",
		"OA_OPENCODE_SESSION_ID": "native-launch", "OA_OPENCODE_MESSAGES_ENDPOINT": openCodeMessagesEndpoint(selection.Endpoint),
		"LOCALAPPDATA": filepath.Join(data, "local"), "XDG_STATE_HOME": filepath.Join(data, "state")} {
		if values[key] != want {
			t.Fatalf("%s = %q want %q", key, values[key], want)
		}
	}
	raw, err := os.ReadFile(values["OPENCODE_CONFIG"])
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Provider map[string]struct {
			NPM     string `json:"npm"`
			Options struct {
				RuntimeEndpoint string `json:"runtimeEndpoint"`
				Credential      string `json:"credential"`
				Server          struct {
					PrincipalKind int    `json:"principalKind"`
					Principal     string `json:"principal"`
					Program       string `json:"program"`
				} `json:"server"`
			} `json:"options"`
		} `json:"provider"`
		Plugin []json.RawMessage `json:"plugin"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	oa := result.Provider["my-oa"]
	if oa.NPM != openCodeFileURL(filepath.Join(plugin, "index.js")) || oa.Options.RuntimeEndpoint != selection.Endpoint ||
		oa.Options.Server.PrincipalKind != 1 || oa.Options.Server.Principal != "S-1-5-21-123" || oa.Options.Server.Program != runtimeProgram || oa.Options.Credential != "chosen-model" {
		t.Fatalf("configured provider lost verified package/proof or selected model: %+v", oa)
	}
	if len(result.Plugin) != 1 {
		t.Fatalf("unexpected startup plugins: %s", raw)
	}
	registration, options, err := openCodePluginEntry(result.Plugin[0])
	if err != nil || registration != plugin || string(options["providerId"]) != `"my-oa"` {
		t.Fatalf("startup registration not bound to installed adapter/provider: %s %v", raw, err)
	}
	untouched, err := os.ReadFile(config)
	if err != nil || string(untouched) != string(original) {
		t.Fatalf("original config was changed: %v", err)
	}
}

// A 0.8.x session record that cannot be served fails open: the launch goes
// on with no record, and one log line says why (ruling 2026-12-05 batch 2
// addendum A3).
func TestOpenCodeSessionRecordFailsOpen(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	opened := boxOpened{program: program, values: boxValues{Launch: "record-fails-open"},
		selection: bootstrap.Selection{Endpoint: `\.\pipe\oa-test-no-runtime-` + strconv.Itoa(os.Getpid()),
			Server: listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: "S-1-5-21-123"}, Program: program}}}
	started, closeRecord, attachErr := attachOpenCodeSession(ctx, opened)
	os.Stderr = saved
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	logged, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if attachErr != nil || started == nil || closeRecord == nil {
		t.Fatalf("an unserved session record refused the launch: %v", attachErr)
	}
	started(nil)
	if err := closeRecord(); err != nil {
		t.Fatalf("closing the absent record: %v", err)
	}
	if lines := strings.Count(string(logged), "the 0.8.x session record is not served"); lines != 1 {
		t.Fatalf("want one log line, got %d in %q", lines, logged)
	}
}
