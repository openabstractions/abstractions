package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

func TestModelsOffersReadsTheVerifiedRouterUnderCurrentRights(t *testing.T) {
	native, err := router.NewNative("modelhost", "unused-native-fixture", listen.ServerExpectation{},
		[]string{"chat:qwen3.6-demo", "chat:fixture-unplaced", "image:flux2-klein-4b"},
		[]string{router.ProfileChat, router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	routes := router.New(native)
	if err := routes.SurveyContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var deny atomic.Bool
	var calls atomic.Int32
	options, _, _ := memoryRuntime(t, t.Context(), func(o *host.Options) {
		o.Router, o.RouterEndpoint = routes, o.ConfigEndpoint+"-router"
		o.RouterPolicy = func(_ context.Context, peer *identity.Peer, action, resource string) error {
			calls.Add(1)
			if peer == nil || action != routerservice.ActionInventory || resource != routerservice.ResourceInventory || deny.Load() {
				return errors.New("inventory read refused")
			}
			return nil
		}
	})
	program := testProgram(t)
	run := func(endpoint, expectedProgram string) ([]byte, error) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		args := []string{"offers", "--profile", "chat", "--json", "--timeout", "15s"}
		if endpoint != "" {
			args = append(args, "--endpoint", endpoint)
		}
		if expectedProgram != "" {
			args = append(args, "--runtime-program", expectedProgram)
		}
		err := modelsCommand(withRuntimeProgram(t, args), &out, &diagnostics)
		return out.Bytes(), err
	}
	t.Setenv(runtimeEndpointVar, unreachableEndpoint(t))
	out, err := run(options.Endpoint, program)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot routerwire.OfferSnapshot
	if err := json.Unmarshal(out, &snapshot); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, offer := range snapshot.Offers {
		names = append(names, offer.Names...)
	}
	slices.Sort(names)
	if snapshot.Outcome != routerwire.OfferOutcomeOffered || !slices.Equal(names, []string{"fixture-unplaced", "qwen3.6-demo"}) {
		t.Fatalf("chat offers %+v", snapshot)
	}
	priorCalls := calls.Load()
	if out, err := run(options.Endpoint, filepath.Join(t.TempDir(), "wrong-runtime.exe")); err == nil || len(out) != 0 || calls.Load() != priorCalls {
		t.Fatalf("wrong runtime reached the router: %s, %v, calls %d", out, err, calls.Load()-priorCalls)
	}
	t.Setenv(runtimeEndpointVar, options.Endpoint)
	for _, endpoint := range []string{options.Endpoint, ""} {
		out, err := run(endpoint, "")
		var usage *oasetup.ExitError
		if !errors.As(err, &usage) || usage.Code != oasetup.ExitUsage || len(out) != 0 || calls.Load() != priorCalls {
			t.Fatalf("named runtime without proof: %s, %v, calls %d", out, err, calls.Load()-priorCalls)
		}
	}
	if out, err := run("", program); err != nil || len(out) == 0 || calls.Load() <= priorCalls {
		t.Fatalf("named runtime from the environment with proof: %s, %v, calls %d", out, err, calls.Load()-priorCalls)
	}
	priorCalls = calls.Load()
	deny.Store(true)
	out, err = run("", program)
	var refused *oasetup.ExitError
	if !errors.As(err, &refused) || refused.Code != oasetup.ExitRefusedCall || len(out) != 0 || calls.Load() <= priorCalls {
		t.Fatalf("refused inventory: %s, %v, calls %d", out, err, calls.Load()-priorCalls)
	}
}
