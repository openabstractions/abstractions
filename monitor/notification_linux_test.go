package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
)

const linuxTestBusGUID = "aabbccddeeff00112233445566778899"

type linuxBusExchange struct {
	member, destination, sender, signature string
	body, wantBody                         []byte
	postedAction                           chan<- string
	beforeReply                            []byte
}

// This fake daemon owns a new temporary AF_UNIX socket. Production dial,
// peer credentials, EXTERNAL, wire serialization and lifecycle calls run.
func linuxNoticeFixture(t *testing.T, calls ...[]linuxBusExchange) (dbus.Address, <-chan error) {
	t.Helper()
	path := fixtureEndpoint(t, "desktop-notice")
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	done := make(chan error, 1)
	go func() {
		for _, session := range calls {
			connection, err := socket.AcceptUnix()
			if err != nil {
				done <- err
				return
			}
			err = serveLinuxNoticeFixture(connection, session)
			_ = connection.Close()
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	return dbus.Address{Path: path, GUID: linuxTestBusGUID}, done
}

func serveLinuxNoticeFixture(conn net.Conn, calls []linuxBusExchange) error {
	r := bufio.NewReader(conn)
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Geteuid())))
	if got, err := r.ReadString('\n'); err != nil || got != "\x00AUTH EXTERNAL "+uid+"\r\n" {
		return fmt.Errorf("EXTERNAL auth %q: %v", got, err)
	}
	if _, err := io.WriteString(conn, "OK "+linuxTestBusGUID+"\r\n"); err != nil {
		return err
	}
	if got, err := r.ReadString('\n'); err != nil || got != "BEGIN\r\n" {
		return fmt.Errorf("D-Bus BEGIN %q: %v", got, err)
	}
	return serveLinuxNoticeExchanges(conn, r, calls)
}

func serveLinuxNoticeExchanges(conn net.Conn, r *bufio.Reader, calls []linuxBusExchange) error {
	for _, call := range calls {
		var head [16]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return err
		}
		if head[0] != 'l' || head[1] != 1 || head[3] != 1 {
			return errLinuxBusFrame
		}
		fields, bytes := binary.LittleEndian.Uint32(head[12:]), binary.LittleEndian.Uint32(head[4:])
		padded := (fields + 7) &^ 7
		if fields > linuxBusFrame || bytes > linuxBusFrame-fields {
			return errLinuxBusFrame
		}
		payload := make([]byte, padded+bytes)
		if _, err := io.ReadFull(r, payload); err != nil {
			return err
		}
		header := linuxBusReader{bytes: payload[:fields], order: binary.LittleEndian}
		actual := map[byte]string{}
		for header.at < len(header.bytes) && !header.invalid {
			header.align(8)
			field := header.take(1)
			if len(field) != 1 {
				return errLinuxBusFrame
			}
			switch header.signature() {
			case "s", "o":
				actual[field[0]] = header.string()
			case "g":
				actual[field[0]] = header.signature()
			default:
				return errLinuxBusFrame
			}
		}
		if !header.complete() || actual[3] != call.member || actual[6] != call.destination {
			return fmt.Errorf("expected %s on %s, got %v", call.member, call.destination, actual)
		}
		if call.wantBody != nil {
			if string(payload[padded:]) != string(call.wantBody) {
				return fmt.Errorf("%s carried unexpected body %q", call.member, payload[padded:])
			}
		} else if call.member == "Notify" {
			body := linuxBusReader{bytes: payload[padded:], order: binary.LittleEndian}
			if actual[8] != "susssasa{sv}i" || body.string() != "OpenAbstractions" || body.number() != 0 ||
				body.string() != "" || body.string() != "OpenAbstractions has a question" || body.string() != "Open Questions in the Panel." {
				return errors.New("generic notification carried unexpected fields")
			}
			length := int(body.number())
			start := body.at
			if call.postedAction != nil {
				key := body.string()
				if key == "" || body.string() != "Open Questions" {
					return errors.New("generic notification did not offer Open Questions")
				}
				call.postedAction <- key
			}
			if body.at-start != length || body.number() != 0 {
				return errors.New("generic notification carried unexpected actions or hints")
			}
			body.align(8)
			if body.number() == 0 || !body.complete() {
				return errors.New("generic notification did not carry an exact positive expiry")
			}
		}
		serial := binary.LittleEndian.Uint32(head[8:])
		frame := []byte{'l', 2, 0, 1}
		frame = linuxBusNumber(frame, uint32(len(call.body)))
		frame = linuxBusNumber(frame, serial+100)
		frame = linuxBusNumber(frame, 0)
		frame = append(frame, 5, 1, 'u', 0)
		frame = linuxBusNumber(frame, serial)
		frame = linuxBusField(frame, 6, 's', ":1.10")
		frame = linuxBusField(frame, 7, 's', call.sender)
		if call.signature != "" {
			frame = linuxBusField(frame, 8, 'g', call.signature)
		}
		binary.LittleEndian.PutUint32(frame[12:], uint32(len(frame)-16))
		if _, err := conn.Write(append(call.beforeReply, append(alignLinuxBus(frame, 8), call.body...)...)); err != nil {
			return err
		}
	}
	return nil
}

func linuxTestOwner(owner string) []linuxBusExchange {
	return []linuxBusExchange{
		{member: "Hello", destination: linuxBusName, sender: linuxBusName, signature: "s", body: linuxBusString(nil, ":1.10"), wantBody: []byte{}},
		{member: "GetNameOwner", destination: linuxBusName, sender: linuxBusName, signature: "s", body: linuxBusString(nil, owner), wantBody: linuxBusString(nil, linuxNoticeName)},
	}
}

func linuxTestNotify(sender string) []linuxBusExchange {
	calls := append(linuxTestOwner(":1.20"),
		linuxBusExchange{member: "GetCapabilities", destination: ":1.20", sender: ":1.20", signature: "as", body: linuxBusNumber(nil, 0), wantBody: []byte{}},
		linuxTestNoticeMatch(),
		linuxBusExchange{member: "Notify", destination: ":1.20", sender: sender, signature: "u", body: linuxBusNumber(nil, 19)})
	if sender == ":1.20" {
		calls = append(calls, linuxTestOwner(sender)[1])
	}
	return calls
}

func linuxTestNoticeMatch() linuxBusExchange {
	const match = "type='signal',path='/org/freedesktop/Notifications',interface='org.freedesktop.Notifications'"
	return linuxBusExchange{member: "AddMatch", destination: linuxBusName, sender: linuxBusName, wantBody: linuxBusString(nil, match)}
}

func TestLinuxNotificationWithdrawsOnlyFromTheOriginalUniqueOwner(t *testing.T) {
	for _, owner := range []string{":1.20", ":1.21"} {
		withdraw := linuxTestOwner(owner)
		if owner == ":1.20" {
			withdraw = append(withdraw, linuxBusExchange{member: "CloseNotification", destination: owner, sender: owner, wantBody: linuxBusNumber(nil, 19)})
		}
		t.Run(owner, func(t *testing.T) {
			address, done := linuxNoticeFixture(t, append(linuxTestNotify(":1.20"), withdraw[1:]...))
			s := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
			defer s.resetLocked()
			p := newNotificationPresenter(t.Context(), s)
			p.showActivity.path = filepath.Join(t.TempDir(), "activity.json")
			p.syncLinuxQuestion("question:book-answer-token", time.Now().Add(notificationPopupWindow))
			if len(p.shown) != 1 {
				t.Fatal("the original desktop owner did not acknowledge the safe notice")
			}
			p.syncLinuxQuestion("", time.Time{})
			if len(p.shown) != 0 {
				t.Fatal("a settled question remains shown")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLinuxNotificationWrongSenderRetainsOneShowFailure(t *testing.T) {
	address, done := linuxNoticeFixture(t, linuxTestNotify(":1.30"), linuxTestNotify(":1.30"))
	s := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	p := newNotificationPresenter(t.Context(), s)
	p.showActivity.path = filepath.Join(t.TempDir(), "activity.json")
	expires := time.Now().Add(notificationPopupWindow)
	p.syncLinuxQuestion("question:book", expires)
	p.syncLinuxQuestion("question:book", expires)
	if len(p.shown) != 0 || len(p.showActivity.lines()) != 1 {
		t.Fatal("unverified native reply changed the shown state or duplicated the Activity diagnostic")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxNotificationOwnerChangingDuringShowIsNotAccepted(t *testing.T) {
	calls := linuxTestNotify(":1.20")
	calls[len(calls)-1] = linuxTestOwner(":1.21")[1]
	address, done := linuxNoticeFixture(t, calls)
	s := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	if err := s.Show(shownNotification{ID: "question:book", Group: linuxQuestionsGroup,
		Expires: time.Now().Add(notificationPopupWindow)}); !errors.Is(err, errNotificationSurfaceUnavailable) || len(s.native) != 0 {
		t.Fatal("a departed owner established a shown notice", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxQuestionGroupUsesEveryObservedQuestionKind(t *testing.T) {
	now := time.Now()
	group := linuxQuestionGroup{pending: map[linuxQuestionOccurrence]bool{}}
	changes := []askclient.OccurrenceChange{
		{ID: "shared", Kind: askclient.OccurrenceKindQuestion, State: askclient.OccurrenceStatePending},
		{ID: "shared", Kind: askclient.OccurrenceKindPermission, State: askclient.OccurrenceStatePending},
		{ID: "choice", Kind: askclient.OccurrenceKindChoice, State: askclient.OccurrenceStatePending},
		{ID: "notification", Kind: askwire.OccurrenceKindNotification, State: askclient.OccurrenceStatePending},
	}
	group.apply(changes, true, now)
	if group.displayedID != "question:shared" || group.expires != now.Add(notificationPopupWindow) || len(group.pending) != 3 {
		t.Fatalf("unexpected first Questions group: %+v", group)
	}
	changes[0].State = askclient.OccurrenceStateAnswered
	changes[1].State = askclient.OccurrenceStateExpired
	group.apply(changes[:2], false, now)
	if group.displayedID == "" || len(group.pending) != 1 {
		t.Fatalf("settling two kinds removed the pending choice: %+v", group)
	}
	changes[2].State = askclient.OccurrenceStateWithdrawn
	group.apply(changes[2:3], false, now)
	if group.displayedID != "" {
		t.Fatalf("settled Questions group remains displayed: %+v", group)
	}
	changes[2].State = askclient.OccurrenceStatePending
	group.apply(changes[2:3], true, now)
	if group.displayedID != "question:choice" {
		t.Fatalf("a pending choice alone did not get a Questions notice: %+v", group)
	}
}

func TestLinuxQuestionNoticeOffersOnlyOpenQuestions(t *testing.T) {
	const action = "open-fixture"
	n := shownNotification{ID: "private-occurrence", Token: "private-token", Group: linuxQuestionsGroup,
		Title: "private title", Body: "private body"}
	data, err := dbus.EncodeMessage(&dbus.Message{Type: dbus.MethodCall, Serial: 1, Path: linuxNoticePath, Member: "Notify",
		Signature: "susssasa{sv}i", Body: linuxNotificationRequest(n, 19, time.Second, action)})
	if err != nil {
		t.Fatal(err)
	}
	header := binary.LittleEndian.Uint32(data[12:])
	r := linuxBusReader{bytes: data[(16+header+7)&^7:], order: binary.LittleEndian}
	if r.string() != "OpenAbstractions" || r.number() != 19 || r.string() != "" ||
		r.string() != "OpenAbstractions has a question" || r.string() != "Open Questions in the Panel." {
		t.Fatal("Questions notice did not use only its generic desktop text")
	}
	length := int(r.number())
	begin := r.at
	if r.string() != action || r.string() != "Open Questions" || r.at-begin != length {
		t.Fatal("Questions notice should carry one Open Questions action")
	}
	if bytes.Contains(data, []byte("private")) || r.number() != 0 {
		t.Fatal("Questions notice contained occurrence data or additional metadata")
	}
	r.align(8)
	if r.number() != 1000 || !r.complete() {
		t.Fatal("Questions notice did not retain the bounded expiry")
	}
}

func linuxTestActionFrame(sender, destination, member string, id uint32, action string) []byte {
	return linuxTestNoticeSignal(sender, destination, member, "us", linuxBusString(linuxBusNumber(nil, id), action))
}

func linuxTestCloseFrame(sender, destination string, id uint32) []byte {
	return linuxTestNoticeSignal(sender, destination, "NotificationClosed", "uu", linuxBusNumber(linuxBusNumber(nil, id), 2))
}

func linuxTestNoticeSignal(sender, destination, member, signature string, body []byte) []byte {
	frame := linuxBusNumber([]byte{'l', 4, 0, 1}, uint32(len(body)))
	frame = linuxBusNumber(frame, 1)
	frame = linuxBusNumber(frame, 0)
	frame = linuxBusField(frame, 1, 'o', linuxNoticePath)
	frame = linuxBusField(frame, 2, 's', linuxNoticeName)
	frame = linuxBusField(frame, 3, 's', member)
	if destination != "" {
		frame = linuxBusField(frame, 6, 's', destination)
	}
	frame = linuxBusField(frame, 7, 's', sender)
	frame = linuxBusField(frame, 8, 'g', signature)
	binary.LittleEndian.PutUint32(frame[12:], uint32(len(frame)-16))
	return append(alignLinuxBus(frame, 8), body...)
}

func TestLinuxNotificationReusedIDRetiresEarlierLocalKey(t *testing.T) {
	first := linuxTestNotify(":1.20")
	second := slices.DeleteFunc(linuxTestNotify(":1.20")[1:], func(call linuxBusExchange) bool { return call.member == "AddMatch" })
	address, done := linuxNoticeFixture(t, append(first, second...))
	surface := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	defer surface.resetLocked()
	for _, id := range []string{"question:first", "question:successor"} {
		if err := surface.Show(shownNotification{ID: id, Group: linuxQuestionsGroup, Expires: time.Now().Add(testWait(t))}); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := surface.Remove("question:first", linuxQuestionsGroup); err != nil {
		t.Fatalf("removing the earlier local key touched its successor: %v", err)
	}
	if _, ok := surface.native[[2]string{"question:successor", linuxQuestionsGroup}]; !ok {
		t.Fatal("the native receipt for the successor was lost")
	}
}

func TestLinuxNotificationReusedIDAfterEarlierCloseStaysLive(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	first := linuxTestNotify(owner)
	second := slices.DeleteFunc(linuxTestNotify(owner)[1:], func(call linuxBusExchange) bool { return call.member == "AddMatch" })
	for i := range second {
		if second[i].member == "GetCapabilities" {
			second[i].beforeReply = linuxTestCloseFrame(owner, client, 19)
		}
	}
	address, done := linuxNoticeFixture(t, append(first, second...))
	surface := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	defer surface.resetLocked()
	for _, id := range []string{"question:first", "question:successor"} {
		if err := surface.Show(shownNotification{ID: id, Group: linuxQuestionsGroup, Expires: time.Now().Add(testWait(t))}); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if successor := surface.native[[2]string{"question:successor", linuxQuestionsGroup}]; successor.id != 19 || successor.closedAt != 0 {
		t.Fatal("an earlier notice's close retired the later post")
	}
}

func TestLinuxNotificationCloseDuringReusedIDPostReportsAndRetries(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	first := linuxTestNotify(owner)
	second := slices.DeleteFunc(linuxTestNotify(owner)[1:], func(call linuxBusExchange) bool { return call.member == "AddMatch" })
	for i := range second {
		if second[i].member == "Notify" {
			second[i].beforeReply = linuxTestCloseFrame(owner, client, 19)
		}
	}
	address, done := linuxNoticeFixture(t, append(first, second...), linuxTestNotify(owner))
	surface := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	defer surface.resetLocked()
	presenter := newNotificationPresenter(t.Context(), surface)
	presenter.showActivity.path = filepath.Join(t.TempDir(), "activity.json")
	const prior, successor = "question:first", "question:successor"
	expires := time.Now().Add(testWait(t))
	presenter.syncLinuxQuestion(prior, expires)
	if _, shown := presenter.shown[prior]; !shown {
		t.Fatal("the fixture did not establish the earlier local key")
	}
	presenter.syncLinuxQuestion(successor, expires)
	if _, shown := presenter.shown[successor]; shown || presenter.failed[successor] == nil || surface.bus != nil || len(surface.native) != 0 {
		t.Fatal("the ambiguous post was marked shown or left a usable native receipt")
	}
	if got := len(presenter.showActivity.lines()); got != 1 {
		t.Fatalf("expected one Activity diagnostic for the ambiguous post, got %d", got)
	}
	presenter.syncLinuxQuestion(successor, expires)
	if _, shown := presenter.shown[successor]; !shown {
		t.Fatal("a fresh exchange did not retry the successor")
	}
	if native := surface.native[[2]string{successor, linuxQuestionsGroup}]; native.id != 19 || native.closedAt != 0 {
		t.Fatal("the fresh exchange did not keep its live receipt")
	}
	if got := len(presenter.showActivity.lines()); got != 1 {
		t.Fatalf("the successful retry duplicated the Activity diagnostic: %d", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxNotificationCloseBeforeNotifyReplyRetiresReceipt(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	calls := linuxTestNotify(owner)
	for i := range calls {
		if calls[i].member == "Notify" {
			calls[i].beforeReply = linuxTestCloseFrame(owner, client, 19)
		}
	}
	address, done := linuxNoticeFixture(t, calls)
	surface := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	defer surface.resetLocked()
	const id = "question:closed"
	if err := surface.Show(shownNotification{ID: id, Group: linuxQuestionsGroup, Expires: time.Now().Add(testWait(t))}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := surface.Remove(id, linuxQuestionsGroup); err != nil {
		t.Fatalf("a registered but already closed notice was withdrawn: %v", err)
	}
}

func TestLinuxNotificationCloseDuringWithdrawOwnerReadPreventsWithdraw(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	read := linuxTestOwner(owner)[1]
	read.beforeReply = linuxTestCloseFrame(owner, client, 19)
	address, done := linuxNoticeFixture(t, append(linuxTestNotify(owner), read))
	surface := &linuxNotificationSurface{ctx: t.Context(), address: address, native: map[[2]string]linuxNativeNotification{}}
	defer surface.resetLocked()
	const id = "question:closed-during-owner-read"
	if err := surface.Show(shownNotification{ID: id, Group: linuxQuestionsGroup, Expires: time.Now().Add(testWait(t))}); err != nil {
		t.Fatal(err)
	}
	if err := surface.Remove(id, linuxQuestionsGroup); err != nil {
		t.Fatalf("notice closed during the owner read was withdrawn: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLinuxNotificationCloseRespectsWireOrderAndOwner(t *testing.T) {
	const owner, client, key = ":1.20", ":1.10", "open-fixture"
	for _, tt := range []struct {
		name          string
		sender        string
		destination   string
		closeFirst    bool
		oldConnection bool
		wantClosed    bool
		wantAction    bool
	}{
		{"close then action", owner, client, true, false, true, false},
		{"action then close", owner, client, false, false, true, true},
		{"other owner", ":1.21", client, true, false, false, true},
		{"other destination", owner, ":1.11", true, false, false, true},
		{"old connection", owner, client, true, true, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			current := &linuxNoticeBus{guid: linuxTestBusGUID, client: client}
			current.observeClosesFrom(owner)
			old := current
			if tt.oldConnection {
				old = &linuxNoticeBus{guid: current.guid, client: client}
				old.observeClosesFrom(owner)
			}
			closeFrame := linuxTestCloseFrame(tt.sender, tt.destination, 19)
			actionFrame := linuxTestActionFrame(owner, client, "ActionInvoked", 19, key)
			wakeup := make(chan linuxNoticeAction, 1)
			if tt.oldConnection {
				readLinuxFrames(t, old, closeFrame, nil)
				readLinuxFrames(t, current, actionFrame, wakeup)
			} else {
				frames := append(actionFrame, closeFrame...)
				if tt.closeFirst {
					frames = append(closeFrame, actionFrame...)
				}
				wakeup = make(chan linuxNoticeAction, 2)
				readLinuxFrames(t, current, frames, wakeup)
			}
			var action linuxNoticeAction
			for len(wakeup) > 0 {
				if event := <-wakeup; event.key != "" {
					action = event
				}
			}
			if action.key != key {
				t.Fatal("the reader lost the action being checked")
			}
			local := [2]string{"question:local", linuxQuestionsGroup}
			now := time.Now()
			surface := &linuxNotificationSurface{bus: current, native: map[[2]string]linuxNativeNotification{
				local: {guid: current.guid, owner: owner, client: client, id: 19, action: key, expires: now.Add(time.Minute)},
			}}
			if _, err := surface.retireClosedLocked(current); err != nil {
				t.Fatal(err)
			}
			native := surface.native[local]
			if closed := native.closedAt != 0; closed != tt.wantClosed || native.matchesAction(current, action, now) != tt.wantAction {
				t.Fatalf("notice closed=%t, action matched=%t", closed, native.matchesAction(current, action, now))
			}
		})
	}
}

func TestLinuxNotificationCloseSurvivesFullActionQueue(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	bus := &linuxNoticeBus{guid: linuxTestBusGUID, client: client}
	bus.observeClosesFrom(owner)
	actions := make(chan linuxNoticeAction, 1)
	actions <- linuxNoticeAction{bus: bus}
	readLinuxFrames(t, bus, linuxTestCloseFrame(owner, client, 19), actions)
	local := [2]string{"question:local", linuxQuestionsGroup}
	surface := &linuxNotificationSurface{bus: bus, native: map[[2]string]linuxNativeNotification{
		local: {guid: bus.guid, owner: owner, client: client, id: 19, expires: time.Now().Add(testWait(t))},
	}}
	surface.consumeQuestionAction(<-actions)
	if surface.native[local].closedAt == 0 {
		t.Fatal("an already queued desktop event hid a notification close")
	}
}

func TestLinuxNotificationCloseOverflowReleasesReceipts(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	bus := &linuxNoticeBus{guid: linuxTestBusGUID, client: client}
	bus.observeClosesFrom(owner)
	actions := make(chan linuxNoticeAction, 1)
	var frames []byte
	for i := 1; i <= linuxBusSignals+1; i++ {
		frames = append(frames, linuxTestCloseFrame(owner, client, uint32(i))...)
	}
	readLinuxFrames(t, bus, frames, actions)
	local := [2]string{"question:local", linuxQuestionsGroup}
	surface := &linuxNotificationSurface{bus: bus, native: map[[2]string]linuxNativeNotification{
		local: {guid: bus.guid, owner: owner, client: client, id: 100, expires: time.Now().Add(testWait(t))},
	}}
	surface.consumeQuestionAction(<-actions)
	if surface.bus != nil || len(surface.native) != 0 {
		t.Fatal("an incomplete close sequence left the connection's receipts live")
	}
}

func TestLinuxQuestionActionIsBoundToOneLiveNotification(t *testing.T) {
	const owner, client, key = ":1.20", ":1.10", "open-fixture"
	bus := &linuxNoticeBus{guid: linuxTestBusGUID, client: client}
	frames := append(linuxTestActionFrame(owner, client, "OtherSignal", 19, key),
		linuxTestActionFrame(owner, client, "ActionInvoked", 19, key)...)
	actions := make(chan linuxNoticeAction, 2)
	readLinuxFrames(t, bus, frames, actions)
	if len(actions) != 1 {
		t.Fatalf("accepted %d desktop signals, want the one Questions action", len(actions))
	}
	valid := <-actions
	now := time.Now()
	native := linuxNativeNotification{guid: bus.guid, owner: owner, client: client, id: 19, action: key, expires: now.Add(time.Second)}
	if !native.matchesAction(bus, valid, now) || native.matchesAction(bus, valid, native.expires) {
		t.Fatal("Questions action did not match exactly at its live expiry boundary")
	}
	for _, frame := range [][]byte{
		linuxTestActionFrame(":1.30", client, "ActionInvoked", 19, key),
		linuxTestActionFrame(owner, ":1.11", "ActionInvoked", 19, key),
		linuxTestActionFrame(owner, client, "ActionInvoked", 20, key),
		linuxTestActionFrame(owner, client, "ActionInvoked", 19, "open-old-question"),
	} {
		reply, err := dbus.ReadMessage(bytes.NewReader(frame))
		if err != nil {
			t.Fatal(err)
		}
		if different, ok := bus.noticeAction(reply); !ok || native.matchesAction(bus, different, now) {
			t.Fatal("a well-formed action of a different desktop post matched")
		}
	}
	newConnection := &linuxNoticeBus{guid: bus.guid, client: bus.client}
	if native.matchesAction(newConnection, valid, now) {
		t.Fatal("an action from a prior connection was accepted")
	}
	native.action = ""
	if native.matchesAction(bus, valid, now) {
		t.Fatal("an already-consumed action was accepted")
	}
}

func TestLinuxQuestionActionRechecksOwnerAndConsumesOnce(t *testing.T) {
	const owner, client = ":1.20", ":1.10"
	for _, current := range []string{owner, ":1.21"} {
		t.Run(current, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, peer := net.Pipe()
			defer conn.Close()
			defer peer.Close()
			deadline, _ := ctx.Deadline()
			if err := peer.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			actions := make(chan linuxNoticeAction, 1)
			bus := &linuxNoticeBus{guid: linuxTestBusGUID, client: client, actions: actions}
			posted := make(chan string, 1)
			capabilities := linuxBusString(linuxBusNumber(nil, 0), "actions")
			binary.LittleEndian.PutUint32(capabilities, uint32(len(capabilities)-4))
			calls := []linuxBusExchange{
				linuxTestOwner(owner)[1],
				{member: "GetCapabilities", destination: owner, sender: owner, signature: "as", body: capabilities, wantBody: []byte{}},
				linuxTestNoticeMatch(),
				{member: "Notify", destination: owner, sender: owner, signature: "u", body: linuxBusNumber(nil, 19), postedAction: posted},
				linuxTestOwner(owner)[1], linuxTestOwner(current)[1],
			}
			served := make(chan error, 1)
			go func() { served <- serveLinuxNoticeFixture(peer, calls) }()
			busConn, err := dbus.NewConn(conn, os.Geteuid(), bus.signal)
			if err != nil {
				t.Fatal(err)
			}
			bus.conn = busConn
			surface := &linuxNotificationSurface{ctx: ctx, bus: bus, actions: actions, native: map[[2]string]linuxNativeNotification{}}
			if err := surface.Show(shownNotification{ID: "question:local", Group: linuxQuestionsGroup, Expires: time.Now().Add(testWait(t))}); err != nil {
				t.Fatal(err)
			}
			key := <-posted
			if _, err := peer.Write(linuxTestActionFrame(owner, client, "ActionInvoked", 19, key)); err != nil {
				t.Fatal(err)
			}
			select {
			case event := <-actions:
				accepted := surface.consumeQuestionAction(event)
				if accepted != (current == owner) {
					t.Fatalf("acceptance = %t with current owner %q", accepted, current)
				}
				if accepted && surface.consumeQuestionAction(event) {
					t.Fatal("an accepted Questions action was replayed")
				}
			case <-ctx.Done():
				t.Fatal("the bus reader did not deliver the Questions action")
			}
			if err := <-served; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLinuxQuestionsCommandUsesAccountBoundDesktopRoute(t *testing.T) {
	const program = "/home/person/.local/bin/Abstraction Panel"
	cmd := linuxQuestionsCommand(program, nil)
	if cmd.Path != program || !slices.Equal(cmd.Args, []string{program, "-page", "questions", "-quiet"}) ||
		!useDesktopPanel(true, []string{"page", "quiet"}, 0) {
		t.Fatalf("Questions command does not use the installed account-bound browser entry: %q", cmd.Args)
	}
}

// readLinuxFrames hands each frame to the bus as its reader would.
func readLinuxFrames(t *testing.T, bus *linuxNoticeBus, frames []byte, actions chan linuxNoticeAction) {
	t.Helper()
	bus.actions = actions
	r := bytes.NewReader(frames)
	for r.Len() > 0 {
		m, err := dbus.ReadMessage(r)
		if err != nil {
			t.Fatal(err)
		}
		if m.Type == dbus.Signal {
			bus.signal(m)
		}
	}
}

// The fake daemon writes and checks frames with its own encoder, apart from
// the client under test.
const linuxBusFrame = 16 << 10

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
