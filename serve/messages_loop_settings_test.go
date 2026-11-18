package main

import (
	"errors"
	"os"
	"testing"
)

func TestMessageLoopSettingsKeepExactPairOverridesAndRejectStaleEdits(t *testing.T) {
	s := &messageStore{dir: t.TempDir()}
	ctx := t.Context()
	first := messageDigest("first exact program pair")
	other := messageDigest("another exact program pair")
	allow := func() error { return nil }
	limit := func(pair string, want int) {
		t.Helper()
		got, err := s.configuredMessageLoopLimit(ctx, pair)
		if got != want || err != nil {
			t.Fatalf("reply limit for %s = %d, %v; want %d", pair, got, err, want)
		}
	}
	revision := func() string {
		t.Helper()
		_, revision, err := s.readMessageLoopSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	limit(first, 24)
	base := revision()
	if err := s.replaceMessageLoopSetting(ctx, base, first, new(int), allow); err != nil {
		t.Fatal(err)
	}
	limit(first, 0)
	limit(other, 24)
	replies := 6
	if err := s.replaceMessageLoopSetting(ctx, base, "", &replies, allow); !errors.Is(err, errMessageLoopSettingsChanged) {
		t.Fatalf("stale setting = %v", err)
	}
	if err := s.replaceMessageLoopSetting(ctx, revision(), "", &replies, allow); err != nil {
		t.Fatal(err)
	}
	limit(first, 0)
	limit(other, 6)
	if err := s.replaceMessageLoopSetting(ctx, revision(), first, nil, allow); err != nil {
		t.Fatal(err)
	}
	limit(first, 6)
	if err := s.replaceMessageLoopSetting(ctx, revision(), "unproved locator", &replies, allow); !errors.Is(err, errMessageLoopSettingsInvalid) {
		t.Fatalf("invalid pair key = %v", err)
	}
	invalid := 7
	if err := s.replaceMessageLoopSetting(ctx, revision(), "", &invalid, allow); !errors.Is(err, errMessageLoopSettingsInvalid) {
		t.Fatalf("invalid reply limit = %v", err)
	}
	limit(other, 6)
	raw, err := os.ReadFile(s.messageLoopSettingsPath())
	if err != nil || string(raw) != `{"messages_loop_replies":6}` {
		t.Fatalf("stored settings = %s, %v", raw, err)
	}
	broken := []byte(`{"messages_loop_replies":7}`)
	if err := os.WriteFile(s.messageLoopSettingsPath(), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	limit(first, messageLoopDefault)
	if quarantined, err := os.ReadFile(s.messageLoopSettingsPath() + ".invalid"); err != nil || string(quarantined) != string(broken) {
		t.Fatalf("quarantined settings = %q, %v", quarantined, err)
	}
	denied := errors.New("operator admission ended")
	if err := s.replaceMessageLoopSetting(ctx, revision(), "", new(int), func() error { return denied }); !errors.Is(err, denied) {
		t.Fatal("edit applied after operator admission ended", err)
	}
	limit(first, messageLoopDefault)
	if err := s.replaceMessageLoopSetting(ctx, revision(), "", new(int), allow); err != nil {
		t.Fatal("Panel could not save valid settings after repair", err)
	}
	limit(first, 0)
	if err := os.WriteFile(s.messageLoopSettingsPath(), []byte("{another bad record"), 0o600); err != nil {
		t.Fatal(err)
	}
	limit(first, messageLoopDefault)
	if quarantined, err := os.ReadFile(s.messageLoopSettingsPath() + ".invalid"); err != nil || string(quarantined) != string(broken) {
		t.Fatalf("a later repair overwrote the original quarantine: %q, %v", quarantined, err)
	}
}
