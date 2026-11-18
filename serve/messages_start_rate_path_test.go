package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// TestMessageStartRateChoicesReachTheStartCount saves each Panel choice for
// how often apps may open on their own through the runtime's config service,
// and reads it back as the runtime does. Starts are counted with the rate
// read: 10 an hour admits ten and refuses the eleventh, and No limit admits
// the eleventh.
func TestMessageStartRateChoicesReachTheStartCount(t *testing.T) {
	options := runtimeFlags{stateDir: t.TempDir()}
	path := filepath.Join(t.TempDir(), "config.json")
	serveRuntimeConfigFixture(t, &options, path)
	host := &applicationsHost{}
	configureRuntimeMessageStartSettings(host, options)
	for _, choice := range []struct {
		word  string
		limit int
	}{{"none", 0}, {"10", 10}, {"30", 30}, {"60", 60}} {
		t.Run(choice.word, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(`{"messages_start_per_hour":"`+choice.word+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			settings, err := host.readMessageStartSettings(context.Background(), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if choice.limit == 0 && settings.PerHour != messageStartNoLimit || choice.limit != 0 && settings.PerHour != choice.limit {
				t.Fatalf("the runtime reads %d for %q", settings.PerHour, choice.word)
			}
			if choice.limit > 10 {
				return
			}
			d, _, app, _ := activationFixture(t, time.Second)
			admitted := 10
			if choice.limit == 0 {
				admitted = 11
			}
			for index := 0; index <= admitted; index++ {
				d.mu.Lock()
				ok, err := d.reserveMessageStartLocked(context.Background(), applicationMessageStartReservation{Account: app.Account, Program: app.Program, Attempt: fmt.Sprint(index), Message: fmt.Sprint(index)},
					func(map[string]wire.ApplicationDescriptor) error { return nil }, settings.PerHour)
				d.mu.Unlock()
				refused := !ok || err != nil
				if index < admitted && refused {
					t.Fatalf("start %d refused under %q: %v", index+1, choice.word, err)
				}
				if index == admitted && choice.limit != 0 && !refused {
					t.Fatalf("start %d admitted under %q", index+1, choice.word)
				}
			}
		})
	}
}
