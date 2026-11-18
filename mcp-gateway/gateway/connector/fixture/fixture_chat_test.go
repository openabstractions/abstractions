package fixture

import (
	"errors"
	"runtime"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/oatest"
	identity "github.com/openabstractions/abstraction-identity"
)

func TestGatewayFixtureAdvertisesServedChatV2(t *testing.T) {
	cfg := NewConfig("chat1715")
	cfg.JobRoot, cfg.Upstream = t.TempDir(), "http://127.0.0.1:1"
	host, err := oatest.Open(cfg)
	if host != nil {
		defer host.Stop(t)
	}
	if runtime.GOOS == "darwin" {
		if host != nil || !errors.Is(err, identity.ErrNotProven) {
			t.Fatalf("Darwin Unix fixture must refuse Program proof: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	machine := facade.NewUnverified(cfg.RuntimeEndpoint)
	ctx := t.Context()
	for _, scope := range []facade.Scope{facade.ScopeLocal, facade.ScopeRemote} {
		if _, err := machine.ResolveInferenceChatV2(ctx, facade.Requirements{Scope: scope}); err != nil {
			t.Fatalf("chat@2 scope %v: %v", scope, err)
		}
	}
}
