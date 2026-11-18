//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The real runtime starts with the Panel's test binary as its operator
// program and a store holding a hashed model file. The policy carries no
// content.read on any digest. Setup, run as that Panel, finds the copy
// through operator@1 and asks with "which is already on this PC".
func TestSetupFindsHeldCopyWithoutDigestRule(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	ctx := t.Context()
	module, err := filepath.Abs(filepath.Join("..", "monitor"))
	if err != nil {
		t.Fatal(err)
	}
	panelPath := filepath.Join(t.TempDir(), "oa-panel-held.exe")
	build := exec.CommandContext(ctx, "go", "-C", module, "test", "-c", "-o", panelPath, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile the Panel: %v\n%s", err, output)
	}
	options := gatedRuntimeWith(t, func(o *runtimeFlags) { o.operatorProgram = panelPath })
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}

	folder := t.TempDir()
	body := []byte("held model bytes")
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(folder, "model.gguf"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "pin"), []byte(fmt.Sprintf("%s %d\n", digest, len(body))), 0o600); err != nil {
		t.Fatal(err)
	}
	source := copyTestBinary(t, "oa-fixture-held")
	name := fmt.Sprintf("held-source-%d", time.Now().UnixNano()%1_000_000_000)
	if out, err := runProvider(t, append([]string{"add", name, "--program", source, "--provider-endpoint", name,
		"--contract", storageInventorySource, "--store", heldFixtureStore,
		"--arg", providerFixtureArg, "--arg", "inventory-held", "--arg", providerEndpointToken, "--arg", folder}, endpoint...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	eventually(t, 60*time.Second, "the held store being accepted", func() bool {
		return len(providerStates(t, endpoint)[name].Accepted) > 0
	})

	policy, err := os.ReadFile(filepath.Join(options.stateDir, "rights", "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Rules []struct{ Action, Resource string } `json:"rules"`
	}
	if err := json.Unmarshal(policy, &file); err != nil {
		t.Fatal(err)
	}
	for _, rule := range file.Rules {
		if rule.Action == contentReadAction && strings.HasPrefix(rule.Resource, "sha256:") {
			t.Fatalf("the started runtime's policy holds content.read on %s", rule.Resource)
		}
	}

	program := testProgram(t)
	cmd := exec.CommandContext(ctx, panelPath, "-test.run=^TestSetupFindsHeldCopyWithoutDigestRuleFixture$", "-test.v")
	cmd.Dir = module
	profile := t.TempDir()
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+filepath.Join(profile, "Local"), "APPDATA="+filepath.Join(profile, "Roaming"), "USERPROFILE="+profile,
		"OA_TEST_HELD_COPY_ENDPOINT="+options.endpoint, "OA_TEST_HELD_COPY_PROGRAM="+program,
		"OA_TEST_HELD_COPY_DIGEST="+digest, "OA_TEST_HELD_COPY_FILE="+filepath.Join(folder, "model.gguf"), "OA_TEST_HELD_COPY_SIZE="+strconv.Itoa(len(body)))
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestSetupFindsHeldCopyWithoutDigestRuleFixture") {
		t.Fatalf("Setup against the real runtime: %v\n%s", err, output)
	}
}
