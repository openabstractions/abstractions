package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// An on-demand live-models provider with no kept reading wants one start to
// be read; once a reading is kept, a new runtime reads it from the store and
// serves it with no start.
func TestLiveReadingSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), liveReadingsFile)
	p := &runtimeProviders{liveReadings: &liveReadings{path: path, report: func(err error) { t.Log(err) }}}
	file := providerFile{Declaration: providerDeclaration{Name: "comfyui-image", Program: `C:\p\oa-comfyui-image-provider.exe`,
		Activation: wire.ActivationOnDemand.String(), Contracts: []string{modelsContract}}}
	s := &providerSupervisor{p: p, file: file}
	if !s.wantsFirstReading() {
		t.Fatal("no first reading wanted before any reading")
	}
	reading := []router.ServedModel{{Modality: router.ProfileImage, Model: "sd15"}}
	p.liveReadings.keep(s.readingKey(), reading)
	restarted := &runtimeProviders{liveReadings: &liveReadings{path: path}}
	s = &providerSupervisor{p: restarted, file: file}
	if s.wantsFirstReading() {
		t.Fatal("a kept reading still wants a start")
	}
	h, err := router.NewNative(file.Declaration.Name, "pipe", listen.ServerExpectation{}, nil, []string{router.ProfileImage},
		router.WithLiveModels(readLiveModels), router.WithSurveyReady(func() bool { return false }), restarted.lastReadingOption(s))
	if err != nil {
		t.Fatal(err)
	}
	if !h.ServesModel(router.ProfileImage, "sd15") {
		t.Fatal("the kept reading is not routable after a restart")
	}
	if last, ok := restarted.liveReadings.last(s.readingKey()); !ok || !slices.Equal(last, reading) {
		t.Fatal("kept reading", last, ok)
	}
}

// A provider started for its first reading that does not read ready within
// the bound is stopped and logged. The surveys its own readiness changes
// cause do not start it again; a survey after the spacing starts it once
// more.
func TestFirstReadingStartIsBounded(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	reports := make(chan error, 16)
	p := &runtimeProviders{principal: principal, report: func(err error) { reports <- err }, supervisors: map[string]*providerSupervisor{},
		changes: make(chan struct{}), mediated: map[string]mediatedProvider{},
		liveReadings: &liveReadings{path: filepath.Join(t.TempDir(), liveReadingsFile)},
		timing: providerTiming{probeWaiting: 50 * time.Millisecond, probeReady: time.Second, backoffFirst: time.Hour, backoffMax: time.Hour,
			stable: time.Minute, probeBudget: time.Second, inventoryBudget: time.Second, firstReading: 300 * time.Millisecond}}
	f := providerFile{Declaration: providerDeclaration{Name: "silent-image", Program: program, Endpoint: "silent-image", Transport: transportNative,
		Contracts: []string{inference.ImageContract, modelsContract}, Resources: []string{"profile:image"},
		Arguments: []string{providerFixtureArg, "silent", providerEndpointToken, dir}, Activation: wire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[f.Declaration.Name] = s
	// The runtime surveys its hosts on every provider change, and the survey
	// asks this host's readiness.
	p.Watch(func() { s.surveyReadyReading() })
	// Every bounded start reports its stop once. The child itself may be
	// stopped before its first instruction, so it can't count the starts.
	const stop = "not ready for its first model reading"
	launched := 0
	launches := func() int {
		for {
			select {
			case err := <-reports:
				if strings.Contains(err.Error(), stop) {
					launched++
				}
			default:
				return launched
			}
		}
	}
	s.start()
	defer s.halt()
	stopped := func() {
		t.Helper()
		for {
			select {
			case err := <-reports:
				if strings.Contains(err.Error(), stop) {
					launched++
					return
				}
			case <-t.Context().Done():
				t.Fatal("the first-reading start was not stopped")
			}
		}
	}
	stopped()
	for s.firstReadingDue() {
		if t.Context().Err() != nil {
			t.Fatal("a start that kept no reading did not space the next one")
		}
		runtime.Gosched()
	}
	s.surveyReadyReading()
	if n := launches(); n != 1 || s.pid() != 0 || activated(s) {
		t.Fatalf("after one bounded first-reading start: %d launches, pid %d, activated %v", n, s.pid(), activated(s))
	}
	s.mu.Lock()
	s.readingRetryAt = time.Time{}
	s.mu.Unlock()
	s.surveyReadyReading()
	stopped()
	if err := s.halt(); err != nil {
		t.Fatal(err)
	}
	if n := launches(); n != 2 {
		t.Fatalf("%d launches, want 2", n)
	}
}

// A registration removed from the runtime takes its kept reading with it: a
// registration made again under the same name and program wants a first
// reading, and a late reading of the removed one is not kept.
func TestRemovedRegistrationForgetsItsReading(t *testing.T) {
	path := filepath.Join(t.TempDir(), liveReadingsFile)
	p := &runtimeProviders{liveReadings: &liveReadings{path: path}, supervisors: map[string]*providerSupervisor{}}
	file := providerFile{Declaration: providerDeclaration{Name: "comfyui-image", Program: `C:\p\oa-comfyui-image-provider.exe`,
		Activation: wire.ActivationOnDemand.String(), Contracts: []string{modelsContract}}}
	old := &providerSupervisor{p: p, file: file, stop: make(chan struct{}), done: make(chan struct{})}
	reading := []router.ServedModel{{Modality: router.ProfileImage, Model: "sd15"}}
	p.liveReadings.keep(old.readingKey(), reading)
	p.retiring = map[string]*providerSupervisor{file.Declaration.Name: old}
	p.finishRetirement(file.Declaration.Name, old, nil)
	p.liveReadings.keepUnless(old.readingKey(), reading, old.stop)
	restarted := &runtimeProviders{liveReadings: &liveReadings{path: path}}
	if last, ok := restarted.liveReadings.last(old.readingKey()); ok {
		t.Fatal("a removed registration's reading is still kept:", last)
	}
	if again := (&providerSupervisor{p: restarted, file: file}); !again.wantsFirstReading() {
		t.Fatal("a registration made again serves the removed one's reading")
	}
}

// A request that reads the provider ready during its first reading keeps it
// running. One that arrives once the reading has ended waits for a new start.
func TestReadyRequestKeepsTheReadingStart(t *testing.T) {
	f := providerFile{Declaration: providerDeclaration{Name: "read-image", Endpoint: "read-image", Transport: transportNative,
		Contracts: []string{inference.ImageContract, modelsContract}, Activation: wire.ActivationOnDemand.String()}}
	p := &runtimeProviders{report: func(error) {}, supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	// The caller goes once its request has to wait for a new start.
	request := func(s *providerSupervisor) (*providerSupervisor, string) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		return p.awaitProviderActivation(ctx, func() (*providerSupervisor, string) { return s, "" }, nil, cancel)
	}
	taken := newFixtureProviderSupervisor(t, p, f)
	taken.setReadingOnly(true)
	taken.set(wire.DeclarationReadinessReady, "")
	if got, why := request(taken); got != taken || why != "" {
		t.Fatalf("the ready provider did not answer: %v %q", got, why)
	}
	if taken.endReadingOnly() || !taken.ready() {
		t.Fatal("the reading's end stopped a provider a request had taken")
	}
	ended := newFixtureProviderSupervisor(t, p, f)
	ended.setReadingOnly(true)
	ended.set(wire.DeclarationReadinessReady, "")
	if !ended.endReadingOnly() || ended.ready() {
		t.Fatal("a provider no request took kept running after its reading")
	}
	if got, why := request(ended); got != nil || why != "caller" || !ended.wantedNow() {
		t.Fatalf("a request after the reading's end got %v %q, wanted %t", got, why, ended.wantedNow())
	}
}

// A request that arrives while the provider runs for its first reading takes
// the started provider over: the reading-only bound does not stop it.
func TestRequestTakesOverTheReadingStart(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	reports := make(chan error, 16)
	p := &runtimeProviders{principal: principal, report: func(err error) { reports <- err }, supervisors: map[string]*providerSupervisor{},
		changes: make(chan struct{}), mediated: map[string]mediatedProvider{},
		liveReadings: &liveReadings{path: filepath.Join(t.TempDir(), liveReadingsFile)},
		timing: providerTiming{probeWaiting: 50 * time.Millisecond, probeReady: time.Second, backoffFirst: time.Hour, backoffMax: time.Hour,
			stable: time.Minute, probeBudget: time.Second, inventoryBudget: time.Second, firstReading: 300 * time.Millisecond}}
	f := providerFile{Declaration: providerDeclaration{Name: "handed-image", Program: program, Endpoint: "handed-image", Transport: transportNative,
		Contracts: []string{inference.ImageContract, modelsContract}, Resources: []string{"profile:image"},
		Arguments: []string{providerFixtureArg, "silent", providerEndpointToken, dir}, Activation: wire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[f.Declaration.Name] = s
	s.start()
	defer s.halt()
	for s.pid() == 0 {
		if t.Context().Err() != nil {
			t.Fatal("the reading start did not launch the provider")
		}
		runtime.Gosched()
	}
	pid := s.pid()
	s.activate()
	// A negative wait: the bound passes several times over and nothing may
	// stop the handed-over provider.
	passes := p.timing.firstReading * 5
	select {
	case err := <-reports:
		if strings.Contains(err.Error(), "first model reading") {
			t.Fatal("the handed-over provider was stopped:", err)
		}
	case <-time.After(passes):
	}
	if s.pid() != pid {
		t.Fatalf("the request did not keep the started provider: pid %d, then %d", pid, s.pid())
	}
}
