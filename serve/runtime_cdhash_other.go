//go:build !darwin

package main

// runtimeOwnCDHash is "" where code carries no cdhash.
func runtimeOwnCDHash(func(error)) string { return "" }
