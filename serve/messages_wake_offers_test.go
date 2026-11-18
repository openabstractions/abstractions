package main

import (
	"fmt"
	"testing"
	"time"
)

// wakeOfferHelper polls a chat's headers each minute and starts a turn for
// each wake key it has not started one for, as the helper's ticket book
// does. It counts the turns started.
type wakeOfferHelper struct {
	offers  messageWakeOffers
	start   time.Time
	pending []string
	next    int
	ticket  string
	turns   int
}

func (h *wakeOfferHelper) arrive() string {
	h.next++
	key := fmt.Sprintf("chat-%020d", h.next)
	h.pending = append(h.pending, key)
	return key
}

func (h *wakeOfferHelper) poll(minute int) string {
	wake, _ := h.offers.offer("chat", "helper", h.pending, h.start.Add(time.Duration(minute)*time.Minute))
	if wake != "" && wake != h.ticket {
		h.ticket = wake
		h.turns++
	}
	return wake
}

func (h *wakeOfferHelper) read() {
	h.pending = nil
	h.offers.read("chat", "helper")
}

// A helper that never reads costs messageWakeNewOffers turns at once, then
// one turn per growing pause from the last offer.
func TestWakeOffersBoundAHelperThatNeverReads(t *testing.T) {
	for _, c := range []struct {
		every, minutes, turns int
	}{
		// Turns at 0, 10 and 20 minutes, then after 1 hour (80) and 4 more
		// hours (320); the 24-hour pause passes the 8 hours.
		{10, 8 * 60, 5},
		// Turns at 0, 1 and 2 minutes; the 1-hour pause passes the 30.
		{1, 30, 3},
	} {
		h := &wakeOfferHelper{start: time.Unix(1_800_000_000, 0)}
		for minute := 0; minute < c.minutes; minute++ {
			if minute%c.every == 0 {
				h.arrive()
			}
			h.poll(minute)
		}
		if h.turns != c.turns {
			t.Fatalf("a note every %d minutes for %d minutes started %d turns, want %d", c.every, c.minutes, h.turns, c.turns)
		}
	}
}

// A chat that reads each message is offered every new one at once.
func TestWakeOffersWakeAReadingChatForEachMessage(t *testing.T) {
	h := &wakeOfferHelper{start: time.Unix(1_800_000_000, 0)}
	for i := range 20 {
		key := h.arrive()
		if got := h.poll(i); got != key {
			t.Fatalf("message %d is offered %q, want %q at once", i+1, got, key)
		}
		h.read()
	}
	if h.turns != 20 {
		t.Fatal("turns", h.turns)
	}
}

// A newer key offered beside an older one, then expired, leaves the older
// key waiting: no second turn inside the lease. The answer does not depend
// on the order of the keys.
func TestWakeOffersKeepAKeyThatGoesBackWaiting(t *testing.T) {
	var w messageWakeOffers
	now := time.Unix(1_800_000_000, 0)
	k3, k5 := "chat-3", "chat-5"
	if wake, oldest := w.offer("chat", "helper", []string{k5, k3}, now); wake != k5 || oldest != k3 {
		t.Fatal(wake, oldest)
	}
	if wake, oldest := w.offer("chat", "helper", []string{k3, k5}, now.Add(time.Minute)); wake != k5 || oldest != k3 {
		t.Fatal("a repeated read changed its answer", wake, oldest)
	}
	for _, after := range []time.Duration{time.Minute, messageTurnWakeLease - time.Millisecond, messageTurnWakeLease, time.Hour - time.Millisecond} {
		if wake, _ := w.offer("chat", "helper", []string{k3}, now.Add(after)); wake != "" {
			t.Fatal("the older key is offered again at", after)
		}
	}
	if wake, _ := w.offer("chat", "helper", []string{k3}, now.Add(time.Hour)); wake != k3 {
		t.Fatal("the older key is not offered after the pause", wake)
	}
}
