package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestAttachedInventoryWaitPushUsesVerifiedSession(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skip(err)
	}
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		parked bool
	}{{"parked", true}, {"legacy", false}} {
		t.Run(test.name, func(t *testing.T) {
			// A producer's lifetime has no caller deadline. Use a
			// separately bounded context for the fixture's coordination.
			lifetime, cancelLifetime := context.WithCancel(t.Context())
			defer cancelLifetime()
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			endpoint := shortMediationEndpoint(t)
			local, err := listen.ListenFramed(endpoint, listen.Program)
			if err != nil {
				t.Fatal(err)
			}
			options := listen.SessionOptions{Capabilities: listen.CapabilityTimeout, MaxSessions: 1}
			var listener listen.Listener
			if test.parked {
				listener = listen.SessionsWithParkedWait(local, options)
			} else {
				listener = listen.Sessions(local, options)
			}
			t.Cleanup(func() { _ = listener.Close() })
			observed := make(chan inventoryWaitReceipt, 2)
			go func() {
				for range 2 {
					observed <- receiveInventoryWaitFixture(ctx, lifetime, listener, test.parked)
				}
			}()
			supervisor := &providerSupervisor{
				p: &runtimeProviders{principal: principal, timing: defaultProviderTiming}, endpoint: endpoint,
				file: providerFile{Declaration: providerDeclaration{Program: identity.CanonicalProgramPath(image), Transport: transportNative}},
			}
			session, err := supervisor.localFrameClient(supervisor.p.timing.inventoryBudget).OpenSession(lifetime)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			client := inventorySessionClient(lifetime, session)
			var kept <-chan struct{}
			for _, cursor := range []string{"cursor:1", "cursor:2"} {
				page, err := client.Observe(cursor, 1, int64(watch.MaxWait/time.Millisecond))
				if err != nil || page.Outcome != content.SourcePageOutcomePage || len(page.Changes) != 1 || page.Changes[0].Target != cursor {
					t.Fatalf("generated Observe on the kept connection: %+v %v", page, err)
				}
				got := awaitPublicationTest(t, ctx, observed, "the native wait receipt")
				if got.err != nil || got.parked != test.parked {
					t.Fatalf("hello and actual dispatch disagreed: %+v", got)
				}
				if got.session == nil || kept != nil && kept != got.session {
					t.Fatal("the generated Observe left its verified physical session")
				}
				kept = got.session
			}
		})
	}
}

type inventoryWaitReceipt struct {
	parked  bool
	session <-chan struct{}
	err     error
}

type inventoryWaitHandler struct{ content.InventorySource }

func (inventoryWaitHandler) Observe(cursor string, maxChanges, waitMs int64) (content.SourcePage, error) {
	if maxChanges != 1 || waitMs != int64(watch.MaxWait/time.Millisecond) {
		return content.SourcePage{}, errors.New("unexpected Observe bounds")
	}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Cursor: cursor + "-next", Complete: true,
		Changes: []content.SourceChange{{Kind: content.SourceChangeKindAdded, Target: cursor, Sequence: 1}}}, nil
}

func receiveInventoryWaitFixture(ctx, lifetime context.Context, listener listen.Listener, allowParked bool) inventoryWaitReceipt {
	var receipt inventoryWaitReceipt
	conn, err := listener.Accept()
	if err != nil {
		return inventoryWaitReceipt{err: err}
	}
	defer conn.Close()
	call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 8<<20)
	if err != nil {
		return inventoryWaitReceipt{err: err}
	}
	defer call.Close()
	receipt.session = call.SessionDone()
	handler := inventoryWaitHandler{}
	dispatcher := content.InventorySourceDispatcher{Handler: handler}
	if allowParked {
		dispatcher.ParkedObserve = func(_ context.Context, timeoutMs *int64) (content.InventorySource, error) {
			if timeoutMs != nil {
				return nil, errors.New("the open-ended inventory wait carried a wire budget")
			}
			if _, err := call.AdmitParkedWait(lifetime, timeoutMs, watch.MaxWait); err != nil {
				return nil, err
			}
			receipt.parked = true
			return handler, nil
		}
	}
	reply, err := dispatcher.ExchangeFrameContext(ctx, call.Frame)
	if err == nil {
		err = call.Reply(reply)
	}
	receipt.err = err
	return receipt
}
