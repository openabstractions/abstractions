package main

import (
	"context"
	"errors"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// The OpenCode entry an earlier version registered, with its words, and the
// installed package's manifest words of this version.
const (
	earlierOpenCodeTitle    = "OpenCode with OA"
	earlierOpenCodeGuidance = "Open OpenCode from its normal shortcut after this installer completes. Installing grants no permission; review each OA request at first use."
	currentOpenCodeTitle    = "OpenAbstractions for OpenCode"
	currentOpenCodeGuidance = "Open OpenCode as usual. Installing connected it to OpenAbstractions: your other apps reach OpenCode under the name opencode. OpenAbstractions asks you once when OpenCode first needs anything more."
)

// After an update the same program's entry takes the installed manifest's
// words through the first-use connect, without a removal that would release
// its permissions. Another program under the name is refused and kept.
func TestOpenCodeConnectUpdatesTheSameAppsEarlierWords(t *testing.T) {
	for _, kind := range []string{"same-program", "other-program"} {
		t.Run(kind, func(t *testing.T) {
			o, _, _, _, _ := openCodePairFixture(t, true)
			o.descriptor.Title, o.descriptor.StartGuidance = currentOpenCodeTitle, currentOpenCodeGuidance
			earlier := fwire.ApplicationDescriptor{Name: "opencode", Program: o.host.Program(), Title: earlierOpenCodeTitle, StartGuidance: earlierOpenCodeGuidance}
			if kind == "other-program" {
				earlier.Program = `C:\Other\OpenCode.exe`
			}
			apps := &applicationDirectoryFake{entries: map[string]fwire.ApplicationDescriptor{"opencode": earlier}}
			panel := &servicePanel{setupApps: apps, appRequests: applicationRequestsFor(t)}
			o.readHost = func(ctx context.Context) (*fwire.ApplicationDescriptor, error) {
				entry, readable := registeredApplication(ctx, apps, o.descriptor.Name)
				if !readable {
					return nil, errors.New("fixture registration cannot be read")
				}
				return entry, nil
			}
			view, err := o.connectFirstUse(t.Context(), panel)
			got := apps.entries["opencode"]
			if apps.removes != 0 {
				t.Fatal("the connect removed the entry and with it its permissions")
			}
			if kind == "other-program" {
				if err == nil || installedAgentConnectionReady(view) || got != earlier || apps.registers != 0 {
					t.Fatalf("another program's entry was replaced: %+v %v %+v", view, err, got)
				}
				return
			}
			if err != nil || !installedAgentConnectionReady(view) {
				t.Fatalf("the updated app is not connected: %+v %v", view, err)
			}
			if got.Title != currentOpenCodeTitle || got.StartGuidance != currentOpenCodeGuidance || got.Program != earlier.Program {
				t.Fatalf("the entry kept the earlier words: %+v", got)
			}
		})
	}
}
