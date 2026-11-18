package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A message is a peer's unless this very chat of this very app on this
// computer sent it: another chat of the app and a paired PC's
// message, whatever label it claims, are peers'.
func TestHandsPeerMessageCountsAllButThisChat(t *testing.T) {
	page := func(h msg.Header) msg.Page { return msg.Page{Messages: []msg.Message{{Header: h}}} }
	for _, c := range []struct {
		name string
		h    msg.Header
		want bool
	}{
		{"this chat", msg.Header{From: "app:helper", FromContext: "mine"}, false},
		{"another app", msg.Header{From: "app:other", FromContext: "mine"}, true},
		{"another chat of the app", msg.Header{From: "app:helper", FromContext: "theirs"}, true},
		{"a paired PC under this chat's label", msg.Header{From: "app:helper", FromContext: "mine", RemoteOrigin: &msg.RemoteOrigin{}}, true},
		{"a delivery report", msg.Header{From: "app:other", Delivery: new(msg.Delivery)}, false},
	} {
		if got := handsPeerMessage(page(c.h), "helper", "mine"); got != c.want {
			t.Errorf("%s: peer = %v; want %v", c.name, got, c.want)
		}
	}
}
