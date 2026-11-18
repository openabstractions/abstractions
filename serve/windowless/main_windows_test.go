package main

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const fakeRuntime = `package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

func main() {
	os.WriteFile(os.Getenv("OA_STUB_TEST_RECORD"), []byte(strings.Join(os.Args[1:], "\n")+restart()), 0o600)
	os.Exit(7)
}

// restart reads the parent stub's Restart Manager registration.
func restart() string {
	parent, err := syscall.OpenProcess(0x0010|0x0400, false, uint32(os.Getppid()))
	if err != nil {
		return "\nrestart: " + err.Error()
	}
	defer syscall.CloseHandle(parent)
	buf := make([]uint16, 1024)
	size, flags := uint32(len(buf)), uint32(0)
	hr, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetApplicationRestartSettings").Call(uintptr(parent),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&flags)))
	if hr != 0 {
		return fmt.Sprintf("\nrestart: none %#x", uint32(hr))
	}
	return fmt.Sprintf("\nrestart: %s %#x", syscall.UTF16ToString(buf[:size]), flags)
}
`

// stubBesideFakeRuntime builds the stub beside a fake openabstractions.exe
// that records its arguments and its parent's restart registration, and exits 7.
func stubBesideFakeRuntime(t *testing.T) (stub, dir string) {
	t.Helper()
	dir = t.TempDir()
	fake := filepath.Join(dir, "fake")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "main.go"), []byte(fakeRuntime), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "go.mod"), []byte("module fake\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(dir, "tools")
	build := func(cwd, out string, env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("go", append([]string{"build", "-o", out}, args...)...)
		cmd.Dir, cmd.Env = cwd, append(os.Environ(), env...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", out, err, output)
		}
	}
	build(fake, filepath.Join(tools, "openabstractions.exe"), []string{"GOWORK=off", "GOFLAGS="}, ".")
	stub = filepath.Join(tools, "openabstractionsw.exe")
	build(".", stub, nil, "-ldflags=-H=windowsgui", ".")
	return stub, dir
}

// runStub runs the stub with args and returns what the fake runtime recorded.
func runStub(t *testing.T, stub, dir string, args ...string) string {
	t.Helper()
	record := filepath.Join(dir, "args.txt")
	run := exec.Command(stub, args...)
	run.Dir = dir
	run.Env = append(os.Environ(), "OA_STUB_TEST_RECORD="+record)
	err := run.Run()
	if run.ProcessState == nil || run.ProcessState.ExitCode() != 7 {
		t.Fatalf("stub exit = %v (%v), want the runtime's 7", run.ProcessState, err)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("the runtime beside the stub did not run: %v", err)
	}
	return string(got)
}

// The stub starts openabstractions.exe from its own folder with its own
// arguments and returns its exit status. It links no OA client: identity
// compares signers and facade supervision contains the target.
func TestStubStartsTheRuntimeBesideItAndMakesNoOACall(t *testing.T) {
	files := token.NewFileSet()
	for _, name := range []string{"main_windows.go", "session_windows.go"} {
		source, err := parser.ParseFile(files, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range source.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if strings.Contains(path, ".") && path != "golang.org/x/sys/windows" && path != "github.com/openabstractions/abstraction-identity" &&
				path != "github.com/openabstractions/abstraction-facade/go/supervision" {
				t.Errorf("the stub imports %s; it makes no OA call and links only the signer check and supervision", path)
			}
		}
	}
	stub, dir := stubBesideFakeRuntime(t)
	got := runStub(t, stub, dir, "serve", "supervisor", "two words", `quote"d`)
	if want := "serve\nsupervisor\ntwo words\nquote\"d\nrestart: none 0x80070490"; got != want {
		t.Fatalf("runtime record = %q, want %q", got, want)
	}
}

// For the host command the stub registers itself with Restart Manager, so a
// restart after an update starts the windowless stub and opens no console.
func TestStubRegistersTheHostCommandForRestart(t *testing.T) {
	stub, dir := stubBesideFakeRuntime(t)
	got := runStub(t, stub, dir, "serve", "supervisor")
	if want := "serve\nsupervisor\nrestart: serve supervisor 0xb"; got != want {
		t.Fatalf("runtime record = %q, want %q", got, want)
	}
}
