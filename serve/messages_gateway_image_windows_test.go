package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
)

var (
	messagesGatewayFixture compiledFixtureImage
	journeyGatewayFixture  compiledFixtureImage
)

func buildMessagesGatewayImage(path string) error {
	return buildGatewayTestImage(path, filepath.Join("..", "mcp-gateway", "gateway", "internal", "agentconn"))
}

// buildJourneyGatewayImage is the gateway program's own test binary. Under
// OA_JOURNEY_GATEWAY it runs the shipped program against an isolated runtime.
func buildJourneyGatewayImage(path string) error {
	return buildGatewayTestImage(path, filepath.Join("..", "mcp-gateway"))
}

func buildGatewayTestImage(path, dir string) error {
	module, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	out, err := exec.Command("go", "-C", module, "test", "-c", "-o", path, ".").CombinedOutput()
	if err != nil {
		return fmt.Errorf("gateway fixture build: %w\n%s", err, out)
	}
	return nil
}

func messagesGatewayImage(t *testing.T) []byte {
	t.Helper()
	return messagesGatewayFixture.bytes(t, buildMessagesGatewayImage)
}

func writeMessagesGatewayFixture(t *testing.T, path string) {
	t.Helper()
	messagesGatewayFixture.write(t, path, buildMessagesGatewayImage)
}
