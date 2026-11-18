package main

import (
	"testing"
	"time"
)

// A chat's last-seen date follows the system's short date and time, and the
// fixed form stands only while the system gives none.
func TestChatLastSeenFollowsTheSystemFormat(t *testing.T) {
	saved := systemClockFormat
	t.Cleanup(func() { systemClockFormat = saved })
	at := time.Date(2026, 12, 8, 15, 4, 0, 0, time.Local)
	for _, c := range []struct {
		format clockFormat
		want   string
	}{
		{clockFormat{ShortDate: "dd.MM.yyyy", ShortTime: "HH:mm"}, "08.12.2026 15:04"},
		{clockFormat{ShortDate: "M/d/yyyy", ShortTime: "h:mm tt"}, "12/8/2026 3:04 PM"},
		{clockFormat{ShortDate: "yyyy-MM-dd", ShortTime: "H'h'mm"}, "2026-12-08 15h04"},
		{clockFormat{}, "2026-12-08 15:04"},
	} {
		systemClockFormat = func() clockFormat { return c.format }
		if got := clockDateTimeText(at); got != c.want {
			t.Errorf("%+v: %q, want %q", c.format, got, c.want)
		}
	}
}
