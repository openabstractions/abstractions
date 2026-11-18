package oasetup

import (
	"errors"
)

// ErrImageUntrusted marks a definite answer of the trust check: the image is
// known untrusted. Any answer without it, and any answer with a transient
// cause, is not known yet.
var ErrImageUntrusted = errors.New("the image does not have this runtime's authority")

// ErrTrustNotRead is the answer when the trust of an image stays unknown
// until the caller's deadline. The next call reads it again.
var ErrTrustNotRead = errors.New("could not be read yet")
