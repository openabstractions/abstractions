package main

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// TestMain runs the tests with the person's per-user folders inside a
// temporary folder (personfolders.Main).
func TestMain(m *testing.M) {
	if journeyGatewayFixtureMain() {
		return
	}
	os.Exit(personfolders.Main(m))
}
