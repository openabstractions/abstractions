package agentconn

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// TestAgentRuntimeRecoveryStartsAnAbsentInstalledRuntime runs the agent
// connection's runtime follower against a selected installation whose
// runtime endpoint is absent. The follower starts that installation once.
func TestAgentRuntimeRecoveryStartsAnAbsentInstalledRuntime(t *testing.T) {
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	selection := bootstrap.Selection{
		Endpoint: `\\.\pipe\oa-absent-agent-runtime-` + strings.ReplaceAll(t.Name(), "/", "-"),
		Server:   listen.ServerExpectation{Principal: who, Program: filepath.Join(t.TempDir(), "openabstractions.exe")},
	}
	started := make(chan bootstrap.Selection, 1)
	restoreSelect, restoreActivate := agentRuntimeSelect, agentRuntimeActivate
	t.Cleanup(func() { agentRuntimeSelect, agentRuntimeActivate = restoreSelect, restoreActivate })
	agentRuntimeSelect = func(context.Context) (bootstrap.Selection, error) { return selection, nil }
	agentRuntimeActivate = func(ctx context.Context, chosen bootstrap.Selection) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("activation has no budget")
		}
		started <- chosen
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), testBound(t))
	defer cancel()
	changes := startAgentRuntimeChanges(ctx, nil)
	select {
	case chosen := <-started:
		if chosen.Endpoint != selection.Endpoint {
			t.Fatalf("started %q; want %q", chosen.Endpoint, selection.Endpoint)
		}
	case <-ctx.Done():
		t.Fatal("the follower did not start the absent installed runtime")
	}
	cancel()
	<-changes.done
}

// TestAgentRuntimeRecoveryLeavesAnEnvironmentEndpointAlone checks that an
// absent endpoint ABSTRACTION_RUNTIME_ENDPOINT names starts no installed
// runtime.
func TestAgentRuntimeRecoveryLeavesAnEnvironmentEndpointAlone(t *testing.T) {
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	selection := bootstrap.Selection{
		Endpoint:                `\\.\pipe\oa-absent-environment-runtime-` + strings.ReplaceAll(t.Name(), "/", "-"),
		EndpointFromEnvironment: true,
		Server:                  listen.ServerExpectation{Principal: who, Program: filepath.Join(t.TempDir(), "openabstractions.exe")},
	}
	restoreSelect, restoreActivate := agentRuntimeSelect, agentRuntimeActivate
	t.Cleanup(func() { agentRuntimeSelect, agentRuntimeActivate = restoreSelect, restoreActivate })
	agentRuntimeSelect = func(context.Context) (bootstrap.Selection, error) { return selection, nil }
	agentRuntimeActivate = func(context.Context, bootstrap.Selection) error {
		t.Error("an endpoint the environment names started the installed runtime")
		return nil
	}
	(&agentRuntimeChanges{selectRuntime: agentRuntimeSelect}).startAbsent(t.Context(), selection)
}
