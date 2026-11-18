//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"testing"
)

// A moved helper on Linux is proven by the image it runs: the digest read
// from the process matches the hash recorded for the app's previous file,
// and any other hash proves nothing.
func TestMovedHelperRunsTheRecordedImageOnLinux(t *testing.T) {
	peer := peerOf(t)
	f, err := os.Open("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		t.Fatal(err)
	}
	recorded := hex.EncodeToString(sum.Sum(nil))
	if !movedHelperRunsRecordedImage(peer, recorded) {
		t.Fatal("the process's own image was not proven by its recorded hash")
	}
	if movedHelperRunsRecordedImage(peer, "0"+recorded[1:]) || movedHelperRunsRecordedImage(peer, "") {
		t.Fatal("another or no recorded hash proved the image")
	}
}
