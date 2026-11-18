package oasetup

import (
	identity "github.com/openabstractions/abstraction-identity"
)

// PublisherHolder is the image that holds another maker's name: its program, its
// publisher when it is signed, and whether it lies in the name's machine
// integrations folder.
type PublisherHolder struct {
	Program string
	Maker   identity.Maker
	Signed  bool
	Machine bool
}

// HoldsByPublisherOrFolder reports whether h decides for its name: a signed
// holder by its publisher, an unsigned one by its machine folder.
func (h PublisherHolder) HoldsByPublisherOrFolder() bool {
	return h.Signed || h.Machine
}
