//go:build linux

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
)

const (
	systemdBus     = "org.freedesktop.systemd1"
	systemdPath    = "/org/freedesktop/systemd1"
	systemdManager = "org.freedesktop.systemd1.Manager"
)

var errNoDesktop = errors.New("application activation requires an identified graphical user session")

// launchApplication opens program on the desktop the user manager holds: it
// reads the manager's environment over this account's user bus and, when that
// names a display, starts the program as a transient unit in app.slice, as
// desktop launchers do. Without the user bus or a display there, the program
// starts as a child of the runtime when the runtime's own environment is one
// login's graphical session. Root opens nothing.
func launchApplication(ctx context.Context, program string, arguments []string) error {
	if os.Geteuid() == 0 {
		return errNoDesktop
	}
	jobs := make(chan *dbus.Message, 64)
	conn, err := dialUserBus(ctx, func(m *dbus.Message) {
		if m.Member == "JobRemoved" {
			select {
			case jobs <- m:
			default:
			}
		}
	})
	if err != nil {
		log.Printf("applications: the user bus is unavailable for %q, opening in the runtime's session: %v", program, err)
		return launchInRuntimeSession(program, arguments)
	}
	defer conn.Close()
	display, err := managerDisplay(ctx, conn)
	if err != nil || display == "" {
		log.Printf("applications: the user manager holds no display for %q, opening in the runtime's session: %v", program, err)
		return launchInRuntimeSession(program, arguments)
	}
	unit, err := startAppUnit(ctx, conn, jobs, program, arguments)
	if err != nil {
		return err
	}
	log.Printf("applications: opened %q as %s on %s", program, unit, display)
	return nil
}

// launchInRuntimeSession starts program as the runtime's child when the
// runtime runs inside one login with a display.
func launchInRuntimeSession(program string, arguments []string) error {
	display := os.Getenv("WAYLAND_DISPLAY")
	if display == "" {
		display = os.Getenv("DISPLAY")
	}
	if os.Getenv("XDG_SESSION_ID") == "" || sessionRuntimeDir() == "" || display == "" {
		return errNoDesktop
	}
	command := exec.Command(program, arguments...)
	if err := command.Start(); err != nil {
		return err
	}
	log.Printf("applications: opened %q in session %s on %s", program, os.Getenv("XDG_SESSION_ID"), display)
	go func() { _ = command.Wait() }()
	return nil
}

// sessionRuntimeDir is the runtime folder the desktop session names, or "".
func sessionRuntimeDir() string { return os.Getenv("XDG_RUNTIME_DIR") }

// userRuntimeDir is the session's runtime folder, else the account's folder
// under /run/user.
func userRuntimeDir() string {
	if dir := sessionRuntimeDir(); dir != "" {
		return dir
	}
	return "/run/user/" + strconv.Itoa(os.Getuid())
}

// dialUserBus connects to the user bus at <runtime dir>/bus. The runtime
// folder must be a 0700 folder of this account, and the bus peer must run as
// this account. signal receives the signals the connection's match rules
// select.
func dialUserBus(ctx context.Context, signal func(*dbus.Message)) (*dbus.Conn, error) {
	dir := userRuntimeDir()
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm() != 0o700 {
		return nil, fmt.Errorf("runtime folder %s is not this account's private folder", dir)
	}
	var d net.Dialer
	raw, err := d.DialContext(ctx, "unix", filepath.Join(dir, "bus"))
	if err != nil {
		return nil, err
	}
	if err := checkPeerIsThisAccount(raw); err != nil {
		//unchecked: the stream is refused before any message
		_ = raw.Close()
		return nil, err
	}
	conn, err := dbus.NewConn(raw, os.Getuid(), signal)
	if err != nil {
		//unchecked: the stream failed authentication and carries nothing else
		_ = raw.Close()
		return nil, err
	}
	if _, err := conn.Hello(ctx); err != nil {
		//unchecked: the registration failure is the error returned
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func checkPeerIsThisAccount(raw net.Conn) error {
	unix, ok := raw.(*net.UnixConn)
	if !ok {
		return errors.New("user bus is not a local stream")
	}
	sc, err := unix.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := sc.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("user bus peer runs as uid %d", cred.Uid)
	}
	return nil
}

// managerDisplay reads the user manager's Environment property and returns
// its WAYLAND_DISPLAY, else its DISPLAY, else "".
func managerDisplay(ctx context.Context, conn *dbus.Conn) (string, error) {
	reply, err := conn.Call(ctx, systemdBus, systemdPath, "org.freedesktop.DBus.Properties", "Get", systemdManager, "Environment")
	if err != nil {
		return "", err
	}
	var entries []any
	if len(reply.Body) == 1 {
		if v, ok := reply.Body[0].(dbus.Variant); ok {
			entries, _ = v.Value.([]any)
		}
	}
	values := map[string]string{}
	for _, entry := range entries {
		text, _ := entry.(string)
		if name, value, ok := strings.Cut(text, "="); ok {
			values[name] = value
		}
	}
	if values["WAYLAND_DISPLAY"] != "" {
		return "WAYLAND_DISPLAY=" + values["WAYLAND_DISPLAY"], nil
	}
	if values["DISPLAY"] != "" {
		return "DISPLAY=" + values["DISPLAY"], nil
	}
	return "", nil
}

// startAppUnit starts program with arguments as
// app-openabstractions-<name>@<random>.service in app.slice and waits, within
// ctx, for the start job's result. The unit takes the manager's environment;
// it carries no Environment property and runs no shell, and every "$" in the
// argument list is written "$$" so the manager passes it on as given. With
// Type=exec, a finished job means the program was executed, and the running
// process must be the resolved file. A manager without Type=exec starts the
// unit as Type=simple.
func startAppUnit(ctx context.Context, conn *dbus.Conn, jobs <-chan *dbus.Message, program string, arguments []string) (string, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return "", err
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	held, err := fileid.FileKey(path)
	if err != nil {
		return "", err
	}
	argv := make([]string, 0, 1+len(arguments))
	for _, a := range append([]string{program}, arguments...) {
		argv = append(argv, strings.ReplaceAll(a, "$", "$$"))
	}
	if _, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch",
		"type='signal',sender='"+systemdBus+"',path='"+systemdPath+"',interface='"+systemdManager+"',member='JobRemoved'"); err != nil {
		return "", err
	}
	if _, err := conn.Call(ctx, systemdBus, systemdPath, systemdManager, "Subscribe"); err != nil {
		return "", err
	}
	// Only the owner of the manager's name answers the job: another
	// connection on the bus can send a JobRemoved signal of its own.
	owner, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "GetNameOwner", systemdBus)
	if err != nil {
		return "", err
	}
	manager := ""
	if len(owner.Body) == 1 {
		manager, _ = owner.Body[0].(string)
	}
	if manager == "" {
		return "", errors.New("the user manager's bus name has no owner")
	}
	unit, job, serviceType, err := "", dbus.ObjectPath(""), "exec", error(nil)
	for _, serviceType = range []string{"exec", "simple"} {
		if unit, err = appUnitName(program); err != nil {
			return "", err
		}
		properties := []any{
			[]any{"Description", dbus.Variant{Sig: "s", Value: filepath.Base(program) + " opened by OpenAbstractions"}},
			[]any{"Slice", dbus.Variant{Sig: "s", Value: "app.slice"}},
			[]any{"Type", dbus.Variant{Sig: "s", Value: serviceType}},
			[]any{"CollectMode", dbus.Variant{Sig: "s", Value: "inactive-or-failed"}},
			[]any{"ExecStart", dbus.Variant{Sig: "a(sasb)", Value: []any{[]any{path, argv, false}}}},
		}
		var reply *dbus.Message
		reply, err = conn.CallTyped(ctx, systemdBus, systemdPath, systemdManager, "StartTransientUnit", "ssa(sv)a(sa(sv))",
			unit, "fail", properties, []any{})
		var callErr *dbus.CallError
		if errors.As(err, &callErr) && callErr.Name == "org.freedesktop.DBus.Error.InvalidArgs" && serviceType == "exec" {
			log.Printf("applications: the user manager refused Type=exec for %q, starting it as Type=simple: %v", program, err)
			continue
		}
		if err != nil {
			return "", err
		}
		if len(reply.Body) == 1 {
			job, _ = reply.Body[0].(dbus.ObjectPath)
			if job == "" {
				text, _ := reply.Body[0].(string)
				job = dbus.ObjectPath(text)
			}
		}
		break
	}
	if job == "" {
		return "", errors.New("the user manager returned no start job")
	}
	result, err := jobResult(ctx, jobs, job, manager)
	if err != nil {
		return "", err
	}
	if result != "done" {
		return "", fmt.Errorf("%q could not start: the start job ended %q", program, result)
	}
	if serviceType != "exec" {
		return unit, nil
	}
	pid, err := unitMainPID(ctx, conn, unit)
	if err != nil || pid == 0 {
		return unit, nil
	}
	image, err := os.Open("/proc/" + strconv.FormatUint(uint64(pid), 10) + "/exe")
	if err != nil {
		return unit, nil
	}
	running, err := fileid.FileKeyOf(image)
	//unchecked: a read-only handle; closing it reports nothing a caller acts on
	image.Close()
	if err != nil {
		return unit, nil
	}
	if running != held {
		//unchecked: the refusal below is the result; a failed stop leaves the unit to its own end
		_, _ = conn.Call(ctx, systemdBus, systemdPath, systemdManager, "StopUnit", unit, "replace")
		return "", fmt.Errorf("%s runs another program than %q", unit, path)
	}
	return unit, nil
}

// jobResult waits within ctx for JobRemoved of job sent by manager, the
// unique bus name that owns the user manager's name, and returns its
// result. A signal from any other sender is ignored.
func jobResult(ctx context.Context, jobs <-chan *dbus.Message, job dbus.ObjectPath, manager string) (string, error) {
	for {
		select {
		case m := <-jobs:
			if m.Sender != manager || len(m.Body) != 4 {
				continue
			}
			path, _ := m.Body[1].(dbus.ObjectPath)
			if text, ok := m.Body[1].(string); ok {
				path = dbus.ObjectPath(text)
			}
			if path != job {
				continue
			}
			result, _ := m.Body[3].(string)
			return result, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// unitMainPID reads the MainPID of unit.
func unitMainPID(ctx context.Context, conn *dbus.Conn, unit string) (uint32, error) {
	reply, err := conn.Call(ctx, systemdBus, systemdPath, systemdManager, "GetUnit", unit)
	if err != nil || len(reply.Body) != 1 {
		return 0, err
	}
	object := fmt.Sprint(reply.Body[0])
	reply, err = conn.Call(ctx, systemdBus, object, "org.freedesktop.DBus.Properties", "Get", "org.freedesktop.systemd1.Service", "MainPID")
	if err != nil || len(reply.Body) != 1 {
		return 0, err
	}
	v, _ := reply.Body[0].(dbus.Variant)
	pid, _ := v.Value.(uint32)
	return pid, nil
}

// appUnitName is app-openabstractions-<program name>@<random>.service, the
// program name escaped as systemd-escape does.
func appUnitName(program string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	name := strings.TrimSuffix(filepath.Base(program), filepath.Ext(program))
	return "app-openabstractions-" + escapeUnitPart(name) + "@" + hex.EncodeToString(random) + ".service", nil
}

// escapeUnitPart keeps ASCII letters, digits, ':' and '_' and a '.' that is
// not first; every other byte becomes \xNN. The result is at most 64 bytes.
func escapeUnitPart(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 60; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ':', c == '_', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	if b.Len() == 0 {
		return "app"
	}
	return b.String()
}
