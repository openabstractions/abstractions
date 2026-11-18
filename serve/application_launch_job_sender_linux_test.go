package main

import (
	"testing"

	"github.com/openabstractions/abstraction-resource/go/platform/dbus"
)

// A JobRemoved signal counts only from the owner of the user manager's
// name: the same signal from another connection on the bus is ignored.
func TestTheStartJobAnswersOnlyFromTheUserManager(t *testing.T) {
	const job = dbus.ObjectPath("/org/freedesktop/systemd1/job/7")
	jobs := make(chan *dbus.Message, 2)
	jobs <- &dbus.Message{Sender: ":1.99", Body: []any{uint32(7), job, "app.service", "done"}}
	jobs <- &dbus.Message{Sender: ":1.3", Body: []any{uint32(7), job, "app.service", "failed"}}
	result, err := jobResult(t.Context(), jobs, job, ":1.3")
	if err != nil || result != "failed" {
		t.Fatalf("result = %q, %v; want the manager's answer", result, err)
	}
}
