package main

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
	"golang.org/x/sys/unix"
)

// Desktop notification calls and the Open Questions signal on the platform
// bus client. Each call shares its caller's deadline through the matching
// reply.
const (
	linuxBusName    = "org.freedesktop.DBus"
	linuxBusPath    = "/org/freedesktop/DBus"
	linuxNoticeName = "org.freedesktop.Notifications"
	linuxNoticePath = "/org/freedesktop/Notifications"
	linuxBusSignals = 32 // Maximum queued desktop actions.
)

var errLinuxBusFrame = errors.New("invalid desktop notification bus frame")

func linuxBusUnique(name string) bool {
	if len(name) < 4 || len(name) > 255 || name[0] != ':' || !strings.Contains(name, ".") {
		return false
	}
	for _, part := range strings.Split(name[1:], ".") {
		if part == "" || strings.IndexFunc(part, func(r rune) bool {
			return r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
		}) != -1 {
			return false
		}
	}
	return true
}

type linuxNoticeBus struct {
	conn    *dbus.Conn
	guid    string
	client  string
	actions chan<- linuxNoticeAction
	// sequence numbers the signals in wire order; only the bus reader
	// touches it.
	sequence   uint64
	watching   bool
	closeMu    sync.Mutex
	closeOwner string
	closed     []linuxNoticeClose
	overflow   bool
}

type linuxNoticeAction struct {
	bus                 *linuxNoticeBus
	sender, destination string
	id                  uint32
	key                 string
	sequence            uint64
}

type linuxNoticeClose struct {
	sender, destination string
	id                  uint32
	sequence            uint64
}

// openLinuxNoticeBus connects to the session bus at address. The bus must
// run as this user, answer with the GUID the address names, and give this
// connection a unique name.
func openLinuxNoticeBus(ctx context.Context, address dbus.Address, actions chan<- linuxNoticeAction) (*linuxNoticeBus, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, errLinuxBusFrame
	}
	var dial net.Dialer
	raw, err := dial.DialContext(ctx, "unix", address.Path)
	if err != nil {
		return nil, errNotificationSurfaceUnavailable
	}
	accepted := false
	defer func() {
		if !accepted {
			//unchecked: failed bus handshake has no admitted state to release
			_ = raw.Close()
		}
	}()
	if deadline, _ := ctx.Deadline(); raw.SetDeadline(deadline) != nil {
		return nil, errNotificationSurfaceUnavailable
	}
	peer, err := raw.(*net.UnixConn).SyscallConn()
	if err != nil {
		return nil, err
	}
	var credential *unix.Ucred
	var credentialErr error
	if err := peer.Control(func(fd uintptr) {
		credential, credentialErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || credentialErr != nil || credential == nil || credential.Pid <= 0 || int(credential.Uid) != os.Geteuid() {
		return nil, errNotificationSurfaceUnavailable
	}
	bus := &linuxNoticeBus{actions: actions}
	conn, err := dbus.NewConn(raw, os.Geteuid(), bus.signal)
	if err != nil {
		return nil, errNotificationSurfaceUnavailable
	}
	if raw.SetDeadline(time.Time{}) != nil {
		//unchecked: the connection is refused; its close has nothing to add
		_ = conn.Close()
		return nil, errNotificationSurfaceUnavailable
	}
	bus.conn, bus.guid = conn, conn.GUID()
	if len(bus.guid) != 32 || address.GUID != "" && address.GUID != bus.guid {
		//unchecked: a bus with another GUID is refused before any call
		_ = conn.Close()
		return nil, errNotificationSurfaceUnavailable
	}
	hello, err := bus.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "Hello", "", nil, "s")
	client := ""
	if err == nil {
		client, _ = hello.Body[0].(string)
	}
	if err != nil || !linuxBusUnique(client) || hello.Destination != client {
		//unchecked: the registration failure is the error returned
		_ = conn.Close()
		return nil, errLinuxBusFrame
	}
	bus.client = client
	accepted = true
	return bus, nil
}

func (b *linuxNoticeBus) owner(ctx context.Context) (string, error) {
	reply, err := b.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "GetNameOwner", "s", []any{linuxNoticeName}, "s")
	if err != nil {
		return "", errNotificationSurfaceUnavailable
	}
	owner, _ := reply.Body[0].(string)
	if !linuxBusUnique(owner) {
		return "", errLinuxBusFrame
	}
	return owner, nil
}

func (b *linuxNoticeBus) watchNotices(ctx context.Context) error {
	if b.watching {
		return nil
	}
	const match = "type='signal',path='" + linuxNoticePath + "',interface='" + linuxNoticeName + "'"
	if _, err := b.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "AddMatch", "s", []any{match}, ""); err != nil {
		return err
	}
	b.watching = true
	return nil
}

// call makes one method call and accepts only a reply from dest, addressed
// to this connection, whose body has the signature returns.
func (b *linuxNoticeBus) call(ctx context.Context, dest, path, iface, name, signature string, body []any, returns string) (*dbus.Message, error) {
	if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil {
		return nil, errNotificationSurfaceUnavailable
	}
	reply, err := b.conn.CallTyped(ctx, dest, path, iface, name, signature, body...)
	if err != nil {
		var callErr *dbus.CallError
		if errors.As(err, &callErr) || ctx.Err() == nil {
			return nil, errNotificationSurfaceUnavailable
		}
		return nil, ctx.Err()
	}
	if reply.Sender != dest || b.client != "" && reply.Destination != b.client || reply.Signature != returns {
		return nil, errLinuxBusFrame
	}
	return reply, nil
}

// signal runs on the bus reader for every signal, including those arriving
// between calls. It never waits for the caller's lock or delays a reply.
func (b *linuxNoticeBus) signal(m *dbus.Message) {
	b.sequence++
	action, notify := b.noticeAction(m)
	if closed, ok := noticeClose(m, b.sequence); ok && b.recordClose(closed) {
		// The close stays pending even if the wakeup queue is full.
		action, notify = linuxNoticeAction{bus: b}, true
	}
	if notify {
		action.sequence = b.sequence
		select {
		case b.actions <- action:
		default:
		}
	}
}

func (b *linuxNoticeBus) observeClosesFrom(owner string) {
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	b.closeOwner = owner
}

func (b *linuxNoticeBus) recordClose(closed linuxNoticeClose) bool {
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	if closed.sender != b.closeOwner || closed.destination != "" && closed.destination != b.client {
		return false
	}
	if len(b.closed) == linuxBusSignals {
		b.overflow = true
		return true
	}
	b.closed = append(b.closed, closed)
	return true
}

func (b *linuxNoticeBus) takeCloses() ([]linuxNoticeClose, bool) {
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	closed := b.closed
	b.closed = nil
	return closed, !b.overflow
}

func noticeSignal(m *dbus.Message, member, signature string) bool {
	return m.Type == dbus.Signal && m.Path == linuxNoticePath && m.Interface == linuxNoticeName && m.Member == member &&
		m.Signature == signature && linuxBusUnique(m.Sender)
}

func (b *linuxNoticeBus) noticeAction(m *dbus.Message) (linuxNoticeAction, bool) {
	if !noticeSignal(m, "ActionInvoked", "us") || len(m.Body) != 2 {
		return linuxNoticeAction{}, false
	}
	id, _ := m.Body[0].(uint32)
	key, _ := m.Body[1].(string)
	if id == 0 || !strings.HasPrefix(key, "open-") {
		return linuxNoticeAction{}, false
	}
	return linuxNoticeAction{bus: b, sender: m.Sender, destination: m.Destination, id: id, key: key}, true
}

func noticeClose(m *dbus.Message, sequence uint64) (linuxNoticeClose, bool) {
	// The closure reason, the second value, does not affect receipt retirement.
	if !noticeSignal(m, "NotificationClosed", "uu") || len(m.Body) != 2 {
		return linuxNoticeClose{}, false
	}
	id, _ := m.Body[0].(uint32)
	if id == 0 {
		return linuxNoticeClose{}, false
	}
	return linuxNoticeClose{sender: m.Sender, destination: m.Destination, id: id, sequence: sequence}, true
}
