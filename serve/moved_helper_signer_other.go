//go:build !darwin

package main

import (
	"errors"
	"os"
)

// placedHelperHasSigner refuses: a moved helper is proven here by its image.
// Tests replace it.
var placedHelperHasSigner = func(*os.File, helperSigner) error {
	return errors.New("no signature proof for a moved helper on this system")
}

// heldImageSigner reads no signer here: an image is recorded by its bytes.
var heldImageSigner = func(*os.File) *helperSigner { return nil }

// placedHelperRuntimeTeam refuses: a moved helper is proven here by its
// image. Tests replace it.
var placedHelperRuntimeTeam = func(*os.File) error {
	return errors.New("no signature proof for a moved helper on this system")
}
