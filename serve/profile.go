package main

import (
	"strings"
)

// noRuntimeFirstLine is the one sentence every command uses to report that no
// runtime answered at all. The specific cause follows on its own second line.
const noRuntimeFirstLine = "no runtime answered"

// runtimeMismatchCause reports the second line for a runtime this command
// reached that answered as a different program, account or process than the
// one this command expects: the identity/listen package's server-trust check
// failed. detail is an error's full chain text, or its already-stringified
// form; both carry the same marker.
func runtimeMismatchCause(detail string) (string, bool) {
	const marker = "connected server is not trusted"
	i := strings.Index(detail, marker)
	if i < 0 {
		return "", false
	}
	cause := strings.TrimSpace(strings.TrimPrefix(detail[i+len(marker):], ":"))
	// A cause that starts with "." is the resolver's next sentence: the
	// trust check itself named no cause.
	if cause == "" || strings.HasPrefix(cause, ".") {
		cause = "the connected server did not match the program, account or process this command expects"
	}
	return cause, true
}
