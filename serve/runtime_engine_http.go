package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	"github.com/openabstractions/abstraction-provider-kit/go/modelobserver"
	router "github.com/openabstractions/abstraction-router/go"
)

// Only the existing native observer supplies program evidence here. Explicit
// endpoint declarations without that evidence remain registered but cannot use
// this installed HTTP path. No product name becomes an executable identity.
func (p *runtimeProviders) expectedEngineProgram(ctx context.Context, target string) (string, error) {
	return p.expectedEngineProgramForBinding(ctx, "", target)
}

// Registry repairs need the runtime as their actual parent. The survey
// request can supply an earlier deadline or end the read sooner.
func engineSurveyRegistryContext(ctx context.Context) (context.Context, func()) {
	scope := startupHostSurveyFrom(ctx)
	if scope == nil {
		return context.Background(), func() {}
	}
	var read context.Context
	var cancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		read, cancel = context.WithDeadline(scope.lifetime, deadline)
	} else {
		read, cancel = context.WithCancel(scope.lifetime)
	}
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}
	return read, func() { stop(); cancel() }
}

func (p *runtimeProviders) expectedEngineProgramForBinding(ctx context.Context, binding, target string) (string, error) {
	if p == nil {
		return "", errors.New("engine program unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	request, err := url.Parse(target)
	if err != nil || request.User != nil {
		return "", errors.New("invalid engine endpoint")
	}
	read, release := engineSurveyRegistryContext(ctx)
	defer release()
	program := ""
	for _, file := range p.hostFilesObserved(read, nil) {
		host := file.Declaration.Host
		if file.Disabled || host == nil || host.Hosted || binding != "" && file.bindingID() != binding {
			continue
		}
		base, err := url.Parse(host.Base)
		if err != nil || base.Scheme != request.Scheme || base.Host != request.Host || base.User != nil {
			continue
		}
		path := strings.TrimRight(base.Path, "/")
		if path != "" && request.Path != path && !strings.HasPrefix(request.Path, path+"/") {
			continue
		}
		if file.applicationHost != nil || file.Source != declarationSourceProduct || file.ProductPresence != "verified" || file.ProductProgram == "" {
			return "", errors.New("engine program unverified")
		}
		if program != "" && !identity.SameSubjectProgram(program, file.ProductProgram) {
			return "", errors.New("ambiguous engine program")
		}
		program = file.ProductProgram
	}
	if err := read.Err(); err != nil {
		return "", err
	}
	if program == "" {
		return "", errors.New("engine program unavailable")
	}
	return program, nil
}

func (p *runtimeProviders) localInferenceHTTP(ctx context.Context, host *router.Host) (*http.Client, error) {
	if host == nil || host.Hosted || host.BindingID == "" {
		return nil, errors.New("engine declaration unavailable")
	}
	binding := host.BindingID
	application, err := p.applicationEngineForTarget(ctx, binding, host.Base)
	if err != nil {
		return nil, err
	}
	if application != nil {
		if err := application.observe(ctx); err != nil {
			return nil, err
		}
		return &http.Client{Transport: &runtimeEngineTransport{providers: p, application: application},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
	}
	program, err := p.expectedEngineProgramForBinding(ctx, binding, host.Base)
	if err != nil {
		return nil, err
	}
	// Refuse a stale observation during host admission. The transport
	// independently checks the connection that carries each request.
	base, err := url.Parse(host.Base)
	if err != nil {
		return nil, err
	}
	peer, err := enginehttp.InspectListener(ctx, base.Scheme+"://"+base.Host)
	if err != nil {
		return nil, err
	}
	observed, err := identity.SubjectProgram(peer, identity.ProofBound)
	if err != nil || !identity.SameSubjectProgram(program, observed) {
		return nil, errors.Join(enginehttp.ErrEnginePeer, err)
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil || process.PID <= 0 || process.StartTime.IsZero() || process.Recycled {
		return nil, errors.Join(enginehttp.ErrEnginePeer, identity.ErrNoBinding)
	}
	me, err := identity.Self()
	if err != nil {
		return nil, err
	}
	account, err := me.Account()
	if err != nil {
		return nil, err
	}
	user, err := peer.User.AtLeast(identity.ProofBound)
	if err != nil {
		return nil, err
	}
	if current, err := user.Account(); err != nil || current != account {
		return nil, errors.Join(enginehttp.ErrEnginePeer, err)
	}
	return modelobserver.NewClient(func(ctx context.Context, target string) (string, error) {
		current, err := p.expectedEngineProgramForBinding(ctx, binding, target)
		if err != nil {
			return "", err
		}
		if !identity.SameSubjectProgram(program, current) {
			return "", errors.New("engine program changed")
		}
		return program, nil
	}), nil
}

func runtimeEngineHTTPClient(providers *runtimeProviders, timeout time.Duration) *http.Client {
	client := modelobserver.NewClient(providers.expectedEngineProgram)
	client.Transport = &runtimeEngineTransport{providers: providers, upstream: client.Transport, survey: true}
	client.Timeout = timeout
	return client
}

// applicationEngineForTarget returns only an eligible, connection-owned
// application report. URLs select among already authenticated declarations.
func (p *runtimeProviders) applicationEngineForTarget(ctx context.Context, binding, target string) (*applicationLocalHost, error) {
	if p == nil || p.registrationDirectory == nil {
		return nil, nil
	}
	read, release := engineSurveyRegistryContext(ctx)
	defer release()
	if err := read.Err(); err != nil {
		return nil, err
	}
	directory := p.registrationDirectory()
	if err := read.Err(); err != nil {
		return nil, err
	}
	if directory == nil || len(directory.localEngineHosts.files()) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request, err := url.Parse(target)
	if err != nil || request.User != nil {
		return nil, enginehttp.ErrEnginePeer
	}
	origin := request.Scheme + "://" + request.Host
	var application *applicationLocalHost
	matches := 0
	for _, file := range p.hostFilesObserved(read, nil) {
		host := file.Declaration.Host
		if file.Disabled || host == nil || host.Hosted || binding != "" && file.bindingID() != binding {
			continue
		}
		base, err := url.Parse(host.Base)
		if err != nil || base.Scheme+"://"+base.Host != origin {
			continue
		}
		matches++
		if file.applicationHost != nil {
			application = file.applicationHost
		}
	}
	if err := read.Err(); err != nil {
		return nil, err
	}
	if application != nil && matches != 1 {
		return nil, enginehttp.ErrEnginePeer
	}
	return application, nil
}

type runtimeEngineTransport struct {
	providers   *runtimeProviders
	upstream    http.RoundTripper
	application *applicationLocalHost
	survey      bool
}

func (t *runtimeEngineTransport) RoundTrip(request *http.Request) (response *http.Response, err error) {
	delegated := false
	defer func() {
		if !delegated && request.Body != nil {
			//unchecked: the proof error is the error returned to the caller
			request.Body.Close()
		}
	}()
	if request.URL == nil {
		return nil, enginehttp.ErrEnginePeer
	}
	if t.survey && t.providers != nil {
		ctx := request.Context()
		var scope *startupHostSurveyScope
		if bindings := t.providers.hostBindings; bindings != nil && bindings.router != nil {
			if owner, ok := ctx.Value(bindings.router).(*struct{ context.Context }); ok && owner != nil {
				scope = startupHostSurveyFrom(owner)
			}
		}
		if scope == nil || scope.finished.Load() {
			// An independent flight owns its own Registry read lifetime.
			ctx = context.WithValue(ctx, startupHostSurveyKey{}, &startupHostSurveyScope{lifetime: ctx})
			request = request.WithContext(ctx)
		} else {
			// A flight originating in a checked refresh keeps that exact
			// scope, even when another caller joins its source read.
			ctx, release := scope.bind(ctx)
			request = request.WithContext(ctx)
			defer func() {
				if err != nil || response == nil || response.Body == nil {
					release()
					return
				}
				response.Body = &startupSurveyResponseBody{ReadCloser: response.Body, release: release}
			}()
		}
	}
	binding := ""
	if t.application != nil {
		binding = t.application.file.bindingID()
	}
	application, err := t.providers.applicationEngineForTarget(request.Context(), binding, request.URL.String())
	if err != nil {
		return nil, errors.Join(enginehttp.ErrEnginePeer, err)
	}
	if t.application != nil && application != t.application {
		return nil, enginehttp.ErrEnginePeer
	}
	if application == nil {
		delegated = true
		return t.upstream.RoundTrip(request)
	}
	client, err := enginehttp.NewClientWithPeerVerifier(application.file.Declaration.Host.Base, func(identity.Process) (bool, error) {
		return application.current(), nil
	}, func(ctx context.Context, peer *identity.Peer) (func() error, func(), error) {
		return application.prepareProof(ctx, peer, application.current)
	})
	if err != nil {
		return nil, err
	}
	delegated = true
	return client.Transport.RoundTrip(request)
}

type startupSurveyResponseBody struct {
	io.ReadCloser
	release func()
}

func (b *startupSurveyResponseBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}
