package plug

import run "os/exec"

func start() error { return run.Command("claude").Start() }
