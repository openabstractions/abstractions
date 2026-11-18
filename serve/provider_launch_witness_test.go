package main

import (
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// Any engine package's unsigned provider gets the start evidence a saved
// Keep's image produces; the evidence names no engine.
func TestSavedProviderStartIsObservedForAnyPackage(t *testing.T) {
	s := &providerSupervisor{}
	s.file.Declaration.Name = "my-engine"
	proof := heldProviderImage{saved: savedProviderLaunch{source: applicationV3Source{
		Proof: identity.ProofUnsigned, ImageSHA256: "ab", Program: `c:\engines\mine\mine-provider.exe`}}}
	if !s.observeSavedProviderStart(proof) {
		t.Fatal("an unsigned package provider's saved start is not observed")
	}
	proof.saved.source.MachineCore = true
	if s.observeSavedProviderStart(proof) {
		t.Fatal("a core program's start is observed")
	}
}
