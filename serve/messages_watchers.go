package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

type nativeMessageWatch struct {
	actor     messageActor
	pin       *identity.Binding
	ctx       context.Context
	admission applicationAgentAdmission
}

// A watch exists only for the live admitted RPC. It grants no inbox ownership,
// lease, acknowledgment or future wake/rearm promise.
func (r *messagesReceiver) watchMessages(actor messageActor) (func(), error) {
	pin, err := r.call.RetainProcess()
	if err != nil {
		return nil, err
	}
	peer, subject, _, _, err := nativeInboxPeer(pin, r.host.directory.now())
	if err != nil || subject.Account != actor.Account {
		pin.Close()
		return nil, errors.New("messages: watch native owner unavailable")
	}
	info, allowed, err := r.host.directory.captureChatHolder(r.ctx, peer, actor.Application)
	if err != nil || !allowed || !oasetup.SamePrograms(info.Image.Program, actor.Program) {
		pin.Close()
		return nil, errors.New("messages: watch current class unavailable")
	}
	watch := &nativeMessageWatch{actor: actor, pin: pin, ctx: r.ctx, admission: info}
	r.host.messageWatchMu.Lock()
	if r.host.messageWatches == nil {
		r.host.messageWatches = map[*nativeMessageWatch]struct{}{}
	}
	if len(r.host.messageWatches) >= 64 {
		r.host.messageWatchMu.Unlock()
		pin.Close()
		return nil, errors.New("messages: watch capacity unavailable")
	}
	r.host.messageWatches[watch] = struct{}{}
	r.host.messageWatchMovedLocked()
	r.host.messageWatchMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			h := r.host
			h.messageWatchMu.Lock()
			delete(h.messageWatches, watch)
			h.messageWatchMovedLocked()
			now := h.messageWatchClock()
			if h.messageWatchEnds == nil {
				h.messageWatchEnds = map[string]time.Time{}
			}
			for key, ended := range h.messageWatchEnds {
				if now.Sub(ended) >= messageWatchGrace {
					delete(h.messageWatchEnds, key)
				}
			}
			if len(h.messageWatchEnds) < 256 {
				h.messageWatchEnds[actor.Program+"\x00"+actor.Context] = now
			}
			h.messageWatchMu.Unlock()
			pin.Close()
		})
	}, nil
}

// messageWatchGrace counts a receiver as watching for a minute after its last
// watch ended. A waker re-arms its watch right after each page, and runs its
// host's queue command between two watches when it wakes the chat.
const messageWatchGrace = time.Minute

func (h *applicationsHost) messageWatchClock() time.Time {
	if h.directory != nil && h.directory.now != nil {
		return h.directory.now()
	}
	return time.Now()
}

// messageWatchHeld reports whether program holds a live watch on contextName,
// or ended one within messageWatchGrace. It only suppresses person notices
// and reports reach; it grants nothing and rechecks no enrollment.
func (h *applicationsHost) messageWatchHeld(program, contextName string) bool {
	h.messageWatchMu.Lock()
	defer h.messageWatchMu.Unlock()
	for w := range h.messageWatches {
		if w.ctx.Err() == nil && oasetup.SamePrograms(w.actor.Program, program) && w.actor.Context == contextName {
			return true
		}
	}
	for key, ended := range h.messageWatchEnds {
		watched, watchedContext, _ := strings.Cut(key, "\x00")
		if watchedContext == contextName && oasetup.SamePrograms(watched, program) && h.messageWatchClock().Sub(ended) < messageWatchGrace {
			return true
		}
	}
	return false
}

// messageReceivesOnlyWhileWatching reports whether application is the helper
// of an earlier release whose open inbox counts as a receiver only while it
// watches the addressed context: its former start profile did not receive
// before the chat was named.
func messageReceivesOnlyWhileWatching(application string) bool {
	profile, ok := startprofile.FormerOf(application)
	return ok && !profile.ReceivesBeforeChatNamed
}

// messageWatchMovedLocked wakes every reader of messageWatchChange. The
// caller holds messageWatchMu.
func (h *applicationsHost) messageWatchMovedLocked() {
	if h.messageWatchMoved != nil {
		close(h.messageWatchMoved)
	}
	h.messageWatchMoved = make(chan struct{})
}

// messageWatchChange closes when a watch next starts or ends.
func (h *applicationsHost) messageWatchChange() <-chan struct{} {
	h.messageWatchMu.Lock()
	defer h.messageWatchMu.Unlock()
	if h.messageWatchMoved == nil {
		h.messageWatchMoved = make(chan struct{})
	}
	return h.messageWatchMoved
}
