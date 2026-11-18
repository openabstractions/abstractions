package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func TestLinuxRegisteredLocalHostRefusesOverNativeSession(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	directory, transport := startNativeKeptLocalHostFixture(t, ctx, mustProviderEndpoint(t, "linux-local-host"))
	session, err := transport.OpenSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := applications.NewApplicationsClient(localHostFixtureExchange(func(frame []byte) ([]byte, error) {
		return session.ExchangeFrameContext(ctx, frame)
	}))
	out, err := client.DeclareLocalHost(applications.LocalHostDeclaration{Base: "http://127.0.0.1:12345", Profiles: []string{"image"}})
	if err != nil || out.Outcome != applications.OutcomeForbidden || out.Reason != "Local inference servers on Linux can't be checked yet." {
		t.Fatalf("native declaration: %+v %v", out, err)
	}
	if files := directory.localEngineHosts.files(); len(files) != 0 {
		t.Fatalf("a refused declaration entered the engine directory: %+v", files)
	}
}
