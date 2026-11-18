// Command oa-sign-feed is the release step that signs the package feed:
// oa-sign-feed <key file> <releases.json> writes <releases.json>.sig, the hex
// Ed25519 signature the Panel checks (releases.VerifyFeed). The key file holds
// the release key's 32-byte seed in hex and stays outside the repository.
package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: oa-sign-feed <key file> <releases.json>")
		os.Exit(2)
	}
	if err := sign(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "oa-sign-feed:", err)
		os.Exit(1)
	}
}

func sign(keyFile, feed string) error {
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("%s holds no 32-byte hex seed", keyFile)
	}
	doc, err := os.ReadFile(feed)
	if err != nil {
		return err
	}
	key := ed25519.NewKeyFromSeed(seed)
	sig := releases.SignFeed(doc, key)
	if _, _, err := releases.VerifyFeed(doc, sig, key.Public().(ed25519.PublicKey)); err != nil {
		return err
	}
	return os.WriteFile(feed+".sig", sig, 0o644)
}
