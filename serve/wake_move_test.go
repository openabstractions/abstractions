package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A wake move grants nothing. An account on defaults gets no notification;
// an account where the person allowed starts gets one, once.
func TestWakeMoveNotifiesOnceAndGrantsNothing(t *testing.T) {
	allowed := legacyStartRule{Action: grants.ApplicationMessageStartAction, Resource: "app:fixture-agent/start:" + strings.Repeat("a", 64), Permitted: true}
	other := legacyStartRule{Action: grants.ApplicationMessageStartAction, Resource: "app:other-agent/start:" + strings.Repeat("b", 64), Permitted: true}
	for _, tc := range []struct {
		name  string
		rules []legacyStartRule
		want  int
	}{
		{"defaults", nil, 0},
		{"another app allowed", []legacyStartRule{other}, 0},
		{"refused start", []legacyStartRule{{Action: allowed.Action, Resource: allowed.Resource}}, 0},
		{"person allowed", []legacyStartRule{other, allowed}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posted []askwire.NotificationRequest
			m := wakeMove{receiver: "fixture-agent", title: "Fixture", marker: filepath.Join(t.TempDir(), "wake-move-fixture-agent"),
				rules: func(context.Context) ([]legacyStartRule, error) { return tc.rules, nil },
				post: func(_ context.Context, q askwire.NotificationRequest) error {
					posted = append(posted, q)
					return nil
				}}
			for range 2 {
				if _, err := m.run(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if len(posted) != tc.want {
				t.Fatalf("posted %d notifications, want %d", len(posted), tc.want)
			}
			if tc.want == 1 && (len(posted[0].Actions) != 1 || posted[0].Actions[0].ID != wakeMoveAction || !strings.Contains(posted[0].Title, "Fixture")) {
				t.Fatalf("notification %+v", posted[0])
			}
		})
	}
}
