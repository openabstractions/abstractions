package example

import (
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// runtimeVariable names a built openabstractions program; without it the
// test builds the runtime from this checkout's serve module.
const runtimeVariable = "OA_CONTRACT_RUNTIME"

// runtimePackage is the runtime's main package. The test builds it by this
// path, so the Go workspace of this module holds the serve module.
const runtimePackage = "github.com/openabstractions/abstractions/serve"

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
	runReferenceContract(t, contractRelease{})
}

// An open chat of release N moves to release N+1, a second build of the
// reference plug, when N+1 is placed at N's path in the folder a Setup
// installs into: no Connect and no question. Placed unsigned in a folder
// the person can write, N+1 is refused and the chat stays with N until the
// person connects that build.
func TestOpenChatMovesToNextRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("starts an isolated runtime")
	}
	next := filepath.Join(t.TempDir(), exe("oa-example-integration-next"))
	cmd := exec.CommandContext(t.Context(), "go", "test", "-c", "-o", next, "-ldflags=-buildid=oa-example-next-release", "-tags="+testBuildTags(), ".")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the next release: %v\n%s", err, raw)
	}
	t.Run("setup_folder", func(t *testing.T) {
		runReferenceContract(t, contractRelease{next: next, machineOwned: true})
	})
	t.Run("person_folder", func(t *testing.T) {
		runReferenceContract(t, contractRelease{next: next})
	})
	t.Run("person_folder_allow", func(t *testing.T) {
		runReferenceContract(t, contractRelease{next: next, allowed: true})
	})
}

// contractRelease is the plug's next release for the contract run: next, a
// build placed while chats are open, and whether the plug lies in a folder
// the runtime treats as a Setup's.
type contractRelease struct {
	next         string
	machineOwned bool
	// allowed has the person answer Allow to the question about the
	// next release instead of pressing Connect.
	allowed bool
}

// runReferenceContract runs the agent contract on a copy of this test
// binary.
func runReferenceContract(t *testing.T, release contractRelease) {
	if testing.Short() {
		t.Skip("starts an isolated runtime")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	integrations := filepath.Join(t.TempDir(), "integrations")
	if err := os.MkdirAll(integrations, 0o700); err != nil {
		t.Fatal(err)
	}
	plugProgram := filepath.Join(integrations, exe("oa-example-integration"))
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
	env := []string{HomeVariable + "=" + home}
	oa := os.Getenv(runtimeVariable)
	if release.machineOwned {
		// A runtime built for identity tests treats this one folder as a
		// Setup's folder in Program Files.
		oa = goBuild(t, ".", runtimePackage, filepath.Join(bin, exe("openabstractions")), "-tags=oa_identitytest")
		env = append(env, "OA_IDENTITYTEST_MACHINE_OWNED="+integrations)
	} else if oa == "" {
		oa = goBuild(t, ".", runtimePackage, filepath.Join(bin, exe("openabstractions")))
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
		// example-agent's hooks call these plug tools. Its person-turn hook
		// calls ToolPersonTurn, which no plug serves; that call is left out
		// here until the person-turn signal of a hook is decided.
		HostPieceCalls:   []string{ToolChatStart, ToolChatEnd},
		Panel:            contractPanel,
		NextPlugAdmitted: release.machineOwned,
		NextPlug:         release.next,
		NextPlugAllowed:  release.allowed,
		Env:              env,
		AgentPrograms:    filepath.Dir(Executable(home)),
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
func goBuild(t *testing.T, dir, pkg, out string, flags ...string) string {
	t.Helper()
	out, err := filepath.Abs(out)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", append(append([]string{"build"}, flags...), "-o", out, pkg)...)
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s in %s: %v\n%s", pkg, dir, err, raw)
	}
	return out
}

// testBuildTags are the build tags of this test binary, so the next release
// counts its stand-in agent programs as the first release does.
func testBuildTags() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-tags" {
				return setting.Value
			}
		}
	}
	return ""
}
