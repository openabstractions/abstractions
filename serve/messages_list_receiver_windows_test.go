//go:build windows

package main

import (
	"reflect"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A local listing with a receiver keeps that app's rows of the whole listing,
// and an app the caller may not see answers what an unknown app answers.
func TestLocalListingOfOneAppIsPartOfTheWholeList(t *testing.T) {
	r := newRoutingRun(t)
	r.open("live-one", "Pictures")
	r.open("live-two", "Reports")
	whole, err := r.f.reader.InboxesList(msg.InboxQuery{})
	if err != nil || whole.Outcome != msg.OutcomePage {
		t.Fatal(whole, err)
	}
	want := []msg.Inbox{}
	for _, row := range whole.Inboxes {
		if row.Program == "app:"+routingClaude {
			want = append(want, row)
		}
	}
	if len(want) != 2 || len(want) == len(whole.Inboxes) {
		t.Fatal("the whole listing lacks rows of two programs", whole.Inboxes)
	}
	one, err := r.f.reader.InboxesList(msg.InboxQuery{Receiver: "app:" + routingClaude})
	if err != nil || one.Outcome != msg.OutcomePage {
		t.Fatal(one, err)
	}
	for i := range one.Inboxes {
		one.Inboxes[i].LastSeenUnixMs = 0
	}
	for i := range want {
		want[i].LastSeenUnixMs = 0
	}
	if !reflect.DeepEqual(one.Inboxes, want) {
		t.Fatal("filtered rows differ from the whole listing's rows", one.Inboxes, want)
	}
	hidden, err := r.f.reader.InboxesList(msg.InboxQuery{Receiver: "app:oa-unpermitted-app"})
	unknown, err2 := r.f.reader.InboxesList(msg.InboxQuery{Receiver: "app:oa-no-such-app"})
	if err != nil || err2 != nil || hidden.Outcome != msg.OutcomePage || len(hidden.Inboxes) != 0 || len(hidden.NeedsPermission) != 0 || !reflect.DeepEqual(hidden, unknown) {
		t.Fatal("a hidden app answers differently from an unknown one", hidden, unknown)
	}
	if bad, err := r.f.reader.InboxesList(msg.InboxQuery{Receiver: "codex"}); err != nil || bad.Outcome != msg.OutcomeInvalid {
		t.Fatal("a malformed receiver", bad, err)
	}
}
