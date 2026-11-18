package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestOpenCodeBoxOwnRequiresExactNativeScope(t *testing.T) {
	openCodeBoxOwnProven := boxOwnProven("opencode")
	subject := wire.Subject{Account: "account", Program: "box:opencode/0123456789abcdef"}
	native := context.WithValue(t.Context(), boxRetainScopeKey{}, subject)
	if !openCodeBoxOwnProven(native, subject) {
		t.Fatal("the exact marked native box subject did not match")
	}
	if openCodeBoxOwnProven(t.Context(), subject) {
		t.Fatal("a submitted subject supplied native proof by itself")
	}
	for _, other := range []wire.Subject{
		{Account: subject.Account, Program: "box:opencode/fedcba9876543210"},
		{Account: subject.Account, Program: "box:another/0123456789abcdef"},
		{Account: "different", Program: subject.Program},
	} {
		if openCodeBoxOwnProven(native, other) {
			t.Fatalf("native proof for %v covered %v", subject, other)
		}
	}
	for _, broad := range []wire.Subject{
		{Account: subject.Account, Program: "box:opencode"},
		{Program: subject.Program},
	} {
		if openCodeBoxOwnProven(context.WithValue(t.Context(), boxRetainScopeKey{}, broad), broad) {
			t.Fatalf("the compiled check took a broad or unowned caller %v", broad)
		}
	}
}
