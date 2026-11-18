//go:build windows

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// TestDeclaredBoxNamesItsOwnProgram (ruling 2026-12-04 A5-HOSTS): a box
// declaration without host has no program and answers no_box_program; a
// signed program pinned in box.host under the account's local application
// data is held with its own signer; another signer is refused.
func TestDeclaredBoxNamesItsOwnProgram(t *testing.T) {
	for _, declaration := range []*registrationwire.BoxDeclaration{nil, {Widenings: []registrationwire.BoxWidening{{Kind: "write-attributes", Reason: "The host writes module attributes"}}}} {
		if held, _, err := holdDeclaredBoxHost(t.Context(), declaration); !errors.Is(err, errNoBoxProgram) || held != nil {
			t.Fatalf("a box without host answered %v", err)
		}
	}
	if errNoBoxProgram.Error() != "This app declares no program for its box." {
		t.Fatalf("the Panel's sentence is %q", errNoBoxProgram)
	}

	program, code, key := signedRuntimeImageFixture(t)
	local := filepath.Dir(program)
	host := &registrationwire.AgentHost{Program: filepath.Base(program), Signer: key}
	held, source, err := holdDeclaredBoxHostUnder(t.Context(), host, local)
	if err != nil {
		t.Fatalf("the pinned signed box program was refused: %v", err)
	}
	defer held.Close()
	if !identity.SameSubjectProgram(held.program, program) || source.Code != code || !source.signed() {
		t.Fatalf("the held box program %q, source %+v", held.program, source)
	}

	wrong := "authenticode-dn-sha256:" + strings.Repeat("0", 64)
	if wrong == key {
		wrong = "authenticode-dn-sha256:" + strings.Repeat("1", 64)
	}
	if got, _, err := holdDeclaredBoxHostUnder(t.Context(), &registrationwire.AgentHost{Program: host.Program, Signer: wrong}, local); err == nil || got != nil {
		t.Fatal("a box program with another signer was held")
	}
	if got, _, err := holdDeclaredBoxHostUnder(t.Context(), host, "relative"); err == nil || got != nil {
		t.Fatal("a relative local data folder was accepted")
	}
}
