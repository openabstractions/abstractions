package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	credentials "github.com/openabstractions/abstraction-credentials/go"
)

// linuxFileStoreCommand is the command that makes the same choice without a
// terminal.
const linuxFileStoreCommand = "openabstractions credentials backend file"

// openOwnTerminal opens the controlling terminal of this command; tests
// replace it.
var openOwnTerminal = func() (io.ReadWriteCloser, error) {
	return os.OpenFile("/dev/tty", os.O_RDWR, 0)
}

// storeRetryReason is the reason an unavailable write gives when the runtime
// names no other: the store is there and did not answer this time.
const storeRetryReason = "the credential store did not answer; run the command again"

// chooseLinuxFileStore answers a refused credentials write. When the runtime
// reports no_secure_store on Linux, because it has no session bus and so no
// Secret Service, and no store choice is recorded, it asks in the command's own
// terminal whether to keep keys in the file store; a yes records that choice
// as "credentials backend file" does, and the running runtime opens that store
// at its next call. It reports whether the person chose the file store, and
// the reason a refusal gives: without a terminal, the command that chooses.
// state is the runtime state folder, or empty for the account's own.
func chooseLinuxFileStore(output, diagnostics io.Writer, outcome, reason, state string) (bool, string) {
	if outcome == "unavailable" && reason == "" {
		reason = storeRetryReason
	}
	if credentialsBackendGOOS != "linux" || outcome != "no_secure_store" {
		return false, reason
	}
	folder := state
	if folder == "" {
		root, err := managedJobRoot("")
		if err != nil {
			return false, reason
		}
		folder = filepath.Dir(root)
	}
	dir := filepath.Join(folder, "credentials")
	for _, marker := range []string{credentials.LinuxStoreMarker(dir), filepath.Join(dir, "backend")} {
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			return false, reason
		}
	}
	terminal, err := openOwnTerminal()
	if err != nil {
		return false, linuxFileStoreCommand
	}
	defer terminal.Close()
	if _, err := fmt.Fprintf(terminal, "%s [y/N] ", credentials.LinuxFileStoreQuestion); err != nil {
		return false, linuxFileStoreCommand
	}
	answer, _ := bufio.NewReader(terminal).ReadString('\n')
	if word := strings.ToLower(strings.TrimSpace(answer)); word != "y" && word != "yes" {
		return false, reason
	}
	if err := credentialsBackend(io.Discard, diagnostics, credentials.StoreFile, state); err != nil {
		fmt.Fprintln(diagnostics, err)
		return false, reason
	}
	return true, reason
}
