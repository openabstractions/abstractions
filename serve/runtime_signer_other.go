//go:build !darwin

package main

// runtimeOwnSigner is the zero codeSigner where the runtime's own code
// signature carries no Team ID.
func runtimeOwnSigner(func(error)) codeSigner { return codeSigner{} }
