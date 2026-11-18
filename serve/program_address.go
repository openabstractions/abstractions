package main

import identity "github.com/openabstractions/abstraction-identity"

// heldAddress is the subject identity.ProgramAddress names for the program
// file at program, with the code identity the caller verified through its
// hold; "" when it names none.
func heldAddress(program string, code identity.Code, proof identity.Proof) string {
	address, ok := identity.ProgramAddress(identity.FactsOfHeldFile(nil, program, code, proof))
	if !ok {
		return ""
	}
	return address
}

// heldPublisherAddress is heldAddress when the address is a publisher
// subject, and "" otherwise.
func heldPublisherAddress(program string, code identity.Code, proof identity.Proof) string {
	if address := heldAddress(program, code, proof); identity.IsPublisherSubject(address) {
		return address
	}
	return ""
}
