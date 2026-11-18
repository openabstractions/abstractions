package plug

import . "os/exec"

func start() error { return CommandContext(nil, "claude").Start() }
