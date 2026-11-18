package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"math"
	"sync"
	"time"
)

// Until Linux can prove the session is unlocked, the desktop gets only
// generic text. No occurrence ID, title from an app, or answer data leaves
// the presenter. The Book and Panel retain the full occurrence.
const linuxQuestionsGroup = "linux-questions"

type linuxNotificationSurface struct {
	ctx     context.Context
	address linuxBusAddress
	mu      sync.Mutex
	bus     *linuxNoticeBus
	native  map[[2]string]linuxNativeNotification
	actions chan linuxNoticeAction
}

type linuxNativeNotification struct {
	guid, owner, client, action string
	id                          uint32
	expires                     time.Time
	closedAt                    uint64 // Wire order of the first matching close.
}

func (s *linuxNotificationSurface) connectionLocked(ctx context.Context) (*linuxNoticeBus, error) {
	if s.bus == nil {
		bus, err := openLinuxNoticeBus(ctx, s.address, s.actions)
		if err != nil {
			return nil, err
		}
		s.bus = bus
	}
	return s.bus, nil
}

func (s *linuxNotificationSurface) resetLocked() {
	if s.bus != nil {
		//unchecked: a closing bus has no further disposition to report
		_ = s.bus.conn.Close()
		s.bus = nil
	}
	clear(s.native)
}

func (s *linuxNotificationSurface) Show(n shownNotification) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, trayCallBudget)
	defer cancel()
	bus, err := s.connectionLocked(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.resetLocked()
		}
	}()
	owner, err := bus.owner(ctx)
	if err != nil {
		return err
	}
	bus.observeClosesFrom(owner)
	capabilities, err := bus.call(ctx, owner, linuxNoticePath, linuxNoticeName, "GetCapabilities", "", nil, "as")
	if err != nil {
		return err
	}
	list := capabilities.body
	bytes := list.number()
	if int(bytes) != len(list.bytes)-list.at {
		return errLinuxBusFrame
	}
	canOpenQuestions := false
	for list.at < len(list.bytes) && !list.invalid {
		if list.string() == "actions" {
			canOpenQuestions = true
		}
	}
	if !list.complete() {
		return errLinuxBusFrame
	}
	if err := bus.watchNotices(ctx); err != nil {
		return err
	}
	action := ""
	if canOpenQuestions && n.Group == linuxQuestionsGroup && s.actions != nil {
		// The server may reuse a numeric ID. Every post gets its own action key.
		action = "open-" + rand.Text()
	}
	remaining := time.Until(n.Expires)
	if remaining <= 0 {
		return errNotificationSurfaceUnavailable
	}
	if _, err := s.retireClosedLocked(bus); err != nil {
		return err
	}
	key := [2]string{n.ID, n.Group}
	native := s.native[key]
	if !native.belongsTo(bus, owner) || native.closedAt != 0 {
		native.id = 0
	}
	message := linuxNotificationRequest(n, native.id, remaining, action)
	reply, err := bus.call(ctx, owner, linuxNoticePath, linuxNoticeName, "Notify", "susssasa{sv}i", message, "u")
	if err != nil {
		return err
	}
	id := reply.body.number()
	if id == 0 || !reply.body.complete() || native.id != 0 && native.id != id {
		return errLinuxBusFrame
	}
	if current, err := bus.owner(ctx); err != nil || current != owner {
		return errNotificationSurfaceUnavailable
	}
	closed, err := s.retireClosedLocked(bus)
	if err != nil {
		return err
	}
	posted := linuxNativeNotification{guid: bus.guid, owner: owner, client: bus.client, action: action, id: id, expires: n.Expires}
	// Close may be delivered during Notify, before its reply reaches Show.
	posted.applyCloses(bus, closed)
	for local, current := range s.native {
		if current.id == id && current.belongsTo(bus, owner) {
			// The same close fits both the prior receipt and this post. D-Bus
			// gives it only the reused ID, so let the presenter retry the post.
			if posted.closedAt != 0 && current.closedAt == posted.closedAt {
				return errNotificationSurfaceUnavailable
			}
			delete(s.native, local)
		}
	}
	s.native[key] = posted
	return nil
}

func linuxNotificationRequest(n shownNotification, replacement uint32, remaining time.Duration, action string) []byte {
	title, text := "OpenAbstractions", "A notification is available in the Panel."
	if n.Group == linuxQuestionsGroup {
		title, text = "OpenAbstractions has a question", "Open Questions in the Panel."
	}
	message := linuxBusString(nil, "OpenAbstractions")
	message = linuxBusNumber(message, replacement)
	message = linuxBusString(message, "") // App icon is optional.
	message = linuxBusString(message, title)
	message = linuxBusString(message, text)
	message = linuxBusNumber(message, 0)
	if action != "" {
		start := len(message)
		message = linuxBusString(message, action)
		message = linuxBusString(message, "Open Questions")
		binary.LittleEndian.PutUint32(message[start-4:], uint32(len(message)-start))
	}
	message = linuxBusNumber(message, 0)
	hintsLen := len(message) - 4
	message = alignLinuxBus(message, 8)
	if n.Silently {
		// Notifications has a low-urgency hint. Actual presentation is
		// chosen by the desktop server.
		start := len(message)
		message = linuxBusString(message, "urgency")
		message = append(message, 1, 'y', 0, 0)
		binary.LittleEndian.PutUint32(message[hintsLen:], uint32(len(message)-start))
	}
	expiry := max(1, min(remaining.Milliseconds(), math.MaxInt32))
	return linuxBusNumber(message, uint32(expiry))
}

func (s *linuxNotificationSurface) Remove(id, group string) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	bus := s.bus
	if bus == nil {
		return nil
	}
	if _, err := s.retireClosedLocked(bus); err != nil {
		return err
	}
	key := [2]string{id, group}
	native, shown := s.native[key]
	if !shown {
		return nil
	}
	defer delete(s.native, key)
	if native.closedAt != 0 || !time.Now().Before(native.expires) {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, trayCallBudget)
	defer cancel()
	defer func() {
		if err != nil {
			s.resetLocked()
		}
	}()
	if bus.guid != native.guid || bus.client != native.client {
		return nil
	}
	owner, err := bus.owner(ctx)
	if err != nil || owner != native.owner {
		return err
	}
	if _, err := s.retireClosedLocked(bus); err != nil {
		return err
	}
	if s.native[key].closedAt != 0 || !time.Now().Before(native.expires) {
		return nil
	}
	reply, err := bus.call(ctx, owner, linuxNoticePath, linuxNoticeName, "CloseNotification", "u", linuxBusNumber(nil, native.id), "")
	if err != nil {
		return err
	}
	if !reply.body.complete() {
		return errLinuxBusFrame
	}
	return nil
}

func (n linuxNativeNotification) belongsTo(bus *linuxNoticeBus, owner string) bool {
	return n.guid == bus.guid && n.client == bus.client && n.owner == owner
}

func (n *linuxNativeNotification) applyCloses(bus *linuxNoticeBus, closed []linuxNoticeClose) {
	for _, event := range closed {
		if n.id == event.id && n.belongsTo(bus, event.sender) && (event.destination == "" || event.destination == bus.client) &&
			(n.closedAt == 0 || event.sequence < n.closedAt) {
			n.closedAt = event.sequence
		}
	}
}

func (s *linuxNotificationSurface) retireClosedLocked(bus *linuxNoticeBus) ([]linuxNoticeClose, error) {
	closed, complete := bus.takeCloses()
	if !complete {
		// A missed close makes every native receipt on this connection uncertain.
		s.resetLocked()
		return nil, errNotificationSurfaceUnavailable
	}
	if len(closed) != 0 {
		for key, native := range s.native {
			native.applyCloses(bus, closed)
			s.native[key] = native
		}
	}
	return closed, nil
}

func (n linuxNativeNotification) matchesAction(bus *linuxNoticeBus, action linuxNoticeAction, now time.Time) bool {
	return bus != nil && bus == action.bus && n.belongsTo(bus, action.sender) && (action.destination == "" || action.destination == bus.client) &&
		n.id == action.id && n.action != "" && n.action == action.key && now.Before(n.expires) &&
		// A desktop may emit the user's action and immediately close its notice.
		(n.closedAt == 0 || action.sequence != 0 && action.sequence < n.closedAt)
}

func (s *linuxNotificationSurface) consumeQuestionAction(action linuxNoticeAction) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	bus := s.bus
	if bus == nil || action.bus != bus {
		return false
	}
	if _, err := s.retireClosedLocked(bus); err != nil || action.key == "" {
		return false
	}
	for key, native := range s.native {
		if key[1] != linuxQuestionsGroup || !native.matchesAction(bus, action, time.Now()) {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, trayCallBudget)
		owner, err := bus.owner(ctx)
		cancel()
		if err != nil {
			s.resetLocked()
			return false
		}
		if _, err := s.retireClosedLocked(bus); err != nil {
			return false
		}
		native = s.native[key]
		if owner != native.owner || !native.matchesAction(bus, action, time.Now()) {
			return false
		}
		native.action = ""
		s.native[key] = native
		return true
	}
	return false
}
