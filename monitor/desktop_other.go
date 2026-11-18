//go:build !windows

package main

import (
	"errors"
)

func windowed() bool { return false }

func nativeWebView2Available() bool { return false }

func fail(_ bool, err error) { panelFatal(err) }

func runResourceWindow(_ *panelRun, _ bool) error {
	return errors.New("native window unavailable on this platform; start the Panel without flags")
}
