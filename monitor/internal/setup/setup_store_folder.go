package setup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// setupStoreFolder checks a folder the person chose for a reserved store, for
// the chooser's message: an existing absolute local folder, resolved through
// its links, whose file identity names a chat store's name. The inventory
// checks the folder again on every read.
func setupStoreFolder(path, store string) (storeconfig.SetupStoreRoot, error) {
	if !storeconfig.SetupStore(store) || strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return storeconfig.SetupStoreRoot{}, errors.New("choose an absolute local folder and a reserved Setup inventory store")
	}
	if err := identity.LocalPath(path); err != nil {
		return storeconfig.SetupStoreRoot{}, errors.New("choose a folder on a local drive, not a network or device path")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return storeconfig.SetupStoreRoot{}, errors.New("that folder cannot be opened")
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil || !filepath.IsAbs(resolved) {
		return storeconfig.SetupStoreRoot{}, errors.New("that folder does not resolve to an absolute local path")
	}
	if err := identity.LocalPath(resolved); err != nil {
		return storeconfig.SetupStoreRoot{}, errors.New("that folder resolves to a network or device path")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return storeconfig.SetupStoreRoot{}, errors.New("choose an existing folder")
	}
	fileKey, err := identity.FileKey(resolved)
	if err != nil {
		return storeconfig.SetupStoreRoot{}, errors.New("that folder's local identity cannot be read")
	}
	if strings.HasPrefix(store, "oa-chat-") && storeconfig.ChatStore(fileKey) != store {
		return storeconfig.SetupStoreRoot{}, errors.New("the selected folder does not match its identity-derived store")
	}
	return storeconfig.SetupStoreRoot{Store: store, Path: resolved, ExpectedFileKey: fileKey}, nil
}

// setupStoreDocument is the per-store document for root. It refuses a folder
// replaced between the person's choice and the write.
func setupStoreDocument(root storeconfig.SetupStoreRoot) ([]byte, error) {
	document := storeconfig.SetupStoreDocument{ExtraRoots: []storeconfig.SetupStoreRoot{root}}
	if err := document.Validate(); err != nil {
		return nil, err
	}
	current, err := setupStoreFolder(root.Path, root.Store)
	if err != nil {
		if strings.HasPrefix(root.Store, "oa-chat-") && strings.Contains(err.Error(), "identity-derived store") {
			return nil, errors.New("the selected folder identity changed; select it again")
		}
		return nil, err
	}
	if current.Path != root.Path || current.ExpectedFileKey != root.ExpectedFileKey {
		return nil, errors.New("the selected folder identity changed; select it again")
	}
	return document.Encode()
}
