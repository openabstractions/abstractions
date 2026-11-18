package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestBoxOwnRequiresExactNativeScope(t *testing.T) {
	ownProven := boxOwnProven("example-box-app")
	subject := wire.Subject{Account: "account", Program: "box:example-box-app/0123456789abcdef"}
	native := context.WithValue(t.Context(), boxRetainScopeKey{}, subject)
	if !ownProven(native, subject) {
		t.Fatal("the exact marked native box subject did not match")
	}
	if ownProven(t.Context(), subject) {
		t.Fatal("a submitted subject supplied native proof by itself")
	}
	for _, other := range []wire.Subject{
		{Account: subject.Account, Program: "box:example-box-app/fedcba9876543210"},
		{Account: subject.Account, Program: "box:another/0123456789abcdef"},
		{Account: "different", Program: subject.Program},
	} {
		if ownProven(native, other) {
			t.Fatalf("native proof for %v covered %v", subject, other)
		}
	}
	for _, broad := range []wire.Subject{
		{Account: subject.Account, Program: "box:example-box-app"},
		{Program: subject.Program},
	} {
		if ownProven(context.WithValue(t.Context(), boxRetainScopeKey{}, broad), broad) {
			t.Fatalf("the compiled check took a broad or unowned caller %v", broad)
		}
	}
}
