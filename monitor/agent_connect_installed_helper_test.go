package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// shippedAgentPrograms builds the programs an installation has: the gateway,
// and the Claude and Codex helpers their integrations install. The helpers'
// one change is the runtime they look for, an endpoint nothing serves, so a
// test never reaches this computer's OpenAbstractions.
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
	if err := os.WriteFile(runtimeSource, []byte("package plugruntime\n\nimport facade \"github.com/openabstractions/abstraction-facade/go/client\"\n\nvar Machine = func() *facade.Machine { return facade.New(`"+unservedRuntimeEndpoint+"`) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(root, "mcp-gateway", "gateway", "plug", "internal", "plugruntime", "*.go"))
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
		return out
	}
	gateway = build("openabstractions-mcp", "./mcp-gateway")
	claude = build("oa-claude-integration", "./adopters/claude/cmd/oa-claude-integration")
	codex = build("oa-codex-integration", "./adopters/codex/cmd/oa-codex-integration")
	vendor = build("claude", "./monitor/testdata/fakeagent")
	return gateway, claude, codex, vendor
}

func fileImage(t *testing.T, program string) *claudePanelFixtureImage {
	t.Helper()
	id, err := fileid.Resolve(t.Context(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	return &claudePanelFixtureImage{program: id.Path(), key: id.Key()}
}

// standInCommands keeps the connection commands in the test's stand-in
// account: the production environment names the person's own folders.
func standInCommands(t *testing.T) {
	t.Helper()
	production := panelConfigurationEnvironment
	t.Cleanup(func() { panelConfigurationEnvironment = production })
	panelConfigurationEnvironment = func(temporary string, codex bool) ([]string, error) {
		env, err := production(temporary, codex)
		for i, pair := range env {
			name, _, _ := strings.Cut(pair, "=")
			switch name {
			case "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA":
				env[i] = name + "=" + os.Getenv(name)
			}
		}
		return env, err
	}
}

type fileCLI struct{ *claudePanelFixtureImage }

func (fileCLI) Version() string { return "fixture" }

// Connect writes the installed helper into the agent's own settings, and the
// page reads it back as connected.
func TestConnectSavesTheInstalledHelper(t *testing.T) {
	gateway, claude, codex, vendor := shippedAgentPrograms(t)
	standInCommands(t)
	state := func(t *testing.T) func() (string, error) {
		dir := filepath.Join(t.TempDir(), "connections")
		if err := privatedir.Make(dir); err != nil {
			t.Fatal(err)
		}
		return func() (string, error) { return dir, nil }
	}
	hold := func(t *testing.T, program string) func(context.Context) (claudePanelImage, error) {
		return func(context.Context) (claudePanelImage, error) { return fileImage(t, program), nil }
	}
	enrolled := func(context.Context, claudePanelImage) (string, error) { return "enrolled", nil }
	saved := startsEarlierHelper
	startsEarlierHelper = func(setup.AgentParty, string) bool { return false }
	t.Cleanup(func() { startsEarlierHelper = saved })

	t.Run("claude", func(t *testing.T) {
		profile := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", profile)
		c := &claudePanelConnections{title: claudeConnectionTitle, image: hold(t, gateway), command: runClaudePanelCommand, state: state(t),
			prepare: hold(t, claude), enroll: enrolled,
			admit: func(ctx context.Context, image claudePanelImage) (claudePanelImage, error) {
				return fileImage(t, image.Program()), nil
			},
			cli: func(context.Context) (claudePanelCLI, error) { return fileCLI{fileImage(t, vendor)}, nil }}
		c.declare, c.register = c.declareCompanion, c.saveProject
		defer c.close()
		for range 2 { // the second Connect finds its own link
			if result, err := c.connect(t.Context(), ""); err != nil || result.Outcome != "saved" {
				t.Fatalf("Connect: %+v %v", result, err)
			}
			raw, err := os.ReadFile(filepath.Join(profile, ".claude.json"))
			if err != nil {
				t.Fatalf("Connect reported %q and Claude's settings hold nothing: %v", "saved", err)
			}
			var settings struct {
				Servers map[string]struct{ Command string } `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &settings); err != nil || settings.Servers["OpenAbstractions"].Command != fileImage(t, claude).Program() {
				t.Fatalf("Claude's settings: %s %v", raw, err)
			}
		}
		view, err := c.read(t.Context())
		if err != nil || len(view.Connections) != 1 || view.Connections[0].Registration != "saved" {
			t.Fatalf("the page reads %+v %v", view, err)
		}
	})
	t.Run("codex", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		name := "codex"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		program := filepath.Join(t.TempDir(), name)
		raw, err := os.ReadFile(vendor)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(program, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		c := &codexPanelConnections{title: codexConnectionTitle, platform: func() bool { return true }, manager: hold(t, gateway), command: runCodexPanelCommand, state: state(t),
			prepare: hold(t, codex), enroll: enrolled,
			admit: func(ctx context.Context, image claudePanelImage) (claudePanelImage, error) {
				return fileImage(t, image.Program()), nil
			},
			cli: func(context.Context) (claudePanelCLI, error) { return fileCLI{fileImage(t, program)}, nil }}
		c.declare = c.declareCompanion
		defer c.close()
		view, err := c.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		view, err = c.change(t.Context(), false, view.Revision)
		if err != nil || !view.Owned || view.Registration != "saved" || view.Program != fileImage(t, codex).Program() {
			t.Fatalf("Connect: %+v %v", view, err)
		}
	})
}

// A Connect on a slow computer takes the time it needs. Cancel and a closed
// window end a change that never finishes, and the next Connect completes it.
func TestConnectTakesTheTimeItNeeds(t *testing.T) {
	gateway, _, codex, vendor := shippedAgentPrograms(t)
	standInCommands(t)
	saved := startsEarlierHelper
	startsEarlierHelper = func(setup.AgentParty, string) bool { return false }
	t.Cleanup(func() { startsEarlierHelper = saved })
	name := "codex"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	program := filepath.Join(t.TempDir(), name)
	raw, err := os.ReadFile(vendor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(t.TempDir(), "connections")
	if err := privatedir.Make(dir); err != nil {
		t.Fatal(err)
	}
	hold := func(program string) func(context.Context) (claudePanelImage, error) {
		return func(context.Context) (claudePanelImage, error) { return fileImage(t, program), nil }
	}
	open := func() *codexPanelConnections {
		c := &codexPanelConnections{title: codexConnectionTitle, platform: func() bool { return true }, manager: hold(gateway), command: runCodexPanelCommand,
			state: func() (string, error) { return dir, nil }, prepare: hold(codex),
			enroll: func(context.Context, claudePanelImage) (string, error) { return "enrolled", nil },
			admit: func(ctx context.Context, image claudePanelImage) (claudePanelImage, error) {
				return fileImage(t, image.Program()), nil
			},
			cli: func(context.Context) (claudePanelCLI, error) { return fileCLI{fileImage(t, program)}, nil }}
		c.declare = c.declareCompanion
		return c
	}
	work := func(text string) {
		_ = os.Remove(filepath.Join(home, "fake-started"))
		if text == "" {
			if err := os.Remove(filepath.Join(home, "fake-work")); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := os.WriteFile(filepath.Join(home, "fake-work"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	connect := func(c *codexPanelConnections) (codexConnectionView, error) {
		view, err := c.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return c.change(t.Context(), false, view.Revision)
	}
	started := func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			if _, err := os.Stat(filepath.Join(home, "fake-started")); err == nil {
				return
			}
			select {
			case <-t.Context().Done():
				t.Fatal("the change never started")
			case <-tick.C:
			}
		}
	}
	interrupted := func(c *codexPanelConnections, end func()) {
		work("hang")
		done := make(chan error, 1)
		go func() { _, err := connect(c); done <- err }()
		started()
		end()
		if err := <-done; err == nil {
			t.Fatal("an ended Connect reported success")
		}
		work("")
		next := open()
		defer next.close()
		if view, err := connect(next); err != nil || view.Registration != "saved" {
			t.Fatalf("the next Connect: %+v %v", view, err)
		}
		if view, err := next.change(t.Context(), true, mustRead(t, next).Revision); err != nil || view.Registration != "absent" {
			t.Fatalf("Disconnect: %+v %v", view, err)
		}
	}

	t.Run("slow", func(t *testing.T) {
		work("40s")
		c := open()
		defer c.close()
		if view, err := connect(c); err != nil || !view.Owned || view.Registration != "saved" {
			t.Fatalf("Connect on a slow computer: %+v %v", view, err)
		}
		work("")
		if view, err := c.change(t.Context(), true, mustRead(t, c).Revision); err != nil || view.Registration != "absent" {
			t.Fatalf("Disconnect: %+v %v", view, err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		c := open()
		defer c.close()
		interrupted(c, c.cancelAction)
	})
	t.Run("close", func(t *testing.T) {
		c := open()
		interrupted(c, func() { go c.close() })
	})
}

func mustRead(t *testing.T, c *codexPanelConnections) codexConnectionView {
	t.Helper()
	view, err := c.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return view
}
