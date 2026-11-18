package oasetup

import (
	"fmt"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
)

// WrongRuntimeFirstLine is the one sentence every command uses to report that
// the runtime it reached, or would reach, is not the one it expects. The
// specific cause follows on its own second line.
const WrongRuntimeFirstLine = "the runtime this command reached is not the one it expects"

// WrongRuntime formats the two-line message: the standard first sentence,
// then cause naming the specific reason.
func WrongRuntime(command, cause string) string {
	return fmt.Sprintf("%s: %s\n%s", command, WrongRuntimeFirstLine, cause)
}

// PackagedAppPhrase names a packaged host in the one sentence every command
// uses to say a runtime started here would keep private AppData: the family
// name in parentheses when there is one to show, since it identifies which
// packaged app this is; the plain phrase otherwise.
func PackagedAppPhrase(family string) string {
	if family == "" {
		return "this shell runs inside a packaged app, whose private AppData a runtime started here would keep"
	}
	return fmt.Sprintf("this shell runs inside a packaged app (%s), whose private AppData a runtime started here would keep", family)
}

// RefuseVirtualizedProfile refuses command when probe reports a virtualized or
// unknown profile view. A runtime there would serve one package's private copy
// of the account's rights, credentials and config, and every other application
// of the account would see different state (research/packaged-activation).
func RefuseVirtualizedProfile(command string, probe func() (bootstrap.ProfileView, error)) error {
	view, err := probe()
	if err != nil {
		return &ExitError{Code: ExitVirtualizedProfile, Err: fmt.Errorf("%s", WrongRuntime(command, fmt.Sprintf("this process's profile view could not be read: %v", err)))}
	}
	if !view.Virtualized {
		return nil
	}
	return &ExitError{Code: ExitVirtualizedProfile, Err: fmt.Errorf("%s", WrongRuntime(command, PackagedAppPhrase(view.Family)))}
}
