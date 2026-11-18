//go:build !windows

package main

// networkChangeNotice arms nothing: only Windows reads revocation in the
// background.
func networkChangeNotice(func()) (func(), error) { return func() {}, nil }
