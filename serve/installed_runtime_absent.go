package main

import (
	"errors"

	corebootstrap "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
)

// installedRuntimeAbsent is true when installed-runtime selection completed
// and found no runtime installed. Every other selection failure, a refused
// or unreadable installation among them, is not absence: the caller refuses.
func installedRuntimeAbsent(err error) bool {
	return errors.Is(err, corebootstrap.ErrNotInstalled)
}
