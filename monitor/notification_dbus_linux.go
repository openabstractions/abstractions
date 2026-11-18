package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// D-Bus framing for desktop notification calls and the Open Questions
// signal. Each call shares its caller's deadline through the matching reply.
const (
	linuxBusName    = "org.freedesktop.DBus"
	linuxBusPath    = "/org/freedesktop/DBus"
	linuxNoticeName = "org.freedesktop.Notifications"
	linuxNoticePath = "/org/freedesktop/Notifications"
	linuxBusFrame   = 16 << 10
	linuxBusSignals = 32 // Maximum queued desktop actions.
)

var errLinuxBusFrame = errors.New("invalid desktop notification bus frame")

type linuxBusAddress struct{ socket, guid string }

func linuxSessionBusAddress(address string) (linuxBusAddress, error) {
	for _, choice := range strings.Split(address, ";") {
		params, ok := strings.CutPrefix(choice, "unix:")
		if !ok {
			continue
		}
		var selected linuxBusAddress
		for _, pair := range strings.Split(params, ",") {
			name, value, ok := strings.Cut(pair, "=")
			if !ok || value == "" {
				return linuxBusAddress{}, errLinuxBusFrame
			}
			switch name {
			case "path", "abstract":
				path, err := url.PathUnescape(value)
				if err != nil || strings.ContainsRune(path, 0) || selected.socket != "" {
					return linuxBusAddress{}, errLinuxBusFrame
				}
				if name == "abstract" {
					path = "@" + path
				} else if !filepath.IsAbs(path) || filepath.Clean(path) != path {
					return linuxBusAddress{}, errLinuxBusFrame
				}
				selected.socket = path
			case "guid":
				if selected.guid != "" || !validLinuxBusGUID(value) {
					return linuxBusAddress{}, errLinuxBusFrame
				}
				selected.guid = strings.ToLower(value)
			default:
				return linuxBusAddress{}, errLinuxBusFrame
			}
		}
		if selected.socket != "" {
			return selected, nil
		}
	}
	return linuxBusAddress{}, errNotificationSurfaceUnavailable
}

func validLinuxBusGUID(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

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
	conn       net.Conn
	replies    chan linuxBusReply
	guid       string
	client     string
	serial     uint32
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

func openLinuxNoticeBus(ctx context.Context, address linuxBusAddress, actions chan<- linuxNoticeAction) (*linuxNoticeBus, error) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return nil, errLinuxBusFrame
	}
	var dial net.Dialer
	conn, err := dial.DialContext(ctx, "unix", address.socket)
	if err != nil {
		return nil, errNotificationSurfaceUnavailable
	}
	accepted := false
	defer func() {
		if !accepted {
			//unchecked: failed bus handshake has no admitted state to release
			_ = conn.Close()
		}
	}()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	peer, err := conn.(*net.UnixConn).SyscallConn()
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
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Geteuid())))
	if _, err := io.WriteString(conn, "\x00AUTH EXTERNAL "+uid+"\r\n"); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(conn, 256)
	line, err := r.ReadSlice('\n')
	guid, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\r\n"), "OK ")
	if err != nil || !ok || !validLinuxBusGUID(guid) || address.guid != "" && !strings.EqualFold(address.guid, guid) {
		return nil, errNotificationSurfaceUnavailable
	}
	if _, err := io.WriteString(conn, "BEGIN\r\n"); err != nil {
		return nil, err
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, err
	}
	bus := &linuxNoticeBus{conn: conn, replies: make(chan linuxBusReply, 1), guid: strings.ToLower(guid)}
	go bus.read(r, actions)
	hello, err := bus.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "Hello", "", nil, "s")
	if err != nil {
		return nil, err
	}
	client, err := linuxBusSingleString(hello)
	if err != nil || !linuxBusUnique(client) || hello.destination != client {
		return nil, errLinuxBusFrame
	}
	bus.client = client
	accepted = true
	return bus, nil
}

func (b *linuxNoticeBus) owner(ctx context.Context) (string, error) {
	reply, err := b.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "GetNameOwner", "s", linuxBusString(nil, linuxNoticeName), "s")
	if err != nil {
		return "", errNotificationSurfaceUnavailable
	}
	owner, err := linuxBusSingleString(reply)
	if err != nil || !linuxBusUnique(owner) {
		return "", errLinuxBusFrame
	}
	return owner, nil
}

func (b *linuxNoticeBus) watchNotices(ctx context.Context) error {
	if b.watching {
		return nil
	}
	const match = "type='signal',path='" + linuxNoticePath + "',interface='" + linuxNoticeName + "'"
	reply, err := b.call(ctx, linuxBusName, linuxBusPath, linuxBusName, "AddMatch", "s", linuxBusString(nil, match), "")
	if err != nil {
		return err
	}
	if !reply.body.complete() {
		return errLinuxBusFrame
	}
	b.watching = true
	return nil
}

func alignLinuxBus(p []byte, n int) []byte {
	return append(p, make([]byte, (n-len(p)%n)%n)...)
}

func linuxBusNumber(p []byte, n uint32) []byte {
	return binary.LittleEndian.AppendUint32(alignLinuxBus(p, 4), n)
}

func linuxBusString(p []byte, s string) []byte {
	return append(append(linuxBusNumber(p, uint32(len(s))), s...), 0)
}

func linuxBusField(p []byte, id, kind byte, value string) []byte {
	p = append(alignLinuxBus(p, 8), id, 1, kind, 0)
	if kind == 'g' {
		return append(append(append(p, byte(len(value))), value...), 0)
	}
	return linuxBusString(p, value)
}

func (b *linuxNoticeBus) call(ctx context.Context, dest, path, iface, name, signature string, body []byte, returns string) (linuxBusReply, error) {
	deadline, bounded := ctx.Deadline()
	if !bounded || ctx.Err() != nil {
		return linuxBusReply{}, errNotificationSurfaceUnavailable
	}
	if err := b.conn.SetWriteDeadline(deadline); err != nil {
		return linuxBusReply{}, err
	}
	b.serial++
	message := []byte{'l', 1, 0, 1}
	message = linuxBusNumber(message, uint32(len(body)))
	message = linuxBusNumber(message, b.serial)
	message = linuxBusNumber(message, 0)
	message = linuxBusField(message, 1, 'o', path)
	message = linuxBusField(message, 2, 's', iface)
	message = linuxBusField(message, 3, 's', name)
	message = linuxBusField(message, 6, 's', dest)
	if signature != "" {
		message = linuxBusField(message, 8, 'g', signature)
	}
	binary.LittleEndian.PutUint32(message[12:], uint32(len(message)-16))
	message = append(alignLinuxBus(message, 8), body...)
	if n, err := b.conn.Write(message); err != nil || n != len(message) {
		return linuxBusReply{}, errNotificationSurfaceUnavailable
	}
	select {
	case <-ctx.Done():
		return linuxBusReply{}, ctx.Err()
	case reply, ok := <-b.replies:
		if !ok || reply.serial != b.serial || reply.sender != dest || b.client != "" && reply.destination != b.client {
			return linuxBusReply{}, errLinuxBusFrame
		}
		if reply.kind == 3 {
			return linuxBusReply{}, errNotificationSurfaceUnavailable
		}
		if reply.kind == 2 && reply.signature == returns {
			return reply, nil
		}
		return linuxBusReply{}, errLinuxBusFrame
	}
}

type linuxBusReply struct {
	kind                           byte
	serial                         uint32
	sender, destination, signature string
	path, iface, member            string
	body                           linuxBusReader
}

// Only this reader consumes frames, including signals arriving between calls.
// A signal cannot wait for the caller's lock or delay its reply.
func (b *linuxNoticeBus) read(input io.Reader, actions chan<- linuxNoticeAction) {
	defer close(b.replies)
	var sequence uint64
	for {
		reply, err := readLinuxBusReply(input)
		if err != nil {
			return
		}
		sequence++
		if reply.kind == 4 {
			action, notify := reply.noticeAction(b)
			if closed, ok := reply.noticeClose(sequence); ok && b.recordClose(closed) {
				// The close stays pending even if the wakeup queue is full.
				action, notify = linuxNoticeAction{bus: b}, true
			}
			if notify {
				action.sequence = sequence
				select {
				case actions <- action:
				default:
				}
			}
			continue
		}
		select {
		case b.replies <- reply:
		default:
			// The presenter permits only one outstanding call.
			return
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

func (r linuxBusReply) noticeSignal(member, signature string) bool {
	return r.kind == 4 && r.path == linuxNoticePath && r.iface == linuxNoticeName && r.member == member &&
		r.signature == signature && linuxBusUnique(r.sender)
}

func (r linuxBusReply) noticeAction(bus *linuxNoticeBus) (linuxNoticeAction, bool) {
	if !r.noticeSignal("ActionInvoked", "us") {
		return linuxNoticeAction{}, false
	}
	id, key := r.body.number(), r.body.string()
	if id == 0 || !strings.HasPrefix(key, "open-") || !r.body.complete() {
		return linuxNoticeAction{}, false
	}
	return linuxNoticeAction{bus: bus, sender: r.sender, destination: r.destination, id: id, key: key}, true
}

func (r linuxBusReply) noticeClose(sequence uint64) (linuxNoticeClose, bool) {
	if !r.noticeSignal("NotificationClosed", "uu") {
		return linuxNoticeClose{}, false
	}
	id := r.body.number()
	r.body.number() // Closure reason does not affect receipt retirement.
	if id == 0 || !r.body.complete() {
		return linuxNoticeClose{}, false
	}
	return linuxNoticeClose{sender: r.sender, destination: r.destination, id: id, sequence: sequence}, true
}

func readLinuxBusReply(input io.Reader) (linuxBusReply, error) {
	var reply linuxBusReply
	var head [16]byte
	if _, err := io.ReadFull(input, head[:]); err != nil {
		return reply, err
	}
	var order binary.ByteOrder
	switch head[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return reply, errLinuxBusFrame
	}
	size, fields := order.Uint32(head[4:]), order.Uint32(head[12:])
	if head[3] != 1 || head[1] < 2 || head[1] > 4 || order.Uint32(head[8:]) == 0 || fields > linuxBusFrame || size > linuxBusFrame-fields {
		return reply, errLinuxBusFrame
	}
	padded := (fields + 7) &^ 7
	payload := make([]byte, padded+size)
	if _, err := io.ReadFull(input, payload); err != nil {
		return reply, err
	}
	for _, pad := range payload[fields:padded] {
		if pad != 0 {
			return reply, errLinuxBusFrame
		}
	}
	header := linuxBusReader{bytes: payload[:fields], order: order}
	seen := [256]bool{}
	for header.at < len(header.bytes) {
		header.align(8)
		field := header.take(1)
		if len(field) != 1 || seen[field[0]] || field[0] == 0 {
			return reply, errLinuxBusFrame
		}
		seen[field[0]] = true
		kind := header.signature()
		switch field[0] {
		case 1, 2, 3, 4, 6, 7:
			if field[0] == 1 && kind != "o" || field[0] != 1 && kind != "s" {
				return reply, errLinuxBusFrame
			}
			value := header.string()
			switch field[0] {
			case 1:
				reply.path = value
			case 2:
				reply.iface = value
			case 3:
				reply.member = value
			case 6:
				reply.destination = value
			case 7:
				reply.sender = value
			}
		case 5, 9:
			if kind != "u" {
				return reply, errLinuxBusFrame
			}
			n := header.number()
			if field[0] == 5 {
				reply.serial = n
			} else if n != 0 {
				return reply, errLinuxBusFrame
			}
		case 8:
			if kind != "g" {
				return reply, errLinuxBusFrame
			}
			reply.signature = header.signature()
		default:
			return reply, errLinuxBusFrame
		}
		if header.invalid {
			return reply, errLinuxBusFrame
		}
	}
	reply.kind = head[1]
	reply.body = linuxBusReader{bytes: payload[padded:], order: order}
	return reply, nil
}

type linuxBusReader struct {
	bytes   []byte
	order   binary.ByteOrder
	at      int
	invalid bool
}

func (r *linuxBusReader) take(size int) []byte {
	if r.invalid || size < 0 || size > len(r.bytes)-r.at {
		r.invalid = true
		return nil
	}
	read := r.bytes[r.at : r.at+size]
	r.at += size
	return read
}

func (r *linuxBusReader) align(n int) {
	for _, pad := range r.take((n - r.at%n) % n) {
		if pad != 0 {
			r.invalid = true
		}
	}
}

func (r *linuxBusReader) number() uint32 {
	r.align(4)
	if value := r.take(4); len(value) == 4 {
		return r.order.Uint32(value)
	}
	return 0
}

func (r *linuxBusReader) string() string { return r.terminated(int(r.number())) }

func (r *linuxBusReader) signature() string {
	if n := r.take(1); len(n) == 1 {
		return r.terminated(int(n[0]))
	}
	return ""
}

func (r *linuxBusReader) terminated(n int) string {
	if n < 0 || n >= len(r.bytes)-r.at {
		r.invalid = true
		return ""
	}
	v := r.take(n + 1)
	if r.invalid || v[n] != 0 || strings.ContainsRune(string(v[:n]), 0) {
		r.invalid = true
		return ""
	}
	return string(v[:n])
}

func (r linuxBusReader) complete() bool { return !r.invalid && r.at == len(r.bytes) }

func linuxBusSingleString(reply linuxBusReply) (string, error) {
	text := reply.body.string()
	if !reply.body.complete() {
		return "", errLinuxBusFrame
	}
	return text, nil
}
