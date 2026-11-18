package main

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// An app list another program holds past the start leaves the run without
// apps and messages: applications@3 and messages@1 resolve not ready, never a
// refusal. Once the holder lets go the run ends with start again (exit 7),
// and a fresh start has every registration, saved permission, chat and
// waiting message.
func TestAnAppListHeldPastTheStartStartsTheRuntimeAgain(t *testing.T) {
	for _, c := range []struct {
		history string
		check   func(*testing.T, *accountHistory)
	}{
		{"agents", func(t *testing.T, a *accountHistory) { accountHistoryAgentsKept(t, a); accountHistoryRuleKept(t, a) }},
		{"messages", func(t *testing.T, a *accountHistory) { checkAccountHistoryMessages(t, a, "messages") }},
	} {
		t.Run(c.history, func(t *testing.T) {
			var release func()
			held := runAccountHistory(t, "", c.history, true, func(o *runtimeFlags) {
				release = holdFileUnshared(t, filepath.Join(o.stateDir, "applications", "descriptors.json"))
			})
			if held.h != nil {
				t.Fatal("the runtime composed its applications host while the app list was held")
			}
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			for _, contract := range []string{applicationsV3Contract, "abstraction.facade/messages@1"} {
				if _, err := held.machine.ResolveService(ctx, contract, client.Requirements{Scope: client.ScopeLocal}); !resolvedNotReady(err) {
					t.Fatalf("%s while the app list was held: %v, want not ready", contract, err)
				}
			}
			select {
			case <-held.run.ended:
				t.Fatalf("the run ended while the app list was held: %v", held.run.err)
			default:
			}
			release()
			select {
			case <-held.run.ended:
			case <-ctx.Done():
				t.Fatal("the run did not end once the app list was let go")
			}
			var exit *oasetup.ExitError
			if err := held.run.err; !errors.As(runtimeExit(err), &exit) || exit.Code != oasetup.ExitStartAgain || err.Error() != "The app list can be read now. Run the command again to use it." {
				t.Fatalf("the run ended with %v, want start again", err)
			}
			fresh := runAccountHistory(t, held.options.stateDir, c.history, false)
			if fresh.h == nil {
				t.Fatal("the fresh start composed no applications host")
			}
			c.check(t, fresh)
		})
	}
}
