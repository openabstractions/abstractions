package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// desktopShellElevated reports whether this account's desktop shell in this
// session runs elevated, by the same proof the Presenter supervisor's launch
// meets. It is the one reading of that state: the supervisor logs by it and
// the runtime decides elevated callers' names by it.
func desktopShellElevated() bool {
	frame := new(oasetup.ShellFrame)
	oasetup.ShellFrameAnchor.Store(frame)
	defer oasetup.ShellFrameAnchor.CompareAndSwap(frame, nil)
	return errors.Is(oasetup.ShellIsThisAccount(frame), oasetup.ErrShellElevated)
}

// launchThroughShellVisible uses the same account/session proof as runtime
// activation and asks the desktop shell to show an interactive application.
func launchThroughShellVisible(image, dir string, args ...string) error {
	const swShowNormal = 1
	return oasetup.LaunchThroughShellMode(image, dir, swShowNormal, args...)
}
