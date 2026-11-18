package plug

import "os/exec"

func find() (string, error) {
	var exit *exec.ExitError
	_ = exit
	return exec.LookPath("claude")
}
