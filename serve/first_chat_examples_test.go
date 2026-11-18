package main

import (
	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// firstChatExample is one language's example in examples/first-chat: build
// returns the argv that runs it and the program image the gateway binds.
type firstChatExample struct {
	name  string
	build func(t *testing.T, dir, out string) (argv []string, program string)
}

// firstChatTool finds the first of names on PATH and skips the language
// when none is there.
func firstChatTool(t *testing.T, names ...string) string {
	t.Helper()
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skipf("none of %v is on PATH", names)
	return ""
}

// firstChatBuild runs one build step in dir.
func firstChatBuild(t *testing.T, dir string, env []string, argv ...string) string {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
	return strings.TrimSpace(string(out))
}

func firstChatExecutable(out, name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(out, name)
}

var firstChatExamples = []firstChatExample{
	{"python", func(t *testing.T, dir, _ string) ([]string, string) {
		python, args, program := scriptPython(t)
		return append(append([]string{python}, args...), filepath.Join(dir, "first_chat.py")), program
	}},
	{"javascript", func(t *testing.T, dir, _ string) ([]string, string) {
		node := firstChatTool(t, "node")
		return []string{node, filepath.Join(dir, "first_chat.mjs")}, firstChatBuild(t, dir, nil, node, "-p", "process.execPath")
	}},
	{"go", func(t *testing.T, dir, out string) ([]string, string) {
		exe := firstChatExecutable(out, "first-chat-go")
		firstChatBuild(t, filepath.Join(dir, "go"), []string{"GOWORK=off"}, firstChatTool(t, "go"), "build", "-buildvcs=false", "-o", exe, ".")
		return []string{exe}, exe
	}},
	{"rust", func(t *testing.T, dir, out string) ([]string, string) {
		exe := firstChatExecutable(out, "first-chat-rust")
		firstChatBuild(t, filepath.Join(dir, "rust"), nil, firstChatTool(t, "rustc"), "--edition", "2021", "main.rs", "-o", exe)
		return []string{exe}, exe
	}},
	{"cpp", func(t *testing.T, dir, out string) ([]string, string) {
		exe := firstChatExecutable(out, "first-chat-cpp")
		argv := []string{firstChatTool(t, "c++", "g++", "clang++"), "-std=c++17", "main.cpp", "-o", exe}
		if runtime.GOOS == "windows" {
			// MinGW: Winsock, with its runtime linked in so the program
			// runs without the compiler's folder on PATH.
			argv = append(argv, "-static", "-lws2_32")
		}
		firstChatBuild(t, filepath.Join(dir, "cpp"), nil, argv...)
		return []string{exe}, exe
	}},
}

// TestFirstChatExamples is the five-minute developer start
// (DEV-FIVE-MINUTE-START, docs/developer-start.md). Each language's example
// builds with its own toolchain and runs against the runtime's open gateway
// with the person's journey: its first call lists the served model, its chat
// request is held on the program's first-use question (INF-W10), the person
// allows it as the Panel answers, and the example prints the model's reply.
func TestFirstChatExamples(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	dir, err := filepath.Abs(privateInput(t, "..", "examples", "first-chat"))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	engine := startGatewayEngine(t)
	// The gateway opens with the runtime, as a restart reopens the person's
	// setting: a window opened at start holds a call for its first-use
	// answer like one the Panel's switch opens.
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	env := []string{"OPENAI_BASE_URL=http://" + options.gateway + "/v1", "OPENAI_API_KEY=any-text", "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1"}
	for _, example := range firstChatExamples {
		t.Run(example.name, func(t *testing.T) {
			argv, program := example.build(t, dir, out)
			ctx, cancel := context.WithTimeout(t.Context(), 2*runtimeWait)
			defer cancel()
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			var stdout, stderr bytes.Buffer
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, append(os.Environ(), env...), &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			var question string
			eventually(t, runtimeWait, example.name+"'s first-use question", func() bool {
				for _, q := range pendingFirstUse(t, options) {
					if oasetup.SamePrograms(q.About, program) {
						question = q.ID
					}
				}
				return question != ""
			})
			answerFirstUse(t, options, question, "allow")
			select {
			case err := <-done:
				if got := strings.TrimSpace(stdout.String()); err != nil || got != "Hello through the runtime" {
					t.Fatalf("%s: %v, printed %q\n%s", example.name, err, got, stderr.String())
				}
			case <-time.After(runtimeWait):
				t.Fatalf("%s did not finish after the Allow\n%s", example.name, stderr.String())
			}
		})
	}
}
