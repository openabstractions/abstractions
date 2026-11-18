package plug

import "syscall"

func start() error {
	_, err := syscall.ForkExec("claude", nil, nil)
	return err
}
