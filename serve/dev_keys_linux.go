//go:build linux

package main

import (
	"errors"
	"os"
)

// devStore is the account's development key store. Linux has none until
// its verifier lands.
func devStore() devKeyStore { return nil }

func ensureDevTrustFolder(folder string) (func(), error) {
	return func() {}, os.MkdirAll(folder, 0o755)
}

func holdDevTrustFolder(string) (func(), error) { return func() {}, nil }

func elevateSelf([]string) error {
	return errors.New("development keys are not available on Linux yet")
}
