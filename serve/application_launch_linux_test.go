//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
)

// standInManager is a user bus with a systemd user manager on it. It answers
// Hello, AddMatch, Subscribe, GetNameOwner, the manager's Environment, StartTransientUnit,
// GetUnit, a unit's MainPID and StopUnit, records each call by member, and
// sends JobRemoved with result after each start.
type standInManager struct {
	environment []any
	result      string
	mainPID     uint32
	refuseExec  bool
	mu          sync.Mutex
	calls       map[string][][]any
}

func (m *standInManager) bodies(member string) [][]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]any{}, m.calls[member]...)
}

// serveUserBus listens at <runtime>/bus, where the runtime finds its user bus.
func serveUserBus(t *testing.T, runtime string, m *standInManager) {
	t.Helper()
	m.calls = map[string][][]any{}
	if m.result == "" {
		m.result = "done"
	}
	listener, err := net.Listen("unix", filepath.Join(runtime, "bus"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go m.serve(conn)
		}
	}()
}

func (m *standInManager) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	if _, err := r.ReadString('\n'); err != nil {
		return
	}
	if _, err := io.WriteString(conn, "OK 00112233445566778899aabbccddeeff\r\n"); err != nil {
		return
	}
	if _, err := r.ReadString('\n'); err != nil {
		return
	}
	var serial uint32
	send := func(out *dbus.Message) bool {
		serial++
		out.Serial = serial
		raw, err := dbus.EncodeMessage(out)
		if err != nil {
			return false
		}
		_, err = conn.Write(raw)
		return err == nil
	}
	for {
		call, err := dbus.ReadMessage(r)
		if err != nil {
			return
		}
		m.mu.Lock()
		m.calls[call.Member] = append(m.calls[call.Member], call.Body)
		m.mu.Unlock()
		reply := &dbus.Message{Type: dbus.MethodReturn, ReplySerial: call.Serial}
		var after *dbus.Message
		switch call.Member {
		case "Hello":
			reply.Signature, reply.Body = "s", []any{":1.7"}
		case "AddMatch", "Subscribe", "StopUnit":
		case "GetNameOwner":
			reply.Signature, reply.Body = "s", []any{":1.1"}
		case "Get":
			if call.Body[0] == "org.freedesktop.systemd1.Service" {
				reply.Signature, reply.Body = "v", []any{dbus.Variant{Sig: "u", Value: m.mainPID}}
			} else {
				reply.Signature, reply.Body = "v", []any{dbus.Variant{Sig: "as", Value: m.environment}}
			}
		case "GetUnit":
			reply.Signature, reply.Body = "o", []any{dbus.ObjectPath("/org/freedesktop/systemd1/unit/app")}
		case "StartTransientUnit":
			if m.refuseExec && strings.Contains(fmtProperties(call.Body), "Type=exec") {
				reply = &dbus.Message{Type: dbus.Error, ReplySerial: call.Serial, ErrorName: "org.freedesktop.DBus.Error.InvalidArgs", Signature: "s", Body: []any{"Failed to parse service type exec"}}
				break
			}
			job := dbus.ObjectPath("/org/freedesktop/systemd1/job/1")
			reply.Signature, reply.Body = "o", []any{job}
			after = &dbus.Message{Type: dbus.Signal, Sender: ":1.1", Path: "/org/freedesktop/systemd1", Interface: "org.freedesktop.systemd1.Manager", Member: "JobRemoved",
				Signature: "uoss", Body: []any{uint32(1), job, call.Body[0], m.result}}
		default:
			reply = &dbus.Message{Type: dbus.Error, ReplySerial: call.Serial, ErrorName: "org.freedesktop.DBus.Error.UnknownMethod", Signature: "s", Body: []any{call.Member}}
		}
		if !send(reply) || after != nil && !send(after) {
			return
		}
	}
}

// fmtProperties writes a StartTransientUnit body's string properties as
// Name=value lines.
func fmtProperties(body []any) string {
	var b strings.Builder
	for _, p := range body[2].([]any) {
		pair := p.([]any)
		if v, ok := pair[1].(dbus.Variant).Value.(string); ok {
			b.WriteString(pair[0].(string) + "=" + v + "\n")
		}
	}
	return b.String()
}

// openEnvironment points the runtime at a private runtime folder and sets
// its own session variables.
func openEnvironment(t *testing.T, session, display string) string {
	t.Helper()
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	t.Setenv("XDG_SESSION_ID", session)
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", display)
	return runtime
}

func skipAsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens nothing; run as a user account")
	}
}

// literalArguments are arguments the manager would expand if they reached it
// unescaped.
var literalArguments = []string{"$HOME", "a${X}b", "100$$", "%h"}

func TestLinuxOpenStartsTransientUnitWithManagerDisplay(t *testing.T) {
	skipAsRoot(t)
	self := testProgram(t)
	runtime := openEnvironment(t, "", "")
	m := &standInManager{environment: []any{"HOME=/home/a", "WAYLAND_DISPLAY=wayland-0"}, mainPID: uint32(os.Getpid())}
	serveUserBus(t, runtime, m)
	if err := launchApplication(t.Context(), self, literalArguments); err != nil {
		t.Fatal(err)
	}
	starts := m.bodies("StartTransientUnit")
	if len(starts) != 1 {
		t.Fatalf("StartTransientUnit calls: %d", len(starts))
	}
	body := starts[0]
	name, _ := body[0].(string)
	if !strings.HasPrefix(name, "app-openabstractions-") || !strings.Contains(name, "@") || !strings.HasSuffix(name, ".service") || body[1] != "fail" {
		t.Fatalf("unit %q mode %v", name, body[1])
	}
	properties := map[any]any{}
	for _, p := range body[2].([]any) {
		pair := p.([]any)
		properties[pair[0]] = pair[1].(dbus.Variant).Value
	}
	if properties["Slice"] != "app.slice" || properties["Type"] != "exec" {
		t.Fatalf("properties %v", properties)
	}
	if _, ok := properties["Environment"]; ok {
		t.Fatal("the unit carries an environment")
	}
	exec := properties["ExecStart"].([]any)[0].([]any)
	if want := []any{self, "$$HOME", "a$${X}b", "100$$$$", "%h"}; exec[0] != self || !reflect.DeepEqual(exec[1], want) {
		t.Fatalf("ExecStart %v, want %v", exec, want)
	}
	if len(m.bodies("Subscribe")) != 1 || len(m.bodies("StopUnit")) != 0 {
		t.Fatal("the start was not watched, or the unit was stopped")
	}
}

func TestLinuxOpenReportsAProgramThatCannotStart(t *testing.T) {
	skipAsRoot(t)
	self := testProgram(t)
	runtime := openEnvironment(t, "", "")
	failed := &standInManager{environment: []any{"DISPLAY=:0"}, result: "failed"}
	serveUserBus(t, runtime, failed)
	if err := launchApplication(t.Context(), self, nil); err == nil || !strings.Contains(err.Error(), "could not start") {
		t.Fatalf("a failed start job: %v", err)
	}

	runtime = openEnvironment(t, "", "")
	other := &standInManager{environment: []any{"DISPLAY=:0"}, mainPID: uint32(os.Getppid())}
	serveUserBus(t, runtime, other)
	if err := launchApplication(t.Context(), self, nil); err == nil {
		t.Fatal("a unit running another program was accepted")
	}
	if len(other.bodies("StopUnit")) != 1 {
		t.Fatal("the unit running another program was left running")
	}
}

func TestLinuxOpenWithoutTypeExecStartsAsSimple(t *testing.T) {
	skipAsRoot(t)
	self := testProgram(t)
	runtime := openEnvironment(t, "", "")
	m := &standInManager{environment: []any{"DISPLAY=:0"}, refuseExec: true}
	serveUserBus(t, runtime, m)
	if err := launchApplication(t.Context(), self, nil); err != nil {
		t.Fatal(err)
	}
	starts := m.bodies("StartTransientUnit")
	if len(starts) != 2 || !strings.Contains(fmtProperties(starts[1]), "Type=simple") {
		t.Fatalf("starts: %v", starts)
	}
}

func TestLinuxOpenFallsBackToSessionEnvironment(t *testing.T) {
	skipAsRoot(t)
	openEnvironment(t, "2", ":0")
	marker := filepath.Join(t.TempDir(), "started")
	if err := syscall.Mkfifo(marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := launchApplication(t.Context(), "/bin/sh", []string{"-c", "echo > " + marker}); err != nil {
		t.Fatalf("without a user bus the session rule refused: %v", err)
	}
	readStarted(t, t.Context(), marker)
}

func TestLinuxOpenRefusesWithoutDisplay(t *testing.T) {
	skipAsRoot(t)
	runtime := openEnvironment(t, "", "")
	m := &standInManager{environment: []any{"HOME=/home/a"}}
	serveUserBus(t, runtime, m)
	marker := filepath.Join(t.TempDir(), "started")
	if err := launchApplication(t.Context(), "/bin/sh", []string{"-c", "touch " + marker}); !errors.Is(err, errNoDesktop) {
		t.Fatalf("open without any display: %v", err)
	}
	if len(m.bodies("StartTransientUnit")) != 0 {
		t.Fatal("a unit started without a display")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program ran")
	}
}

// TestLinuxOpenOnRealUserManager reads the account's real user manager and,
// when it holds a display, opens a short program through it that writes its
// arguments back.
func TestLinuxOpenOnRealUserManager(t *testing.T) {
	skipAsRoot(t)
	ctx := t.Context()
	conn, err := dialUserBus(ctx, nil)
	if err != nil {
		t.Skipf("no user bus for this account: %v", err)
	}
	display, err := managerDisplay(ctx, conn)
	_ = conn.Close()
	if err != nil {
		t.Skipf("no systemd user manager on the user bus: %v", err)
	}
	if display == "" {
		t.Skip("the user manager holds no display; no desktop session is open")
	}
	marker := filepath.Join(t.TempDir(), "started")
	if err := syscall.Mkfifo(marker, 0o600); err != nil {
		t.Fatal(err)
	}
	arguments := append([]string{"-c", `printf '%s\n' "$@" > "$0"`, marker}, literalArguments...)
	if err := launchApplication(ctx, "/bin/sh", arguments); err != nil {
		t.Fatal(err)
	}
	if got := readStarted(t, ctx, marker); got != strings.Join(literalArguments, "\n")+"\n" {
		t.Fatalf("the program received %q", got)
	}
}

// readStarted returns what the program writes into the FIFO at path.
func readStarted(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	type read struct {
		text string
		err  error
	}
	done := make(chan read, 1)
	go func() {
		b, err := os.ReadFile(path)
		done <- read{string(b), err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.text
	case <-ctx.Done():
		t.Fatal("the program did not run")
	}
	return ""
}
