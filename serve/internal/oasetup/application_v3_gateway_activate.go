package oasetup

import (
	"errors"
)

// ErrHeldProgramReplaced is a held program whose path names another file
// now: an update put a new file in its place.
var ErrHeldProgramReplaced = errors.New("application manifest: program no longer names held file")

// ErrHeldProgramChanged is a held program whose own file is not the one that
// was admitted: its identity or its metadata changed.
var ErrHeldProgramChanged = errors.New("application manifest: held file metadata changed")
