package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The program hands the connector the product's own signer checks: on a
// signed build an unsigned published connector is refused as successor.
func TestUnsignedSuccessorIsRefusedThroughTheProduct(t *testing.T) {
	connector.Use(product.Runtime{})
	moved, err := exec.LookPath("py.exe")
	if err != nil || !product.Signed(moved) {
		t.Skip("no program with an embedded signer to stand for a signed moved image")
	}
	candidate := filepath.Join(t.TempDir(), "openabstractions-mcp.exe")
	if err := os.WriteFile(candidate, []byte("MZ unsigned"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !connector.RefusesSuccessor(candidate, moved) {
		t.Fatal("an unsigned successor was accepted on a signed build")
	}
	if connector.RefusesSuccessor(moved, moved) {
		t.Fatal("the moved image's own publisher was refused")
	}
}
