package example

import (
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// runtimeVariable names a built openabstractions program; without it the
// test builds the runtime from this checkout's serve folder.
const runtimeVariable = "OA_CONTRACT_RUNTIME"

//go:embed cmd/oa-example-integration/application-manifest.json
var contractApplication []byte

//go:embed cmd/oa-example-integration/panel-manifest.json
var contractPanel []byte

// contractMain runs the test binary as the reference plug against the
// isolated runtime plugtest names; ok is false outside the contract run.
func contractMain() (int, bool) {
	self, _ := os.Executable()
	return plugtest.Main(Host{Root: Home(), Plug: self}, contractApplication, contractPanel)
}

// The reference plug passes the agent contract against the real runtime.
func TestReferencePlugContract(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an isolated runtime")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	plugProgram := filepath.Join(bin, exe("oa-example-integration"))
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugProgram, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	goBuild(t, ".", "./cmd/example-agent", Executable(home))
	if err := os.WriteFile(filepath.Join(home, "bin", "version"), []byte("1.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Host{Root: home, Plug: plugProgram}).UpdateConnection(t.Context()); err != nil {
		t.Fatal(err)
	}
	oa := os.Getenv(runtimeVariable)
	if oa == "" {
		oa = goBuild(t, filepath.Join("..", "..", "serve"), ".", filepath.Join(bin, exe("openabstractions")))
	}
	// Both chats run in one project folder of the test home.
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	plugtest.RunContract(t, plugtest.ContractCase{
		Runtime:     oa,
		Plug:        plugProgram,
		Application: contractApplication,
		Panel:       contractPanel,
		Env:         []string{HomeVariable + "=" + home},
		Chats: [2]plugtest.ContractChat{
			{Meta: chatMeta(t, "chat-a", "Sender", project)},
			{Meta: chatMeta(t, "chat-b", "Receiver", project)},
		},
	})
}

func chatMeta(t *testing.T, chat, title, folder string) json.RawMessage {
	raw, err := json.Marshal(map[string]string{MetaChat: chat, MetaTitle: title, MetaFolder: folder})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// goBuild builds pkg from dir into out and returns out's absolute path.
func goBuild(t *testing.T, dir, pkg, out string) string {
	t.Helper()
	out, err := filepath.Abs(out)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", out, pkg)
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s in %s: %v\n%s", pkg, dir, err, raw)
	}
	return out
}
