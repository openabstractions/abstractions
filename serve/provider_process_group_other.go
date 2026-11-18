//go:build !windows && !darwin

package main

// groupHasRunningMember is answered only on macOS, where EPERM may name a
// group of ended members; elsewhere EPERM stays an error.
func groupHasRunningMember(int) (running, known bool) { return false, false }
