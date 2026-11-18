//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	clicommand "github.com/openabstractions/abstractions/serve/command"
	"golang.org/x/sys/windows"
)

// claimQuestionPresenter holds this account's session-local presenter object
// for the presenter's lifetime. A start that meets this account's running
// presenter exits quietly; closing the last handle permits a later start.
// The object is lifecycle exclusion and conveys no identity or authority.
// Explicit runtime endpoints get separate presenters for isolated development.
//
// It also holds the earlier object that names no account, so an older
// presenter of any account started later in this session exits quietly
// beside it. An older presenter of this account that still holds the earlier
// object, as during an update, is waited for until it exits. An object of
// another account, or one whose owner cannot be read, never stops this
// account's presenter: it is logged and passed over. Another account can
// create this account's object first; this presenter then runs without the
// exclusion, and a second presenter of this account may run beside it.
// Both share the session's question slot (claimQuestionPopup), so one
// question shows at a time.
func claimQuestionPresenter(endpoint string) (release func(), acquired bool, err error) {
	account, err := clicommand.CurrentAccount()
	if err != nil {
		return nil, false, fmt.Errorf("hold the native question window: %w", err)
	}
	var held []windows.Handle
	release = func() {
		for _, h := range held {
			windows.CloseHandle(h)
		}
	}
	current := clicommand.QuestionPresenterClaim(account, endpoint)
	handle, owner, err := createPresenterObject(current)
	switch {
	case err != nil:
		return nil, false, err
	case handle != 0:
		held = append(held, handle)
	case owner == clicommand.ClaimOwn:
		return nil, false, nil
	default:
		slog.Info("question presenter object {current} is {owner}; this account's questions are shown without it", "component", "panel", "current", current, "owner", owner)
	}
	earlier := clicommand.EarlierQuestionPresenterClaim(endpoint)
	waited := false
	for {
		handle, owner, err := createPresenterObject(earlier)
		if err != nil {
			release()
			return nil, false, err
		}
		if handle != 0 {
			held = append(held, handle)
			break
		}
		if owner != clicommand.ClaimOwn {
			slog.Info("earlier question presenter object {earlier} is {owner}; this account's questions are shown beside it", "component", "panel", "earlier", earlier, "owner", owner)
			break
		}
		found := waitEarlierPresenter(func() {
			if !waited {
				slog.Info("an earlier question presenter of this account holds {earlier}; this presenter starts when it exits", "component", "panel", "earlier", earlier)
				waited = true
			}
		})
		if !found {
			slog.Info("the earlier question presenter holding {earlier} was not found; this account's questions are shown beside it", "component", "panel", "earlier", earlier)
			break
		}
	}
	return release, true, nil
}

// presenterObjectOwner reads whose an existing object is; tests replace it.
var presenterObjectOwner = clicommand.ReadClaimOwner

// createPresenterObject creates and holds object, owned by this account's
// user, or returns no handle and whose the existing object is.
func createPresenterObject(object string) (windows.Handle, clicommand.ClaimOwner, error) {
	handle, err := clicommand.CreateClaim(object)
	if err == nil {
		return handle, clicommand.ClaimAbsent, nil
	}
	// An object name held by something else counts as unreadable.
	if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		return 0, 0, fmt.Errorf("hold the native question window: %w", err)
	}
	owner := presenterObjectOwner(object)
	if owner == clicommand.ClaimAbsent {
		// The holder exited between the two calls: create again.
		return createPresenterObject(object)
	}
	return 0, owner, nil
}

// waitEarlierPresenter blocks until one other process of this account in
// this session that runs this program's image exits, calling waiting once
// it has them. It reports false when there is none to wait for.
func waitEarlierPresenter(waiting func()) bool {
	handles := earlierPresenterProcesses()
	if len(handles) == 0 {
		return false
	}
	waiting()
	defer func() {
		for _, h := range handles {
			windows.CloseHandle(h)
		}
	}()
	_, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
	return err == nil
}

func earlierPresenterProcesses() []windows.Handle {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	return clicommand.AccountProcesses(self)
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
