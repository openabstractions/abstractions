package plug

import "os/exec"

func start() error { return (&exec.Cmd{Path: "claude"}).Start() }
