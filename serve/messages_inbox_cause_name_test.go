package main

import (
	"errors"
	"fmt"
	"testing"
)

// A refused inbox open logs which of the runtime's fixed inbox errors refused
// it, and only the type of any other cause.
func TestInboxOpenLogNamesTheRuntimesOwnCause(t *testing.T) {
	if got := nativeInboxCauseName(fmt.Errorf("open: %w", errNativeInboxSourceRetired)); got != errNativeInboxSourceRetired.Error() {
		t.Fatalf("named %q, want %q", got, errNativeInboxSourceRetired.Error())
	}
	if got := nativeInboxCauseName(errors.New("C:\\private\\path")); got != "*errors.errorString" {
		t.Fatalf("an unknown cause was named %q, want its type alone", got)
	}
}
