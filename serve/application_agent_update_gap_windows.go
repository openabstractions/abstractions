package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

// renameAgentImageNoReplace moves from onto to and refuses an existing to.
func renameAgentImageNoReplace(from, to string) error { return oasetup.MoveFile(from, to, 0) }
