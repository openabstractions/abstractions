//go:build !linux

package main

import "errors"

func runLinuxDesktopPanel(_ string) error {
	return errors.New("the browser desktop Panel is available on Linux")
}
