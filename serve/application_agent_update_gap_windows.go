package main

// renameAgentImageNoReplace moves from onto to and refuses an existing to.
func renameAgentImageNoReplace(from, to string) error { return moveFile(from, to, 0) }
