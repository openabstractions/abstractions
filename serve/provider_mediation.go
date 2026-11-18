package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	router "github.com/openabstractions/abstraction-router/go"
)

// nativeAdmit is the provider's Admit hook: a Start already routed onto a
// declared native host waits here for the launch outcome or the caller's
// context (FAC-R8), as lending does. A ready host takes the existing fast
// read. A caller whose deadline passes first reads activating:<name>, while
// supervision owns the launch. A model the declaration names for other profiles only
// reads model:undeclared before any launch, the second line behind the
// router's own refusal (ROUTE-D9).
func (p *runtimeProviders) nativeAdmit(ctx context.Context, host *router.Host, model string) (string, bool) {
	if p == nil || host == nil || host.Wire != router.WireNative {
		return "", true
	}
	if !host.ServesModel(inference.AdmissionProfile(ctx), model) {
		return "model:undeclared", false
	}
	s := p.lookup(host.Name)
	if s == nil || host.BindingID != "" && s.file.bindingID() != host.BindingID {
		return "the declared native provider is gone", false
	}
	if why := s.unavailableReason(); why != "" {
		return why, false
	}
	if checksSavedProviderImage(s.file) {
		if why := s.checkRouteImage(ctx); why != "" {
			return why, false
		}
	}
	if _, why := p.awaitReady(ctx, func() (*providerSupervisor, string) {
		if p.lookup(host.Name) != s {
			return nil, "the declared native provider is gone"
		}
		return s, ""
	}); why != "" {
		return why, false
	}
	return "", true
}

// providerMediation owns one application-facing endpoint for every supported
// declaration generation. Resolution therefore chooses the exact router host
// and a replacement cannot inherit calls made through a stale reference.
// Listening reserves the name. Only a process-bound Describe reply publishes
// readiness. Listener shutdown invalidates the matching instance before its
// existing calls drain. Admission retirement still preserves those calls
// while their operations remain observable.
type providerMediation struct {
	mu               sync.Mutex
	readTicket       atomic.Uint64
	appliedTicket    uint64 // guarded by mu
	base             string
	provider         *inference.Provider
	providers        *runtimeProviders
	report           func(error)
	awaitQuestions   func(context.Context, inference.Subject, []string) (bool, error)
	pendingQuestions func(context.Context, inference.Subject, []string) ([]string, error)
	routes           map[string]*providerMediationRoute
	ctx              context.Context
	cancel           context.CancelFunc
	server           *listen.ServerExpectation
	closed           bool
	closeDone        chan struct{}
	closeErr         error
	workers          sync.WaitGroup
	readiness        mediationReadinessHooks
}

// Hooks are set before Start by isolated tests. They can hold or fail an
// attempt but never provide an identity or a Describe reply.
type mediationReadinessHooks struct {
	beforeDescribe  func(context.Context, string) error
	afterDescribe   func(context.Context, string)
	beforeProofRead func(mediationProofPart) error
	wait            func(context.Context, string, time.Duration) bool
	afterServe      func(string)
}

type mediationProofPart string

const (
	mediationProofAccount mediationProofPart = "account"
	mediationProofProcess mediationProofPart = "process"
	mediationProofProgram mediationProofPart = "program"
	mediationRetryFirst                      = 250 * time.Millisecond
	mediationRetryLast                       = 30 * time.Second
)

type providerMediationRoute struct {
	endpoint string
	host     *inferenceservice.Host
	ctx      context.Context
	checking bool
	ready    bool
	stopped  bool
	drained  bool // Serve returned: every pipe instance of the endpoint is closed
	deferred bool // a reconcile met the undrained route and waits for its drain
	retired  bool
	sweeping bool
}

func newProviderMediation(base string, provider *inference.Provider, providers *runtimeProviders, report func(error), awaitQuestions func(context.Context, inference.Subject, []string) (bool, error), pendingQuestions func(context.Context, inference.Subject, []string) ([]string, error)) (*providerMediation, error) {
	m := &providerMediation{base: base, provider: provider, providers: providers, report: report, awaitQuestions: awaitQuestions, pendingQuestions: pendingQuestions, routes: map[string]*providerMediationRoute{}}
	if err := m.sync(); err != nil {
		//unchecked: cleaning up partial state before returning sync's own error, which is what this call already reports
		m.Close()
		return nil, err
	}
	providers.watchCheckedHosts(func(ctx context.Context, reason string) {
		//unchecked: keep the report inside reconciliation's shutdown join
		_ = m.reconcileContext(ctx, report)
	})
	return m, nil
}

func mediatedProviderEndpoint(base, bindingID string) string {
	sum := sha256.Sum256([]byte(base + "\x00" + bindingID))
	name := "oa-provider-" + hex.EncodeToString(sum[:8])
	if runtime.GOOS == "windows" {
		return base + "-" + name
	}
	return filepath.Join(filepath.Dir(base), name)
}

func (m *providerMediation) desired() map[string]inference.ExecutionBinding {
	return m.desiredContext(context.Background())
}

func (m *providerMediation) desiredContext(ctx context.Context) map[string]inference.ExecutionBinding {
	desired := map[string]inference.ExecutionBinding{}
	for _, supervisor := range m.providers.sortedSupervisors(ctx, false) {
		if ctx.Err() != nil {
			return nil
		}
		declaration := supervisor.file.Declaration
		if declaration.remote() || len(declaration.mediatedInferenceProfiles()) == 0 || len(declaration.Models) == 0 && !declaration.liveModels() {
			continue
		}
		bindingID := supervisor.file.bindingID()
		desired[bindingID] = inference.ExecutionBinding{Host: declaration.Name, BindingID: bindingID}
	}
	if ctx.Err() != nil {
		return nil
	}
	hosts, err := m.providers.readPairedHostsContext(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil && m.report != nil {
		m.report(err)
	}
	if err == nil {
		for _, host := range hosts {
			desired[host.BindingID] = inference.ExecutionBinding{Host: host.Name, BindingID: host.BindingID}
		}
	}
	return desired
}

// sync retires withdrawn generations before opening replacements. A route with
// retained operations keeps Observe and Cancel available while refusing Start.
// Active and retired listeners together stay within the declaration bound.
func (m *providerMediation) sync() error {
	return m.reconcileContext(context.Background(), nil)
}

func (m *providerMediation) reconcileContext(ctx context.Context, watcherReport func(error)) error {
	ticket := m.readTicket.Add(1)
	m.mu.Lock()
	if ctx.Err() != nil || m.closed || m.ctx != nil && m.ctx.Err() != nil {
		m.mu.Unlock()
		return nil
	}
	m.workers.Add(1)
	m.mu.Unlock()
	defer m.workers.Done()

	desired := m.desiredContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(desired) > maxProviders {
		err := fmt.Errorf("provider mediation: at most %d routes", maxProviders)
		if watcherReport != nil {
			watcherReport(err)
		}
		return err
	}

	m.mu.Lock()
	if ctx.Err() != nil || ticket < m.appliedTicket || m.closed || m.ctx != nil && m.ctx.Err() != nil {
		m.mu.Unlock()
		return nil
	}
	var reports []error
	for bindingID, route := range m.routes {
		if _, exists := desired[bindingID]; exists {
			continue
		}
		// Lock order is m.mu -> Host admission. Start holds the Host admission
		// read lock through Provider.Start. Its saved-image check delegates
		// watcher publication to the image worker without waiting for it.
		route.host.RetireAdmissions()
		if m.provider.HasBindingOperations(bindingID) {
			route.retired = true
			m.sweepLocked(bindingID, route)
			continue
		}
		//unchecked: route is being decommissioned regardless of Close's outcome; failing the whole reconciliation over one route's close would be disproportionate
		_ = route.host.Close()
		delete(m.routes, bindingID)
	}
	endpoints := make(map[string]mediatedProvider, len(desired))
	for bindingID, binding := range desired {
		if route, exists := m.routes[bindingID]; exists {
			if !route.stopped || route.retired {
				m.startLocked(bindingID, route)
				endpoints[bindingID] = mediatedProvider{Endpoint: route.endpoint, Ready: route.ready && !route.retired}
				continue
			}
			if !route.drained {
				// The stopped host holds the endpoint name until its calls
				// drain. Its Serve return runs this reconcile again.
				route.deferred = true
				endpoints[bindingID] = mediatedProvider{Endpoint: route.endpoint}
				continue
			}
			delete(m.routes, bindingID)
		}
		endpoint := mediatedProviderEndpoint(m.base, bindingID)
		if len(m.routes) >= maxProviders {
			endpoints[bindingID] = mediatedProvider{Endpoint: endpoint}
			continue
		}
		placement := inference.ExecutionThisComputer
		if strings.HasPrefix(bindingID, "paired:") {
			placement = inference.ExecutionHosted
		}
		host, err := inferenceservice.ListenMediated(endpoint, m.provider, placement, binding)
		if err != nil {
			endpoints[bindingID] = mediatedProvider{Endpoint: endpoint}
			if m.report != nil {
				reports = append(reports, fmt.Errorf("provider mediation: %s: %w", binding.Host, err))
			}
			continue
		}
		host.OnError = m.report
		host.AwaitQuestions = m.awaitQuestions
		host.PendingQuestions = m.pendingQuestions
		route := &providerMediationRoute{endpoint: endpoint, host: host}
		m.routes[bindingID] = route
		m.startLocked(bindingID, route)
		endpoints[bindingID] = mediatedProvider{Endpoint: endpoint}
	}
	m.providers.setMediated(endpoints)
	m.appliedTicket = ticket
	m.mu.Unlock()
	for _, err := range reports {
		m.report(err)
	}
	return nil
}

func (m *providerMediation) sweepLocked(bindingID string, route *providerMediationRoute) {
	if route.sweeping || m.ctx == nil {
		return
	}
	route.sweeping = true
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		// The provider wakes this wait when it forgets an operation.
		if m.provider.AwaitBindingOperations(m.ctx, bindingID) != nil {
			return
		}
		m.mu.Lock()
		removed := false
		current := m.routes[bindingID]
		if !m.closed && current == route && current.retired {
			//unchecked: background sweep goroutine has no caller to report a close failure to; the route is removed from routing regardless
			_ = current.host.Close()
			delete(m.routes, bindingID)
			removed = true
		}
		m.mu.Unlock()
		if removed {
			m.providers.notify("provider mediation endpoint changed")
		}
	}()
}

func (m *providerMediation) startLocked(bindingID string, route *providerMediationRoute) {
	if !m.runningLocked() || route.stopped {
		return
	}
	if route.ctx == nil {
		ctx, cancel := context.WithCancel(m.ctx)
		route.ctx = ctx
		stopped := func() {
			cancel()
			m.routeStopped(bindingID, route)
		}
		route.host.OnStopped = stopped
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			err := route.host.Serve(ctx)
			stopped() // also covers return before entering the accept loop
			if err != nil && m.ctx.Err() == nil && m.report != nil {
				m.report(err)
			}
			if after := m.readiness.afterServe; after != nil {
				after(route.endpoint)
			}
			m.mu.Lock()
			route.drained = true
			reopen := route.deferred && !m.closed && m.routes[bindingID] == route && !route.retired
			m.mu.Unlock()
			if reopen {
				// The endpoint name is free now: open the deferred replacement.
				//unchecked: reconciliation reports through m.report
				_ = m.reconcileContext(m.ctx, m.report)
			}
		}()
	}
	if route.ready || route.checking || !m.currentRouteLocked(bindingID, route) || m.server == nil {
		return
	}
	route.checking = true
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		m.checkRouteReady(bindingID, route, *m.server)
	}()
}

func (m *providerMediation) runningLocked() bool {
	return !m.closed && m.ctx != nil && m.ctx.Err() == nil
}

func (m *providerMediation) currentRouteLocked(bindingID string, route *providerMediationRoute) bool {
	return m.runningLocked() && m.routes[bindingID] == route && !route.retired && !route.stopped && route.ctx.Err() == nil
}

func (m *providerMediation) checkRouteReady(bindingID string, route *providerMediationRoute, server listen.ServerExpectation) {
	defer func() {
		m.mu.Lock()
		route.checking = false
		m.mu.Unlock()
	}()
	label := "provider mediation: describe " + route.endpoint
	var lastError string
	for delay := mediationRetryFirst; ; delay = min(delay*2, mediationRetryLast) {
		m.mu.Lock()
		current := m.currentRouteLocked(bindingID, route)
		m.mu.Unlock()
		if !current {
			return
		}
		err := m.describeRoute(route.ctx, route.endpoint, server)
		m.mu.Lock()
		current = m.currentRouteLocked(bindingID, route)
		var changed bool
		if current && err == nil {
			changed, err = m.setRouteReadyLocked(bindingID, route, true, route.ctx)
		}
		m.mu.Unlock()
		if !current {
			return
		}
		if err == nil {
			m.readinessRecovered(label, lastError)
			if changed {
				m.providers.notifyWatchers("provider mediation changed", true)
			}
			return
		}
		lastError = m.reportReadinessFailure(label, lastError, err)
		if !m.waitForReadiness(route.ctx, route.endpoint, delay) {
			return
		}
	}
}

func (m *providerMediation) describeRoute(ctx context.Context, endpoint string, server listen.ServerExpectation) error {
	if before := m.readiness.beforeDescribe; before != nil {
		if err := before(ctx, endpoint); err != nil {
			return err
		}
	}
	transport := listen.FrameClient{Endpoint: endpoint, Server: &server, MaxFrame: inferenceservice.MaxFrameBytes}
	description, err := wire.NewEndpointClient(transport.WithContext(ctx)).Describe()
	if err == nil && (description.Outcome != wire.DescriptionOutcomeDescribed || !slices.ContainsFunc(description.Services, func(service wire.ServiceState) bool {
		return service.Contract == inference.Contract && service.Readiness == wire.ServiceReadinessReady
	})) {
		err = errors.New("mediated inference did not describe a ready service")
	}
	if err == nil && m.readiness.afterDescribe != nil {
		m.readiness.afterDescribe(ctx, endpoint)
	}
	return err
}

func (m *providerMediation) waitForReadiness(ctx context.Context, route string, delay time.Duration) bool {
	if wait := m.readiness.wait; wait != nil {
		return wait(ctx, route, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (m *providerMediation) reportReadinessFailure(label, lastError string, err error) string {
	message := err.Error()
	if message != lastError && m.report != nil {
		m.report(fmt.Errorf("%s: %w", label, err))
	}
	return message
}

func (m *providerMediation) readinessRecovered(label, lastError string) {
	if lastError != "" {
		runtimeDiagnostic(logstore.LevelInfo, "runtime: "+label+": recovered")
	}
}

func (m *providerMediation) routeStopped(bindingID string, route *providerMediationRoute) {
	m.mu.Lock()
	route.stopped = true
	var changed bool
	if !m.closed && m.routes[bindingID] == route {
		changed, _ = m.setRouteReadyLocked(bindingID, route, false, nil)
	}
	m.mu.Unlock()
	if changed {
		m.providers.notifyWatchers("provider mediation changed", true)
	}
}

// Only the current route can change its reading under m.mu. Publish after
// releasing m.mu. Only candidate consumers need a mediation reading; the
// declaration watchers include our own reconciler. The readiness worker
// owns retries. Only ordinary reconciliation opens or replaces a route.
func (m *providerMediation) setRouteReadyLocked(bindingID string, route *providerMediationRoute, ready bool, ctx context.Context) (bool, error) {
	if route.ready == ready {
		return false, nil
	}
	if err := m.providers.setMediatedReady(bindingID, route.endpoint, ready, ctx); err != nil {
		return false, err
	}
	route.ready = ready
	return true, nil
}

func mediationServerExpectation() (listen.ServerExpectation, error) {
	return readMediationServerExpectation(context.Background(), nil)
}

func readMediationServerExpectation(ctx context.Context, before func(mediationProofPart) error) (listen.ServerExpectation, error) {
	principal, err := readMediationProof(ctx, before, mediationProofAccount, identity.Self)
	if err != nil {
		return listen.ServerExpectation{}, err
	}
	process, err := readMediationProof(ctx, before, mediationProofProcess, identity.SelfProcess)
	if err != nil {
		return listen.ServerExpectation{}, err
	}
	program, err := readMediationProof(ctx, before, mediationProofProgram, runtimeServingProgram)
	if err != nil {
		return listen.ServerExpectation{}, err
	}
	return listen.ServerExpectation{Principal: principal, Program: program, Process: &process}, nil
}

func readMediationProof[T any](ctx context.Context, before func(mediationProofPart) error, part mediationProofPart, read func() (T, error)) (T, error) {
	var zero T
	if before != nil {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if err := before(part); err != nil {
			return zero, err
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	return read()
}

func (m *providerMediation) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.closed || m.ctx != nil {
		m.mu.Unlock()
		return errors.New("provider mediation: already served")
	}
	m.ctx, m.cancel = context.WithCancel(ctx)
	ctx = m.ctx
	// Start is synchronous, but Close must also join its first proof read.
	m.workers.Add(1)
	m.mu.Unlock()
	defer m.workers.Done()
	server, err := readMediationServerExpectation(ctx, m.readiness.beforeProofRead)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.runningLocked() {
		return nil
	}
	if err == nil {
		m.server = &server
	}
	for bindingID, route := range m.routes {
		m.startLocked(bindingID, route)
		if route.retired {
			m.sweepLocked(bindingID, route)
		}
	}
	if err != nil {
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			m.retryServerProof(ctx, err)
		}()
	}
	return nil
}

func (m *providerMediation) retryServerProof(ctx context.Context, err error) {
	const label = "provider mediation: serving process proof"
	var lastError string
	for delay := mediationRetryFirst; ; delay = min(delay*2, mediationRetryLast) {
		if ctx.Err() != nil {
			return
		}
		lastError = m.reportReadinessFailure(label, lastError, err)
		if !m.waitForReadiness(ctx, "", delay) {
			return
		}
		m.mu.Lock()
		current := m.runningLocked() && m.server == nil
		m.mu.Unlock()
		if !current {
			return
		}
		var server listen.ServerExpectation
		server, err = readMediationServerExpectation(ctx, m.readiness.beforeProofRead)
		m.mu.Lock()
		current = m.runningLocked() && m.server == nil
		if current && err == nil {
			m.server = &server
			for bindingID, route := range m.routes {
				m.startLocked(bindingID, route)
			}
		}
		m.mu.Unlock()
		if !current {
			return
		}
		if err == nil {
			m.readinessRecovered(label, lastError)
			return
		}
	}
}

func (m *providerMediation) Close() error {
	m.mu.Lock()
	if m.closed {
		done := m.closeDone
		m.mu.Unlock()
		<-done
		return m.closeErr
	}
	m.closed = true
	m.closeDone = make(chan struct{})
	if m.cancel != nil {
		m.cancel()
	}
	routes := m.routes
	published := false
	for _, route := range routes {
		published = published || route.ready && !route.retired
	}
	m.routes = map[string]*providerMediationRoute{}
	m.providers.setMediated(map[string]mediatedProvider{})
	m.mu.Unlock()
	var closeErr error
	for _, route := range routes {
		closeErr = errors.Join(closeErr, route.host.Close())
	}
	m.workers.Wait()
	if published {
		m.providers.notifyWatchers("provider mediation changed", true)
	}
	m.closeErr = closeErr
	close(m.closeDone)
	return closeErr
}
