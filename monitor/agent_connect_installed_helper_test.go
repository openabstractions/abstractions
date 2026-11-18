package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// shippedAgentPrograms builds the programs an installation has: the gateway,
// and the Claude and Codex helpers their integrations install. The helpers'
// one change is the runtime they look for, an endpoint nothing serves, so a
// test never reaches this PC's OpenAbstractions.
func shippedAgentPrograms(t *testing.T) (gateway, claude, codex, vendor string) {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	// The helpers are the adopters' programs. The public abstractions tree
	// carries no adopters/; the private tree runs these tests.
	for _, helper := range []string{"claude/cmd/oa-claude-integration", "codex/cmd/oa-codex-integration"} {
		if _, err := os.Stat(filepath.Join(root, "adopters", filepath.FromSlash(helper))); err != nil {
			t.Skipf("not run: this tree has no adopters/%s to build the installed helper from", helper)
		}
	}
	dir := t.TempDir()
	runtimeSource := filepath.Join(dir, "plugruntime.go")
	if err := os.WriteFile(runtimeSource, []byte("package plugruntime\n\nimport (\n\t\"github.com/openabstractions/abstraction-facade/go/bootstrap\"\n\tfacade \"github.com/openabstractions/abstraction-facade/go/client\"\n)\n\nvar Machine = func() *facade.Machine { return facade.New(`"+unservedRuntimeEndpoint+"`) }\n\nvar Selection = bootstrap.SelectInstalled\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(root, "mcp-gateway", "gateway", "plug", "internal", "plugruntime", "*.go"))
	found = slices.DeleteFunc(found, func(name string) bool { return strings.HasSuffix(name, "_test.go") })
	if err != nil || len(found) != 1 {
		t.Fatalf("plug runtime source: %v %v", found, err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{found[0]: runtimeSource}})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(name string, args ...string) string {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		out := filepath.Join(dir, name)
		cmd := exec.CommandContext(t.Context(), "go", append([]string{"build", "-buildvcs=false", "-overlay", overlayFile, "-o", out}, args...)...)
		cmd.Dir = root
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, said)
		}
		signBuilt(t, out)
		return out
	}
	gateway = build("openabstractions-mcp", "./mcp-gateway")
	claude = build("oa-claude-integration", "./adopters/claude/cmd/oa-claude-integration")
	codex = build("oa-codex-integration", "./adopters/codex/cmd/oa-codex-integration")
	vendor = build("claude", "./monitor/testdata/fakeagent")
	return gateway, claude, codex, vendor
}

func fileImage(t *testing.T, program string) *agentFixtureImage {
	t.Helper()
	id, err := fileid.Resolve(t.Context(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	return &agentFixtureImage{program: id.Path(), key: id.Key()}
}
