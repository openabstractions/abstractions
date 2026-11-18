package plug_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// folderHost is an agent program kept in one folder: its executable, and a
// settings file whose presence is the plug's connection.
type folderHost struct{ dir string }

func (h folderHost) Program(context.Context) (plug.Program, error) {
	path := filepath.Join(h.dir, "agent.exe")
	if _, err := os.Stat(path); err != nil {
		return plug.Program{}, plug.ErrNotFound
	}
	return plug.Program{Path: path, Install: h.dir}, nil
}

func (folderHost) Running(context.Context) (bool, error) { return false, nil }

func (h folderHost) TurnCommand(_ context.Context, t plug.Turn) (plug.Command, error) {
	if t.Resume == nil {
		return plug.Command{}, plug.ErrUnsupported
	}
	return plug.Command{Program: filepath.Join(h.dir, "agent.exe"), Args: []string{"--resume", t.Resume.HostChat, t.Pointer}}, nil
}

func (folderHost) ChatOf(_ context.Context, meta []byte) (messages.ChatBinding, error) {
	var m struct {
		Chat string `json:"chat"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Chat == "" {
		return messages.ChatBinding{}, plug.ErrNotFound
	}
	return messages.ChatBinding{ChatID: m.Chat, ChatTitle: "fixture chat"}, nil
}

func (h folderHost) settings() string { return filepath.Join(h.dir, "mcp.json") }

func (h folderHost) Connection(context.Context) (plug.Connection, error) {
	if _, err := os.Stat(h.settings()); err != nil {
		return plug.Connection{Detail: "The plug is not in the agent's settings."}, nil
	}
	return plug.Connection{Connected: true}, nil
}

func (h folderHost) UpdateConnection(context.Context) error {
	return os.WriteFile(h.settings(), []byte(`{}`), 0o600)
}

func (h folderHost) RemoveConnection(context.Context) error {
	if err := os.Remove(h.settings()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return plug.ErrUnavailable
	}
	return nil
}

func TestPlugtestAcceptsAConformingHost(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.exe"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	plugtest.Check(t, folderHost{dir}, plugtest.Fixture{
		Installed: true,
		ChatMeta:  []byte(`{"chat":"c1"}`),
		Turns: []plug.Turn{
			{Inbox: "i1", Pointer: "p"},
			{Inbox: "i1", Pointer: "p", Resume: &plug.Resume{HostChat: "h1"}},
		},
		Connects: true,
	})
}

// TestPlugIsDetached lists the plug packages' dependencies outside any Go
// workspace: a plug's author builds against the gateway module and the
// published modules only. The facade module comes from its source in this
// tree, which its next publish carries; so does every other workspace module
// the gateway requires, since the release publishes them together.
func TestPlugIsDetached(t *testing.T) {
	gomod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	work, err := os.ReadFile(privateInput(t, "..", "..", "..", "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	replaces := siblingReplaces(t, string(gomod), string(work), filepath.Join("..", "..", ".."))
	modfile := filepath.Join(t.TempDir(), "go.mod")
	overlay := string(gomod) + "\n" + replaces
	if err := os.WriteFile(modfile, []byte(overlay), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _ := os.ReadFile("../go.sum")
	if err := os.WriteFile(strings.TrimSuffix(modfile, ".mod")+".sum", sum, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "list", "-mod=mod", "-modfile="+modfile, "-deps", "./...")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list: %v", err)
	}
	const own = "github.com/openabstractions/abstractions/"
	runtime := []string{"integrations", "nativecli", "startprofile", "cacheproducer", "connector"}
	// The agent connection serves a Host-backed chat and still holds the
	// per-agent files, which pull in these runtime packages. They are
	// allowed as dependencies of the agent connection only, until the
	// per-agent files leave it.
	allowed := map[string]bool{}
	for _, p := range []string{"integrations", "nativecli", "startprofile", "cacheproducer", "connector/setupio", "connector/claude-plugin/hooks"} {
		allowed[own+"mcp-gateway/gateway/"+p] = true
	}
	for _, p := range strings.Fields(string(out)) {
		if allowed[p] {
			continue
		}
		if strings.HasPrefix(p, own) && !strings.HasPrefix(p, own+"mcp-gateway/gateway") {
			t.Errorf("package plug depends on %s, outside its public modules", p)
		}
		for _, r := range runtime {
			if p == own+"mcp-gateway/gateway/"+r || strings.HasPrefix(p, own+"mcp-gateway/gateway/"+r+"/") {
				t.Errorf("package plug depends on %s, a runtime package", p)
			}
		}
	}
}

func TestMainRefusesDocumentsOutsideTheContract(t *testing.T) {
	saved := os.Args
	t.Cleanup(func() { os.Args = saved })
	os.Args = saved[:1]
	if code := plug.Main(nil, []byte(`{}`), []byte(`{}`)); code != 2 {
		t.Fatalf("Main with empty documents = %d; want 2", code)
	}
}

// A setup command sent to a plug fails before the plug reads its documents
// or reaches a runtime.
func TestMainRefusesACommandItDoesNotKnow(t *testing.T) {
	saved, stderr := os.Args, os.Stderr
	t.Cleanup(func() { os.Args, os.Stderr = saved, stderr })
	said, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer said.Close()
	os.Stderr = said
	os.Args = []string{"oa-example-integration.exe", "connect", "claude"}
	if code := plug.Main(nil, nil, nil); code != 2 {
		t.Fatalf("Main with a setup command = %d; want 2", code)
	}
	line, err := os.ReadFile(said.Name())
	if err != nil || !strings.Contains(string(line), `oa-example-integration.exe does not know the command "connect".`) {
		t.Fatalf("the refusal line: %q %v", line, err)
	}
}

// siblingReplaces returns a replace line for each go.work module that the
// gateway's go.mod requires, pointing it at its source in this tree.
func siblingReplaces(t *testing.T, gomod, work, root string) string {
	t.Helper()
	required := map[string]bool{}
	for _, line := range strings.Split(gomod, "\n") {
		if f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require ")); len(f) >= 2 && strings.HasPrefix(f[0], "github.com/openabstractions/") {
			required[f[0]] = true
		}
	}
	var out strings.Builder
	for _, line := range strings.Split(work, "\n") {
		dir := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "use ")), "\"")
		// The private go.work names its modules relative to the tree; a
		// public run's names its cloned siblings by absolute path.
		switch {
		case filepath.IsAbs(dir):
		case strings.HasPrefix(dir, "./") || strings.HasPrefix(dir, "../"):
			dir = filepath.Join(root, dir)
		default:
			continue
		}
		mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(mod), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "module" && required[f[1]] {
				abs, err := filepath.Abs(dir)
				if err != nil {
					t.Fatal(err)
				}
				out.WriteString("replace " + f[1] + " => " + strconv.Quote(filepath.ToSlash(abs)) + "\n")
			}
		}
	}
	return out.String()
}
