package main

import (
	"context"
	"errors"
	"testing"

	configservice "github.com/openabstractions/abstraction-config/go/service"
)

func TestProviderConfigReadUnreachableRegistryIsUnavailable(t *testing.T) {
	d := registration1459Directory(t, t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := d.providerConfigCandidates(ctx, "modelhostd.exe", "model_context")
	if !errors.Is(err, configservice.ErrKeyReadPolicyUnavailable) || errors.Is(err, configservice.ErrKeyNotDesignated) {
		t.Fatalf("an unreachable registry answered %v, want unavailable", err)
	}
	d.programConfigKeyKnown = func(string) bool { return true }
	if _, err := d.providerConfigCandidates(t.Context(), "modelhostd.exe", "model_context"); !errors.Is(err, configservice.ErrKeyNotDesignated) {
		t.Fatalf("no registration naming the key answered %v, want the undesignated refusal", err)
	}
}
