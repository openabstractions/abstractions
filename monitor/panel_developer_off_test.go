//go:build !paneldev

package main

import (
	"errors"
	"testing"
)

// A Panel built without the paneldev tag refuses the developer page before
// it starts anything.
func TestReleasePanelRefusesDeveloperMode(t *testing.T) {
	err := runServicePanel("invalid address", false, false, "invalid page", true, applicationStart{})
	if !errors.Is(err, errPanelDeveloperUnavailable) {
		t.Fatalf("developer mode in a release build returned %v", err)
	}
}
