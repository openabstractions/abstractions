package main

import (
	"errors"
	"fmt"
	"testing"

	corebootstrap "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
)

// A machine with no installed runtime has no shared gateway to exclude: the
// wrapped answer of installed-runtime selection reads as absent, so an
// isolated runtime's agent enrollment goes on (public run 51224490047
// answered native_identity).
func TestNoInstalledRuntimeIsAbsentThroughItsWrapping(t *testing.T) {
	if !installedRuntimeAbsent(fmt.Errorf("select installed runtime: %w", corebootstrap.ErrNotInstalled)) {
		t.Fatal("a wrapped not-installed answer reads as a failure")
	}
	// Selection's other causes wrap the same base error; each one refuses.
	for _, cause := range []error{
		fmt.Errorf("%w: ambiguous product enumeration", corebootstrap.ErrNoTrustedInstallation),
		fmt.Errorf("%w: unexpected product state", corebootstrap.ErrNoTrustedInstallation),
		fmt.Errorf("%w: installation location is not an absolute local path", corebootstrap.ErrNoTrustedInstallation),
		fmt.Errorf("%w: select outside thread impersonation", corebootstrap.ErrNoTrustedInstallation),
		fmt.Errorf("%w: user manager query: %w", corebootstrap.ErrNoTrustedInstallation, errors.New("exit status 1")),
		fmt.Errorf("%w: installed executable: %w", corebootstrap.ErrNoTrustedInstallation, errors.New("permission denied")),
		fmt.Errorf("%w: installed LaunchAgent: %v", corebootstrap.ErrNoTrustedInstallation, "unreadable"),
		corebootstrap.ErrNoTrustedInstallation,
		errors.New("installation registration unreadable"),
	} {
		if installedRuntimeAbsent(fmt.Errorf("select installed runtime: %w", cause)) {
			t.Errorf("%v reads as no runtime installed", cause)
		}
	}
}
