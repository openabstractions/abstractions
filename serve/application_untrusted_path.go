package main

import "errors"

// errUntrustedImagePath is the Linux refusal of an image outside a root-only
// folder; other platforms give an image standing by its signature.
var errUntrustedImagePath = errors.New("identity:untrusted_path")
