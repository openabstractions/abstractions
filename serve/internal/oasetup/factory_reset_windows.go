package oasetup

import (
	"context"
	"errors"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"

	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

func FactoryResetRoots() (ResetRoots, error) {
	if err := RefuseVirtualizedProfile("factory-reset", bootstrap.CurrentProfileView); err != nil {
		return ResetRoots{}, err
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return ResetRoots{}, errors.New("factory-reset: run as your ordinary account")
	}
	return FactoryResetAccountRoots()
}

func FactoryResetAccountRoots() (ResetRoots, error) {
	local, roaming, err := layout.WindowsAccountFolders(layout.Current())
	if err != nil {
		return ResetRoots{}, err
	}
	return ResetRoots{local, roaming}, nil
}

// AccountSettingsGuard holds the account's settings lifecycle lock for a
// command that selects no private state, as runtimeSettingsGuard does for
// empty runtime flags.
func AccountSettingsGuard(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := FactoryResetAccountRoots()
	if err != nil {
		return nil, err
	}
	return ResetGuard(ctx, r, true)
}
