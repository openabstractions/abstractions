//go:build !windows

package oasetup

import (
	"errors"
)

func FactoryResetRoots() (ResetRoots, error) {
	return ResetRoots{}, errors.New("factory-reset: Windows settings reset is supported here")
}

func FactoryResetAccountRoots() (ResetRoots, error) { return FactoryResetRoots() }
