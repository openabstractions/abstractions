package plug

import "os/exec"

func start() error { return exec.Command("claude").Start() }
