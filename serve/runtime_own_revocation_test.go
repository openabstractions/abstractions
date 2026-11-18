package main

import (
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// The runtime fetches its own image's revocation once per process, and a
// revoked answer writes one error line.
func TestRuntimeFetchesItsOwnRevocationOnce(t *testing.T) {
	fetches := 0
	var lines []string
	check := &ownRevocationCheck{
		image: os.Executable,
		fetch: func(*os.File) (identity.SignerKeys, identity.RevocationState, error) {
			fetches++
			return identity.SignerKeys{}, identity.RevocationRevoked, nil
		},
		errorf: func(msg string, _ ...any) { lines = append(lines, msg) },
	}
	<-check.start()
	<-check.start()
	if fetches != 1 || len(lines) != 1 {
		t.Fatalf("fetches %d, error lines %v", fetches, lines)
	}
}
