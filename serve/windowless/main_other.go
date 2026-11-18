//go:build !windows

// Command openabstractionsw exists on Windows only. macOS and Linux start
// openabstractions directly.
package main

import "os"

func main() { os.Exit(2) }
