package main

import (
	"os"
	"path/filepath"
	"testing"
)

const installedGateway = "installed-gateway"

// An absolute name for the fixture program, as a saved connection has.
var fixtureGatewayProgram, _ = filepath.Abs("fixture-gateway")

// programImage is a held file named name that is never started.
func programImage(t *testing.T, name string) *agentFixtureImage {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	return fileImage(t, path)
}
