//go:build windows

package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

func TestWindowsInventoryKeepsAcceptedSourceWhenItsChildIsUnproved(t *testing.T) {
	s := inventoryChildFixture()
	for _, status := range []string{"absent", "ended", "unknown"} {
		t.Run(status, func(t *testing.T) {
			observations := 0
			var child *providerChildServer
			if status != "absent" {
				child = inventoryChildProcess(42, func() (bool, error) {
					observations++
					if status == "unknown" {
						return false, errors.New("fixture status unavailable")
					}
					return false, nil
				})
			}
			s.childServer.Store(child)
			sources := s.p.inventorySources(t.Context())
			if len(sources) != 1 || !slices.Equal(sources[0].Stores, []string{"fixture"}) {
				t.Fatalf("accepted source disappeared: %+v", sources)
			}
			source := sources[0]
			if source.Program != s.file.Declaration.Program {
				t.Fatal("inventory used a different program")
			}
			if _, err := source.Reader.Snapshot("", 1); !errors.Is(err, listen.ErrServerUntrusted) {
				t.Fatalf("unproved Snapshot = %v", err)
			}
			if _, err := source.Reader.Verify("fixture-target"); !errors.Is(err, listen.ErrServerUntrusted) {
				t.Fatalf("unproved Verify = %v", err)
			}
			if s.childServer.Load() != child {
				t.Fatal("a read changed the supervised child")
			}
			if child != nil && observations != 2 {
				t.Fatalf("child observations = %d, want one for each method", observations)
			}
		})
	}
}

func TestWindowsInventoryKeepsItsChildAcrossPages(t *testing.T) {
	s := inventoryChildFixture()
	var observeErr error
	original := inventoryChildProcess(42, func() (bool, error) {
		return observeErr == nil, observeErr
	})
	s.childServer.Store(original)
	handler := &inventoryChildFixtureHandler{}
	dispatcher := &content.InventorySourceDispatcher{Handler: handler}
	newClient := func(child *providerChildServer) *content.InventorySourceClient {
		return content.NewInventorySourceClient(childInventoryTransport{
			supervisor: s, child: child,
			exchange: func(frame []byte, _ func(int64) ([]byte, error)) ([]byte, error) {
				return dispatcher.ExchangeFrame(frame)
			},
		})
	}
	old := newClient(original)
	first, err := old.Snapshot("", 1)
	if err != nil || first.Outcome != content.SourcePageOutcomePage || first.Continuation != "fixture-next" || first.Complete {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	observeErr = errors.New("fixture status unavailable")
	if _, err := old.Snapshot(first.Continuation, 1); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("unproved continuation = %v", err)
	}
	if s.childServer.Load() != original || !slices.Equal(handler.calls, []string{"snapshot:"}) {
		t.Fatalf("unavailable status changed custody or reached the source: %v", handler.calls)
	}
	observeErr = nil
	fresh, err := newClient(original).Snapshot(first.Continuation, 1)
	if err != nil || !fresh.Complete || fresh.Continuation != "" {
		t.Fatalf("same child on a fresh call = %+v, %v", fresh, err)
	}
	successor := inventoryChildProcess(43, func() (bool, error) { return true, nil })
	s.childServer.Store(successor)
	if _, err := old.Snapshot(first.Continuation, 1); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("old continuation with a successor = %v", err)
	}
	if _, err := old.Verify("fixture-target"); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("old Verify with a successor = %v", err)
	}
	if verified, err := newClient(successor).Verify("fixture-target"); err != nil || verified.Outcome != content.SourcePageOutcomePage {
		t.Fatalf("fresh Verify = %+v, %v", verified, err)
	}
	want := []string{"snapshot:", "snapshot:fixture-next", "verify:fixture-target"}
	if !slices.Equal(handler.calls, want) {
		t.Fatalf("frames received = %v, want %v", handler.calls, want)
	}
}

func TestWindowsInventoryFencesReplyOnlyWhenItsOwnerChanged(t *testing.T) {
	for _, status := range []string{"child exited", "owner retired", "runtime closing"} {
		t.Run(status, func(t *testing.T) {
			s := inventoryChildFixture()
			observations := 0
			child := inventoryChildProcess(42, func() (bool, error) {
				observations++
				return true, nil
			})
			s.childServer.Store(child)
			dispatcher := &content.InventorySourceDispatcher{Handler: &inventoryChildFixtureHandler{}}
			client := content.NewInventorySourceClient(childInventoryTransport{
				supervisor: s, child: child,
				exchange: func(frame []byte, _ func(int64) ([]byte, error)) ([]byte, error) {
					reply, err := dispatcher.ExchangeFrame(frame)
					p := s.p
					p.mu.Lock()
					switch status {
					case "child exited":
						s.childServer.Store(nil)
					case "owner retired":
						p.beginRetirementLocked(s.file.Declaration.Name)
					case "runtime closing":
						p.closeDone = make(chan struct{})
					}
					p.mu.Unlock()
					return reply, err
				},
			})
			page, err := client.Verify("fixture-target")
			if status == "owner retired" {
				if !errors.Is(err, listen.ErrServerUntrusted) {
					t.Fatalf("retired owner returned a page: %v", err)
				}
			} else if err != nil || page.Outcome != content.SourcePageOutcomePage || !page.Complete {
				t.Fatalf("complete reply from current owner = %+v, %v", page, err)
			}
			if observations != 1 {
				t.Fatalf("child observations = %d, want one before the call", observations)
			}
			if _, err := client.Verify("fixture-target"); !errors.Is(err, listen.ErrServerUntrusted) {
				t.Fatalf("new read after %s = %v", status, err)
			}
		})
	}
}

func inventoryChildFixture() *providerSupervisor {
	const name = "fixture-inventory"
	p := &runtimeProviders{supervisors: make(map[string]*providerSupervisor), timing: defaultProviderTiming}
	s := &providerSupervisor{p: p, stop: make(chan struct{}), file: providerFile{Declaration: providerDeclaration{
		Name: name, Program: `C:\fixture\provider.exe`, Transport: transportNative,
		Activation: wire.ActivationOnDemand.String(), Contracts: []string{storageInventorySource},
	}}, readiness: wire.DeclarationReadinessReady, accepted: []string{"store:fixture"}}
	p.supervisors[name] = s
	return s
}

func inventoryChildProcess(pid int, alive func() (bool, error)) *providerChildServer {
	return &providerChildServer{process: identity.Process{PID: pid, StartTime: time.Unix(1, 0)}, alive: alive}
}

type inventoryChildFixtureHandler struct {
	fixtureInventory
	calls []string
}

func (h *inventoryChildFixtureHandler) Snapshot(continuation string, _ int64) (content.SourcePage, error) {
	h.calls = append(h.calls, "snapshot:"+continuation)
	page := inventoryChildFixturePage()
	if continuation == "" {
		page.Continuation, page.Complete = "fixture-next", false
	}
	return page, nil
}

func (h *inventoryChildFixtureHandler) Recheck(digest, target string) (content.SourcePage, error) {
	h.calls = append(h.calls, "recheck:"+digest)
	return inventoryChildFixturePage(), nil
}

func (h *inventoryChildFixtureHandler) Verify(target string) (content.SourcePage, error) {
	h.calls = append(h.calls, "verify:"+target)
	return inventoryChildFixturePage(), nil
}

func inventoryChildFixturePage() content.SourcePage {
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Complete: true, Cursor: "fixture",
		Stores: []content.Store{}, Manifests: []content.ManifestHolders{}, Objects: []content.ObjectHolders{},
		Dangling: []content.Dangling{}, Changes: []content.SourceChange{}}
}
