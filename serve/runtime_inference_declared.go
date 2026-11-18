package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/openabstractions/abstraction-identity/listen"
	"log/slog"
	"os"
	"path/filepath"

	"runtime"
	"slices"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelobserver"
	router "github.com/openabstractions/abstraction-router/go"
)

// defaultDeclarationEnv reads the product declaration probes' real evidence:
// this account's environment, home directory and product records. declarationEnv
// starts bound to it, and the package-wide test stub
// (runtime_inference_declared_test.go's init) rebinds declarationEnv to a
// fixture for this test binary's whole run, so no test reads a real product
// record by accident. isolatedRuntime's ProductHosts option rebinds it back
// to defaultDeclarationEnv for one runtime, where a test wants the composition
// a person's `openabstractions serve runtime --isolated` gets.
func defaultDeclarationEnv(report func(error)) router.ProbeEnv {
	//unchecked: a failure just leaves Home empty, which the probe treats as no home known
	home, _ := os.UserHomeDir()
	return router.ProbeEnv{GOOS: runtime.GOOS, Home: home, AppData: os.Getenv("APPDATA"), Getenv: os.Getenv, ReadFile: os.ReadFile,
		Stat: func(path string) bool { _, err := os.Stat(path); return err == nil },
		Log: func(product, reason string) {
			if report != nil {
				report(fmt.Errorf("inference: %s declaration unused, default kept: %s", product, reason))
			}
		}}
}

// declarationEnv is what the product declaration probes read. See
// defaultDeclarationEnv.
var declarationEnv = defaultDeclarationEnv

// Private runtime authority comes from its guarded state. Missing private
// configuration contributes no implicit account products. Explicit hosts,
// registrations and the selected carrier's packaged declarations still load.
func openRuntimeProviders(options runtimeFlags, state string, config inferenceHosts, report func(error)) (*runtimeProviders, error) {
	loadHostKinds()
	declared := config.usesDeclarations()
	if options.privateState && config.Declared == nil {
		declared = false
	}
	endpointFor := providerEndpointPath
	if options.endpointFor != nil {
		endpointFor = func(name string) (string, error) {
			return providerEndpointPathFor(name, options.bootstrapEndpoint)
		}
	}
	if options.xpc {
		// Providers hand their anonymous XPC endpoints to this runtime's
		// Mach service (macOS ruling A4, ruling 2026-12-06), which proves
		// programs. Each launch draws its own handoff id.
		runtimeEndpoint, err := options.defaultEndpoint("runtime-v1")
		if err != nil {
			return nil, err
		}
		// Each provider's callers hold one stable handoff endpoint; every
		// launch draws its own id behind it (listen.DrawHandoff).
		return openProvidersLimited(state, declared, report, func(string) (string, error) {
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				return "", err
			}
			return listen.HandoffEndpoint(runtimeEndpoint, hex.EncodeToString(id[:]))
		}, options.engineCheck, runtimeEndpoint)
	}
	return openProvidersWith(state, declared, report, endpointFor, options.engineCheck)
}

// declaredLocalHosts is the local hosts the products on this machine declare,
// used when hosts.json names no local list. The caller's ctx bounds the
// survey. A candidate at one of this runtime's own windows (own) is left
// out: the runtime answers there, and asking itself would wait on its own
// survey.
func declaredLocalHosts(ctx context.Context, report func(error), snapshot func() ([]router.HostState, time.Time), own func(string) bool) ([]modelobserver.Reading, time.Time) {
	candidates := router.Declared(declarationEnv(report))
	if own != nil {
		candidates = slices.DeleteFunc(candidates, func(h *router.Host) bool { return h != nil && own(h.Base) })
	}
	return liveProductHosts(ctx, candidates, snapshot)
}

// Every product candidate uses the same kit observer for present program and
// responding-server evidence before catalogue promotion.
func liveProductHosts(ctx context.Context, candidates []*router.Host, snapshot func() ([]router.HostState, time.Time)) ([]modelobserver.Reading, time.Time) {
	return modelobserver.Observe(ctx, candidates, snapshot, productDeclarationAge)
}

// hostKindsPath is the host-kinds.json installed beside this runtime.
var hostKindsPath = func() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(self), router.HostKindsFile)
}

// loadHostKinds reads the installed host kinds at start. A missing or bad
// catalogue writes one line and leaves no declared host routed.
func loadHostKinds() {
	if err := router.LoadHostKinds(hostKindsPath()); err != nil {
		slog.Warn("inference: no host kinds; declared local hosts get no route", "error", err.Error())
	}
}
