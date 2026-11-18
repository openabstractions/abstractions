package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const installedGateway = "installed-gateway"

// An absolute name for the fixture program, as a saved connection has.
var fixtureGatewayProgram, _ = filepath.Abs("fixture-gateway")

// throughGateway gives c an installed gateway. Every setup command must run
// it and name the held helper; c's own command then sees that helper as its
// program. A connection the gateway saved reads back as saved.
func throughGateway(t *testing.T, c *claudePanelConnections) {
	t.Helper()
	if c.image == nil {
		c.image = func(context.Context) (claudePanelImage, error) {
			return &claudePanelFixtureImage{program: installedGateway, key: "gateway-key"}, nil
		}
	}
	inner, helper, rows := c.command, "", []claudeSavedConnection(nil)
	c.command = func(ctx context.Context, program string, args ...string) ([]byte, error) {
		if args[0] == "connections" && rows != nil {
			raw, err := json.Marshal(map[string]any{"outcome": "page", "connections": rows})
			rows = nil // Connect reads back once; later reads are c's own
			return raw, err
		}
		at := slices.Index(args, "--helper-program")
		if at < 0 {
			if helper != "" && args[0] != "disconnect" {
				program = helper
			}
			return inner(ctx, program, args...)
		}
		if len(args) != at+4 || args[at+2] != "--helper-key" || args[at+3] == "" {
			t.Errorf("setup command names no held helper: %q", args)
		}
		if gateway, err := c.image(ctx); err != nil || program != gateway.Program() {
			t.Errorf("setup command ran %s", program)
		}
		helper = args[at+1]
		raw, err := inner(ctx, helper, args[:at]...)
		if err == nil && (args[0] == "connect" || args[0] == "plugin" && slices.Contains(args, "--project")) {
			kind := map[string]string{"connect": "user", "plugin": "plugin"}[args[0]]
			folder, _ := filepath.Abs(".")
			rows = []claudeSavedConnection{{Project: folder, ProjectKey: "project", Program: helper, ProgramKey: "helper", Name: "OpenAbstractions", Registration: "saved", Kind: kind}}
		}
		return raw, err
	}
}

// programImage is a held file named name that is never started.
func programImage(t *testing.T, name string) *claudePanelFixtureImage {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	return fileImage(t, path)
}
