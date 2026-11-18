package main

import (
	"strings"
	"testing"
)

// The Panel's registration rows name the app's page, and rows written with
// the earlier reason still count as the runtime's own.
func TestThePanelRegistrationReasonNamesThePage(t *testing.T) {
	if !strings.Contains(registeredPanelWhy, "its page") {
		t.Fatalf("the reason does not name the app's page: %q", registeredPanelWhy)
	}
	for _, why := range []string{registeredPanelWhy, registeredPanelWhyBefore} {
		if !runtimeWrittenWhy(why) {
			t.Errorf("%q is not the runtime's own reason", why)
		}
	}
}
