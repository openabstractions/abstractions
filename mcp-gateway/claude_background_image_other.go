//go:build !windows

package main

import "context"

func claudeCurrentHelper(context.Context, string) bool { return false }
