//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryPanelPageMeetsTheRealRuntime starts the runtime as serve starts
// it, with everything serve registers, and opens every Panel page through the
// Panel's own handlers in the Monitor test binary, the runtime's operator
// program. The Monitor fixture checks each page and each call its script
// makes on arrival, and that the pages raise no question.
func TestEveryPanelPageMeetsTheRealRuntime(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node runs the Panel's page scripts")
	}
	ctx := t.Context()
	module, err := filepath.Abs(filepath.Join("..", "monitor"))
	if err != nil {
		t.Fatal(err)
	}
	panelPath := filepath.Join(t.TempDir(), "oa-panel-pages.exe")
	build := exec.CommandContext(ctx, "go", "-C", module, "test", "-c", "-o", panelPath, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile the Panel: %v\n%s", err, output)
	}
	// The test's runtime is isolated: it reads no installed runtime of this
	// PC, so no installed shared gateway is excluded.
	savedGateway := installedAgentGatewayKey
	installedAgentGatewayKey = func(context.Context) (string, bool, error) { return "", false, nil }
	t.Cleanup(func() { installedAgentGatewayKey = savedGateway })
	options := gatedRuntimeWith(t, func(o *runtimeFlags) { o.operatorProgram = panelPath })
	program := testProgram(t)
	cmd := exec.CommandContext(ctx, panelPath, "-test.run=^TestEveryPanelPageMeetsTheRealRuntimeFixture$", "-test.v")
	cmd.Dir = module
	// The Panel reads this account's folders through a fresh profile, so the
	// apps installed on this PC take no part.
	profile := t.TempDir()
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+filepath.Join(profile, "Local"), "APPDATA="+filepath.Join(profile, "Roaming"), "USERPROFILE="+profile, "OA_TEST_PANEL_PAGES_ENDPOINT="+options.endpoint, "OA_TEST_PANEL_PAGES_PROGRAM="+program)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: TestEveryPanelPageMeetsTheRealRuntimeFixture") {
		t.Fatalf("the Panel's pages against the real runtime: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}
