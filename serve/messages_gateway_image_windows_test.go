package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
)

var messagesGatewayFixture compiledFixtureImage

func buildMessagesGatewayImage(path string) error {
	module, err := filepath.Abs(filepath.Join("..", "mcp-gateway"))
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
