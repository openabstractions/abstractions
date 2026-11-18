package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go/client"
)

// The default scope is any (rulings 2026-11-24 generated-only-2, 1). Against a
// runtime started as the gateway's completion fixture starts it, with an
// InferenceRemoteEndpoint, ResolveInferenceChatV2 with the hosted-allowed
// guarantee and no scope binds the remote candidate, and local-only the local one.
func TestResolveInferenceChatV2HostedAllowedBindsTheRemoteCandidate(t *testing.T) {
	oa, f := startCompletionFixture(t, true, "")
	ctx, cancel := context.WithTimeout(context.Background(), testBound(t))
	defer cancel()
	for guarantee, endpoint := range map[string]string{
		"abstraction.inference/hosted-allowed@1": f.endpoints[1],
		"abstraction.inference/local-only@1":     f.endpoints[0],
	} {
		chat, err := oa.machine.ResolveInferenceChatV2(ctx, facade.Requirements{Guarantees: []string{guarantee}})
		if err != nil {
			t.Fatal(guarantee, err)
		}
		if got := fmt.Sprintf("%+v", chat); !strings.Contains(got, "Endpoint:"+endpoint+" ") {
			t.Fatalf("%s bound %s, want %s", guarantee, got, endpoint)
		}
	}
}
