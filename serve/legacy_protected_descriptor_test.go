package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A stored applications@2 descriptor of one of our names whose image is not
// trusted binds nothing: the program gets neither the name nor its full
// tools.
func TestStoredLegacyDescriptorOfProtectedNameBindsNothingUntrusted(t *testing.T) {
	self := testProgram(t)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "oa-claude-integration.exe")
	if err := os.WriteFile(program, append(data, "untrusted"...), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &applicationDirectory{
		descriptors: map[string]wire.ApplicationDescriptor{"oa-claude-integration": {Name: "oa-claude-integration", Program: program, Title: "Claude"}},
		imageTrust: func(context.Context, string, *oasetup.HeldApplicationManifest) error {
			return errors.Join(oasetup.ErrImageUntrusted, errors.New("no vouch"))
		},
	}
	if name, err := d.applicationNameForProgram(t.Context(), program, false); name != "" || err != nil {
		t.Fatalf("an untrusted image bound the stored protected name %q (%v)", name, err)
	}
	d.imageTrust = func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }
	d.descriptors["acme-notes"] = wire.ApplicationDescriptor{Name: "acme-notes", Program: program + ".other"}
	if name, err := d.applicationNameForProgram(t.Context(), program+".other", false); name != "acme-notes" || err != nil {
		t.Fatalf("an ordinary stored descriptor stopped binding: %q (%v)", name, err)
	}
}

// The lookup of a stored protected name reads the image's trust on its
// caller's time. A trust check that is still reading when the caller's
// context ends answers unavailable, never "no name", in the lookup and in the
// title lookups built on it; the next read with time answers the name.
func TestStoredProtectedNameLookupEndsWithItsCaller(t *testing.T) {
	program := filepath.Join(t.TempDir(), "oa-claude-integration.exe")
	reading := make(chan struct{}, 1)
	d := &applicationDirectory{
		descriptors: map[string]wire.ApplicationDescriptor{"oa-claude-integration": {Name: "oa-claude-integration", Program: program, Title: "Claude"}},
		imageTrust: func(ctx context.Context, _ string, _ *oasetup.HeldApplicationManifest) error {
			select {
			case reading <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-reading
		cancel()
	}()
	if name, err := d.applicationNameForProgram(ctx, program, false); name != "" || !errors.Is(err, errApplicationNameUnavailable) {
		t.Fatalf("a lookup whose caller ended answered %q (%v), want unavailable", name, err)
	}
	if title, err := d.applicationTitleForProgram(ctx, program); title != "" || !errors.Is(err, errApplicationNameUnavailable) {
		t.Fatalf("a title lookup whose caller ended answered %q (%v), want unavailable", title, err)
	}
	if title, err := d.applicationDisplayTitleForProgram(ctx, program); title != "" || !errors.Is(err, errApplicationNameUnavailable) {
		t.Fatalf("a display title lookup whose caller ended answered %q (%v), want unavailable", title, err)
	}
	d.imageTrust = func(context.Context, string, *oasetup.HeldApplicationManifest) error { return nil }
	if name, err := d.applicationNameForProgram(t.Context(), program, false); name != "oa-claude-integration" || err != nil {
		t.Fatalf("a lookup with time answered %q (%v)", name, err)
	}
}
