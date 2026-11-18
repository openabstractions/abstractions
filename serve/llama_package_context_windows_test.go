//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// The context size a person chose in 0.9.0 reaches the engine of the package
// that took the model host over: the 0.9.0 line's model, whose file the
// package's models.json offers, loads with the chosen --ctx-size.
func TestThePersonsContextSizeSurvivesTheTakeover(t *testing.T) {
	const family, chosen = "qwen4-35b-a3b", "65536"
	raw, err := os.ReadFile(privateInput(t, "..", "adopters", "llamacpp", "manifest", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	// The stand-in model file of stageLlamaPackage is this family's file.
	model := append([]byte("GGUF"), make([]byte, 2044)...)
	sum := sha256.Sum256(model)
	offer := document["offers"].([]any)[0].(map[string]any)
	if offer["model"] != "Qwen4-35B-A3B" {
		t.Fatalf("the package's first offer is %v", offer["model"])
	}
	artifact := offer["files"].([]any)[0].(map[string]any)["artifact"].(map[string]any)
	artifact["digest"], artifact["size"] = "sha256:"+hex.EncodeToString(sum[:]), len(model)
	models, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	saved := packageTestModels
	t.Cleanup(func() { packageTestModels = saved })
	packageTestModels = models

	ninetyZero := func(runtime, model, config, state string) []string {
		return []string{"--engine", `C:\Users\person\AppData\Local\OpenAbstractions\engines\llama.cpp-b10825\llama-server.exe`,
			"--resource", "card:0", "--runtime-program", runtime, "--key-wrap", "credentials-v1", "--idle", "10m", "--state", state,
			"--engine-arg", "--no-mmap", "--config", config, "--model", model}
	}
	tools, pkg := installLlamaPackage(t, ninetyZero)
	// The account's digest record has hashed the file, as inventoryd does
	// for a store's weights.
	info, err := os.Stat(pkg.file)
	if err != nil {
		t.Fatal(err)
	}
	digests := source.NewDigests(storeconfig.DigestRecordPath("windows", "", os.Getenv))
	if _, err := digests.SHA256(pkg.file, info.Size(), info.ModTime()); err != nil && !errors.Is(err, source.ErrPending) {
		t.Fatal(err)
	}
	digests.Wait()
	if _, ok := digests.Recorded(pkg.file, info.Size(), info.ModTime()); !ok {
		t.Fatal("the digest record holds no hash of the model file")
	}
	packageConfig = []byte(`{"model_context":{"` + family + `":"` + chosen + `"}}`)
	t.Cleanup(func() { packageConfig = nil })
	servePackageTurn(t, tools, pkg)
	// The family divides the engine's window among its slots: each
	// conversation gets the chosen size.
	line := engineCommandLine(t, pkg.root)
	words := strings.Fields(line)
	value := func(flag string) int64 {
		i := slices.Index(words, flag)
		if i < 0 || i+1 >= len(words) {
			return 1
		}
		n, _ := strconv.ParseInt(words[i+1], 10, 64)
		return n
	}
	if want, _ := strconv.ParseInt(chosen, 10, 64); value("--ctx-size") != want*value("--parallel") {
		t.Fatalf("the engine runs without the person's context size %s a conversation: %s", chosen, line)
	}
}

// engineCommandLine is the command line of the llama-server the package's
// provider started; the provider stages it below its own state folder.
func engineCommandLine(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"Get-CimInstance Win32_Process -Filter \"Name='llama-server.exe'\" | ForEach-Object { $_.ExecutablePath + '|' + $_.CommandLine }").Output()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, row := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		path, line, _ := strings.Cut(strings.TrimSpace(row), "|")
		lines = append(lines, row)
		if strings.HasPrefix(strings.ToLower(path), strings.ToLower(filepath.Dir(filepath.Dir(root)))) ||
			strings.Contains(strings.ToLower(path), "llama.cpp-test-standin") || strings.Contains(strings.ToLower(path), strings.ToLower(os.TempDir())) {
			return line
		}
	}
	t.Fatalf("no engine of this test runs: %q", lines)
	return ""
}
