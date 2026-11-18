//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// claimQuestionPresenter holds a session-local kernel object for the presenter's
// lifetime. Repeated startup exits quietly; closing the last handle permits a
// later start. This is lifecycle exclusion and conveys no identity or authority.
// Explicit runtime endpoints get separate presenters for isolated development.
func claimQuestionPresenter(endpoint string) (release func(), acquired bool, err error) {
	return claimPresenterObject(fmt.Sprintf(`Local\OpenAbstractions.QuestionPresenter.%x`, sha256.Sum256([]byte(endpoint))))
}

// A popup slot belongs to the interactive session, including separate
// presenter processes handling explicit Panel handoffs.
func claimQuestionPopup(ctx context.Context) (func(), error) {
	path, err := questionPopupPath()
	if err != nil {
		return nil, err
	}
	if err := privatedir.Ensure(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return cas.LockContext(ctx, path, false)
}

func questionPopupPath() (string, error) {
	session, err := presenterSessionID()
	if err != nil {
		return "", err
	}
	folder, err := presenterFolder()
	if err != nil {
		return "", err
	}
	return filepath.Join(folder, fmt.Sprintf("question-%d", session)), nil
}

// presenterFolder is the presenter folder of this account, under the known
// local application data folder.
func presenterFolder() (string, error) {
	data, err := layout.LocalAppData()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "OpenAbstractions", "presenter"), nil
}

// presenterStateFolder is the state folder of the presenter that claims
// endpoint's presenter object: the presenter folder for the installed
// runtime, and one child of it per explicit runtime endpoint, as each of
// those runs a presenter of its own. It is made private to this account.
func presenterStateFolder(endpoint string) (string, error) {
	folder, err := presenterFolder()
	if err != nil {
		return "", err
	}
	if endpoint != "" {
		sum := sha256.Sum256([]byte(endpoint))
		folder = filepath.Join(folder, fmt.Sprintf("runtime-%x", sum[:8]))
	}
	if err := privatedir.Ensure(folder); err != nil {
		return "", err
	}
	return folder, nil
}

func claimPresenterObject(object string) (release func(), acquired bool, err error) {
	name, err := windows.UTF16PtrFromString(object)
	if err != nil {
		return nil, false, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(handle)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("claim native question presenter: %w", err)
	}
	return func() { windows.CloseHandle(handle) }, true, nil
}
