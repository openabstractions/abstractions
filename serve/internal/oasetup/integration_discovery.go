package oasetup

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"os"
	"path/filepath"
	"runtime"

	"strings"

	identity "github.com/openabstractions/abstraction-identity"

	"github.com/openabstractions/abstraction-identity/go/privatedir"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The integration roots discovery reads; tests replace them. Each folder
// <root>\<name> holds one vendor's integration: the image whose embedded
// application manifest names <name> registers as that app. The account root
// is user-writable, so an image there registers only when it is signed.
var (
	IntegrationMachineRoot = integrations.MachineFolder
	IntegrationAccountRoot = integrations.AccountFolder
)

// IntegrationFound is one integration folder and the program images in it,
// one of which may name the folder's app. signed is set for a folder under
// the user-writable account root.
type IntegrationFound struct {
	Folder   string
	Programs []string
	Signed   bool
	Machine  bool
	// replaces is set on an account copy the version rule chose over a
	// machine copy of the same app: it takes over the app's name as an
	// installed machine copy does. above is the machine copy's version,
	// which the image that registers must still exceed.
	Replaces bool
	Above    identity.FileVersion
	Holder   PublisherHolder
	// chosen marks the copy chooseIntegrationCopies chose for its app: the
	// machine copy, an account copy that replaces it, or an account copy
	// whose app has no machine copy. Its image takes over the app's name.
	Chosen  bool
	Install IntegrationInstall
}

// InstalledIntegrations lists the integration folders under both roots and
// the program images each holds.
func InstalledIntegrations() []IntegrationFound {
	var found []IntegrationFound
	read := func(root string, signed, machine bool) {
		if root == "" {
			return
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("applications: integrations folder unreadable", "folder", root, "error", err)
			}
			return
		}
		for _, e := range entries {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			dir := filepath.Join(root, e.Name())
			programs := integrationPrograms(dir)
			if len(programs) == 0 {
				slog.Warn("applications: integration folder holds no program", "folder", dir)
				continue
			}
			install, _ := ReadIntegrationInstall(dir, machine)
			found = append(found, IntegrationFound{Folder: dir, Programs: programs, Signed: signed, Machine: machine, Install: install})
		}
	}
	read(IntegrationMachineRoot(), false, true)
	read(IntegrationAccountRoot(), true, false)
	return found
}

// integrationPrograms are the regular program files directly in dir: on
// Windows its .exe files, elsewhere the files with an execute bit.
func integrationPrograms(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("applications: integration folder unreadable", "folder", dir, "error", err)
		return nil
	}
	var programs []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(e.Name()), ".exe") {
			continue
		}
		if runtime.GOOS != "windows" {
			// A program carries an execute bit; its documents, signatures
			// and connect.json do not.
			if info, err := e.Info(); err != nil || info.Mode().Perm()&0o111 == 0 {
				continue
			}
		}
		programs = append(programs, filepath.Join(dir, e.Name()))
	}
	return programs
}

// ErrFolderChainUnread marks a folder chain check that could not be read:
// the file was neither admitted nor refused.
var ErrFolderChainUnread = errors.New("the folder chain could not be read")

// ChainUnread is err from a folder chain check, marked errFolderChainUnread,
// when the chain could not be read, or nil when the chain was read and
// another account may change it.
func ChainUnread(err error) error {
	if err == nil || errors.Is(err, privatedir.ErrNotPrivate) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrFolderChainUnread, err)
}
