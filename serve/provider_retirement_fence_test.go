package main

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

type retirementChild struct {
	stops   atomic.Int32
	stopErr error
	exit    chan error
}

func (*retirementChild) PID() int { return 1 }

func (c *retirementChild) Stop() error {
	c.stops.Add(1)
	return c.stopErr
}

func (c *retirementChild) Wait() (int, error) { return 0, <-c.exit }

func heldRetiringProvider(t *testing.T) (*runtimeProviders, *providerSupervisor, *retirementChild, func(string) providerFile, func(error)) {
	t.Helper()
	p, err := openFixtureProviders(t, t.TempDir(), false, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file := providerFile{Version: providerFileVersion, Generation: "first", Source: declarationSourceProduct,
		Declaration: providerDeclaration{Name: "retirement-fixture", Program: program, Endpoint: "retirement-fixture",
			Transport: transportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
			Arguments: []string{providerEndpointToken}, Models: []string{"owner/retirement-fixture-model"}}}
	old := newFixtureProviderSupervisor(t, p, file)
	child := &retirementChild{exit: make(chan error, 1)}
	old.started, old.child = true, child
	p.supervisors[file.Declaration.Name], p.serving = old, true
	// Model the launched supervisor's wait using the real stop signal and
	// confirmed-child cleanup, without starting a process.
	go func() {
		<-old.stop
		stopErr := child.Stop()
		_, err := child.Wait()
		if err != nil {
			old.noteUnconfirmedChildExit("stop-unconfirmed", errors.Join(stopErr, err))
		}
		old.finishConfigChild(err == nil)
		close(old.done)
	}()
	var released bool
	release := func(err error) {
		if !released {
			released = true
			child.exit <- err
		}
	}
	t.Cleanup(func() {
		release(nil)
		_ = p.Close()
	})
	selectGeneration := func(generation string) providerFile {
		next := file
		next.Generation = generation
		p.productsMu.Lock()
		p.product, p.productHas = []providerFile{next}, true
		p.productsMu.Unlock()
		return next
	}
	return p, old, child, selectGeneration, release
}

func TestProviderSecondProjectionRetainsTheOriginalRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, old, child, selectGeneration, release := heldRetiringProvider(t)
		name := old.file.Declaration.Name
		selectGeneration("second")
		first := make(chan error, 1)
		go func() { first <- p.refreshProgramRegistrationsChecked() }()
		<-old.stop
		latest := selectGeneration("third")
		second := make(chan error, 1)
		go func() { second <- p.refreshProgramRegistrationsChecked() }()
		synctest.Wait()

		p.mu.Lock()
		retiring, successor := p.retiring[name], p.supervisors[name]
		p.mu.Unlock()
		if retiring != old {
			t.Fatal("a second projection lost the original retirement owner")
		}
		if successor != nil {
			successor.mu.Lock()
			started := successor.started
			successor.mu.Unlock()
			if started {
				t.Fatal("a successor started before the original child was confirmed gone")
			}
		}
		release(nil)
		if err := errors.Join(<-first, <-second); err != nil {
			t.Fatal(err)
		}
		successor = p.lookup(name)
		if successor == nil || successor.file.bindingID() != latest.bindingID() {
			t.Fatal("retirement did not leave the newest generation current")
		}
		successor.mu.Lock()
		started := successor.started
		successor.mu.Unlock()
		if !started || child.stops.Load() != 1 {
			t.Fatal("expected the newest supervisor to start after one stop of the old child")
		}
	})
}

func TestProviderUnconfirmedRetirementKeepsSuccessorFenced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, old, child, selectGeneration, release := heldRetiringProvider(t)
		name := old.file.Declaration.Name
		selectGeneration("second")
		release(errors.New("fixture could not confirm the owned tree's exit"))
		_ = p.refreshProgramRegistrationsChecked()
		p.mu.Lock()
		retiring := p.retiring[name]
		p.mu.Unlock()
		if retiring != old {
			t.Fatal("supervisor completion cleared the fence without confirmed child exit")
		}
		selectGeneration("third")
		_ = p.refreshProgramRegistrationsChecked()
		if successor := p.lookup(name); successor != nil {
			t.Fatal("an unconfirmed child admitted a subsequent successor")
		}
		old.mu.Lock()
		held := old.child
		old.mu.Unlock()
		if held != child || child.stops.Load() != 1 {
			t.Fatal("the unconfirmed retirement lost its child or requested another stop")
		}
	})
}

func TestProviderRetirementPublishesSuccessorOnlyAfterConfirmedExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, old, _, selectGeneration, release := heldRetiringProvider(t)
		next := selectGeneration("second")
		// The mediator is already listening for this binding. Its readiness
		// alone does not authorize offering a replacement while the old tree
		// is held. This is a passive check of the serving projection.
		endpoint := "successor-mediation-fixture"
		p.setMediated(map[string]mediatedProvider{next.bindingID(): {Endpoint: endpoint, Ready: true}})
		published := make(chan []string, 3)
		p.Watch(func() {
			var endpoints []string
			for _, candidate := range p.Candidates() {
				if candidate.Ready {
					endpoints = append(endpoints, candidate.Reference.Endpoint)
				}
			}
			published <- endpoints
		})
		done := make(chan error, 1)
		go func() { done <- p.refreshProgramRegistrationsChecked() }()
		<-old.stop
		if offered := <-published; len(offered) != 0 {
			t.Fatalf("retirement published an offered successor: %v", offered)
		}
		if hosts := p.nativeInferenceHosts(); len(hosts) != 0 {
			t.Fatalf("retirement offered the staged Router host: %v", hosts)
		}
		if desired := (&providerMediation{providers: p}).desired(); len(desired) != 0 {
			t.Fatalf("retirement admitted a new mediation listener: %v", desired)
		}
		release(nil)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select {
		case offered := <-published:
			if len(offered) != 1 || offered[0] != endpoint {
				t.Fatalf("confirmed exit published the wrong successor: %v", offered)
			}
		default:
			t.Fatal("confirmed exit did not publish the now-eligible successor")
		}
		if hosts := p.nativeInferenceHosts(); len(hosts) != 1 || hosts[0].BindingID != next.bindingID() {
			t.Fatalf("confirmed exit did not offer the exact Router binding: %v", hosts)
		}
	})
}

func TestProviderCloseReportsUnconfirmedTreeToJoinedCallers(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		name := "unconfirmed"
		if confirmed {
			name = "confirmed despite a stop error"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, old, child, _, release := heldRetiringProvider(t)
				provider := old.file.Declaration.Name
				groupErr := errors.New("fixture grouped review close failure")
				p.stopProgramReview = func() error { return groupErr }
				stopErr := errors.New("fixture stop failure")
				child.stopErr = stopErr
				p.mu.Lock()
				p.beginRetirementLocked(provider)
				p.mu.Unlock()

				first, joined := make(chan error, 1), make(chan error, 1)
				go func() { first <- p.Close() }()
				<-old.stop
				go func() { joined <- p.Close() }()
				synctest.Wait()
				if len(first) != 0 || len(joined) != 0 {
					t.Fatal("Close reported completion while the original child was still held")
				}
				if p.lookup(provider) != nil {
					t.Fatal("Close admitted the retiring child")
				}

				var waitErr error
				if !confirmed {
					waitErr = errors.New("fixture tree exit was not confirmed")
				}
				release(waitErr)
				result, other := <-first, <-joined
				if result != other || result != p.Close() || !errors.Is(result, groupErr) {
					t.Fatal("Close callers did not share the grouped shutdown result", result, other)
				}
				if confirmed {
					if result != groupErr {
						t.Fatal("confirmed exit changed the existing grouped error", result)
					}
				} else if !errors.Is(result, stopErr) || !errors.Is(result, waitErr) ||
					!strings.Contains(result.Error(), provider+": stop-unconfirmed") {
					t.Fatal("Close lost the actual unconfirmed disposition", result)
				}
				if child.stops.Load() != 1 {
					t.Fatal("joined Close called Stop more than once")
				}
			})
		})
	}
}
