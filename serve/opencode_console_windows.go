//go:build windows

package main

import (
	"context"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// startConsoleGuest starts a sandboxed program that shares this process's
// console, guarded as a box session guards it. The caller calls release on
// every way out, after the program's job has ended: it discards the replies
// to the program's terminal queries pending in the console input, and
// restores the console modes the program may have changed (KIT-B5).
func startConsoleGuest(ctx context.Context, options supervision.Options) (process *supervision.Process, release func(), err error) {
	options.InheritConsole = true
	console := box.GuardConsole()
	process, err = supervision.Start(ctx, options)
	if err != nil {
		console.Release()
		return nil, func() {}, err
	}
	return process, console.Release, nil
}
