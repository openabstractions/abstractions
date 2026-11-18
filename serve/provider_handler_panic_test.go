package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// A provider whose handler panics answers the call internal "handler
// failed", and the provider's records hold the service, method, panic value
// and stack the generated dispatcher wrote to standard error.
// The supervisor launches the fixture provider as a child and captures its
// output the way it captures every launched provider's.
func TestAProviderHandlerPanicReachesTheProviderLog(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	program := copyTestBinary(t, "oa-fixture-provider")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	pidDir := t.TempDir()
	p, err := openFixtureProviders(t, t.TempDir(), false, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	sink := crashTestStore(t)
	p.useOutputRecords(providerOutputRecorder(sink, func(err error) { t.Error(err) }))
	const name = "panics"
	f := providerFile{Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name, Transport: transportNative,
		Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
		Arguments: []string{providerFixtureArg, "chat-panic", providerEndpointToken, pidDir, self}}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.mu.Lock()
	p.supervisors[name] = s
	p.mu.Unlock()
	s.start()
	defer s.halt()
	if _, why := p.awaitReady(t.Context(), func() (*providerSupervisor, string) { return s, "" }); why != "" {
		t.Fatalf("the provider did not read ready: %q %+v", why, s.state())
	}
	address, err := os.ReadFile(filepath.Join(pidDir, "endpoint"))
	if err != nil {
		t.Fatal(err)
	}
	calls, endCalls := testWaitContext(t, t.Context())
	t.Cleanup(endCalls)
	transport := listen.FrameClient{Endpoint: string(address), MaxFrame: 8 << 20,
		Server: &listen.ServerExpectation{Principal: p.principal, Program: program}}.WithContext(calls)
	_, err = iwire.NewChatClient(transport).Start(iwire.Request{Model: "fixture-model",
		Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}}})
	var refusal *iwire.ServiceError
	if !errors.As(err, &refusal) || refusal.Code != iwire.ServiceErrorCodeInternal || refusal.Message != "handler failed" {
		t.Fatalf("Start of a panicking handler: %#v", err)
	}

	var log string
	deadline := time.Now().Add(10 * time.Second)
	for {
		var text strings.Builder
		for _, line := range (exitedProvider{program: program, sink: sink}).lines() {
			text.WriteString(line.Msg + "\n")
		}
		log = text.String()
		if strings.Contains(log, "fixtureChat.Start(") || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{" Start: handler panic: fixture chat start broke\n", "goroutine ", "runtime/debug.Stack()", "fixtureChat.Start("} {
		if !strings.Contains(log, want) {
			t.Fatalf("the provider's records lack %q:\n%s", want, log)
		}
	}
}
