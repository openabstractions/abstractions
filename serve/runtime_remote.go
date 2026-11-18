package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"net"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/redact"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

const remoteServeAction = "abstraction.facade/remote.serve"
const remoteRequestBytes = 1 << 20
const remoteRouterReplyBytes = 8 << 20

// The receiving pairing/configuration owner supplies this private configuration.
// A nil supplier or Listen=false is off. Outgoing registry trust is unrelated.
// A supplier must return an error when its incoming pairing book is unavailable.
type runtimeRemoteConfig struct {
	Listen            bool
	Address           string
	TLS               *tls.Config
	ClientRoots       func(context.Context) (*x509.CertPool, error)
	KeyPinned         bool
	Admit             func(remote.Peer) error
	AdmitContext      func(context.Context, remote.Peer) error
	standingAdmission func(context.Context, remote.Peer) error
	Minimum           func(context.Context, remote.Peer) (string, error)
	// audit is retained by the private configuration lifecycle owner across
	// listener replacement, preserving the single in-flight remote sink write.
	audit *remoteAudit
	// observeCall returns an epoch-local lifecycle-bound observation closure.
	// The shared offered/profile/remote.serve ingress gate invokes it.
	observeCall func(remote.Peer) func()
}

type incomingRemoteKey struct{}
type incomingRemoteCall struct {
	peer                      remote.Peer
	admit                     func(remote.Peer) error
	admitContext              func(context.Context, remote.Peer) error
	standing                  func(context.Context, remote.Peer) error
	minimum, account, program string
}

// admission binds each check to its current operation. Accepted work retains
// these callbacks as values and supplies its own context after ingress ends.
func (call incomingRemoteCall) admission(ctx context.Context) func(remote.Peer) error {
	if call.admitContext == nil {
		return call.admit
	}
	return func(peer remote.Peer) error {
		if call.admit != nil {
			if err := call.admit(peer); err != nil {
				return err
			}
		}
		return call.admitContext(ctx, peer)
	}
}

func (call incomingRemoteCall) standingAdmission(ctx context.Context) func(remote.Peer) error {
	if call.standing != nil {
		call.admitContext = call.standing
	}
	return call.admission(ctx)
}

// matchesSubject keeps the remote route's bound account and program together.
// Capability callers retain their own refusal when this binding does not match.
func (call incomingRemoteCall) matchesSubject(owner, account, program string) bool {
	return owner == call.account && account == call.account && program == call.program
}

type runtimeRemote struct {
	server  remote.Server
	address string
}

// The composed host keeps local IPC available when remote exposure admission
// refuses. Policy/services/configuration failures outside that class stay fatal.
func prepareRuntimeRemoteHost(ctx context.Context, options runtimeFlags, rights *runtimeRights, services *runtimeInference, sink logstore.Sink, report func(error)) (*runtimeRemote, error) {
	r, err := prepareRuntimeRemote(ctx, options, rights, services, sink, report)
	if errors.Is(err, errRemoteExposure) {
		if report != nil {
			report(err)
		}
		return nil, nil
	}
	return r, err
}

// prepareRuntimeRemote is read-only pre-bind admission. The default runtime has no
// receiving supplier until pairing is integrated; it opens no remote socket.
func prepareRuntimeRemote(ctx context.Context, options runtimeFlags, rights *runtimeRights, services *runtimeInference, sink logstore.Sink, report func(error)) (*runtimeRemote, error) {
	if options.remoteConfiguration == nil {
		return nil, nil
	}
	config, err := options.remoteConfiguration(ctx)
	if err != nil {
		return nil, err
	}
	if config == nil || !config.Listen {
		return nil, nil
	}
	if rights == nil || rights.policy == nil || rights.owner == "" || services == nil || services.provider == nil || services.router == nil {
		return nil, errors.New("remote: receiving policy and services unavailable")
	}
	// The snapshot answers from the policy's held bytes until the folder
	// notification of an outside change arrives. Listening for other
	// computers is rare: it reads the file itself first.
	if err := rights.checkState(ctx); err != nil {
		return nil, errors.New("remote: receiving policy unavailable")
	}
	if snapshot, err := rights.policy.OperatorSnapshot(); err != nil || snapshot.Revision == "" {
		return nil, errors.New("remote: receiving policy unavailable")
	}
	if _, err := remoteListenAddress(config.Address); err != nil {
		return nil, err
	}
	if sink == nil {
		return nil, errors.New("remote: retained audit sink unavailable")
	}
	audit := config.audit
	if audit == nil {
		audit = &remoteAudit{sink: sink, slot: make(chan struct{}, 1), report: report}
	}
	// Freeze configuration fields; live Admit and Minimum remain owner callbacks.
	selected := *config
	server := remote.Server{TLS: selected.TLS, Admit: selected.Admit, AdmitContext: selected.AdmitContext, ClientRoots: selected.ClientRoots, KeyPinned: selected.KeyPinned,
		Timeout: 35 * time.Second, HandshakeTimeout: 5 * time.Second,
		MaxConnections: 64, MaxSourceConnections: 4, MaxPeerCalls: 8,
		PeerRequestsPerSecond: 32, PeerBurst: 64,
		MaxRequestFrame: listen.MaxRequestFrame, MaxFrame: remoteRouterReplyBytes}
	server.Handler = func(ctx context.Context, peer remote.Peer, frame []byte) (reply []byte, resultErr error) {
		admit := (incomingRemoteCall{admit: selected.Admit, admitContext: selected.AdmitContext}).admission(ctx)
		attempt := &remoteAuditAttempt{audit: audit, ctx: ctx, observation: "peer-refused", attrs: map[string]string{"peer_key": hex.EncodeToString(peer.Key[:]), "contract": "unknown", "method": "unknown", "profile": "unknown", "claim": "unobserved", "outcome": "attempt"}}
		defer func() {
			if attempt.observation == "not-admitted" {
				if resultErr != nil {
					attempt.observation = "malformed-frame"
				} else {
					attempt.observation = "profile-or-service-refused"
				}
			}
			if !attempt.tried {
				if err := attempt.write(""); err != nil {
					reply = nil
					resultErr = err
				}
			}
			if attempt.written {
				attrs := make(map[string]string, len(attempt.attrs))
				for k, v := range attempt.attrs {
					attrs[k] = v
				}
				attrs["admission"] = attempt.observation
				attrs["outcome"] = "response"
				if resultErr != nil {
					attrs["outcome"] = "return-error"
				}
				if err := audit.write(ctx, logstore.Record{Time: logstore.At(time.Now()), Level: logstore.LevelInfo, Msg: "remote.call.return", Attrs: attrs}); err != nil && report != nil {
					report(errors.New("remote: post-call audit unavailable"))
				}
			}
		}()
		mapped, err := remote.SubjectOf(peer, admit)
		if err != nil {
			return nil, err
		}
		if selected.observeCall != nil {
			attempt.accepted = selected.observeCall(peer)
		}
		attempt.attrs["account"] = rights.owner
		attempt.attrs["program"] = mapped.Program()
		attempt.observation = "minimum-refused"
		minimum := ""
		if selected.Minimum != nil {
			minimum, err = selected.Minimum(ctx, peer)
			if err != nil {
				return nil, err
			}
		}
		call := incomingRemoteCall{peer: peer, admit: selected.Admit, admitContext: selected.AdmitContext, standing: selected.standingAdmission, minimum: minimum, account: rights.owner, program: mapped.Program()}
		ctx = context.WithValue(inference.WithLeafExecution(ctx), incomingRemoteKey{}, call)
		attempt.observation = "services-unavailable"
		selectedServices, err := inferenceservice.RemoteServices(ctx, peer, services.provider, services.router, inferenceservice.RemoteConfig{
			Account: rights.owner, Admit: admit,
			RouterPolicy: func(ctx context.Context, caller routerservice.RemoteCaller, action, resource string) error {
				if caller.Peer.Program() != call.program {
					attempt.observation = "service-subject-refused"
					return errors.New("remote: subject changed")
				}
				err := remoteDecisionError(rights.decideRemote(ctx, peer, admit, action, resource, minimum))
				if err != nil {
					attempt.observation = "service-rights-refused"
				}
				return err
			},
		})
		if err != nil {
			return nil, err
		}
		offered := make([]fwire.ServedService, len(selectedServices))
		for i, service := range selectedServices {
			switch d := service.(type) {
			case *iwire.ChatDispatcher:
				d.Handler = &remoteAuditedChat{Chat: d.Handler, attempt: attempt}
			case *iwire.ChatV3Dispatcher:
				d.Handler = &remoteAuditedChatV3{ChatV3: d.Handler, attempt: attempt}
			case *iwire.ChatV4Dispatcher:
				d.Handler = &remoteAuditedChatV4{ChatV4: d.Handler, attempt: attempt}
			case *iwire.EmbedderDispatcher:
				d.Handler = &remoteAuditedEmbed{Embedder: d.Handler, attempt: attempt}
			}
			offered[i] = service
		}
		offered = append(offered, services.content.pairedStorage(ctx, rights.owner, mapped.Program())...)
		if services.registry != nil && services.registry.pairing != nil {
			p := services.registry.pairing
			if p.messageHost != nil {
				offered = append(offered, p.messageHost.remoteMessages(ctx, peer, admit))
			}
		}
		replyLimit := remoteRequestBytes
		attempt.observation = "not-admitted"
		reply, err = fwire.ServeEndpointRemote(frame, "openabstractions", "", func(contract, method, profile string) error {
			attempt.observation = "validated"
			attempt.attrs["contract"] = contract
			attempt.attrs["method"] = method
			attempt.attrs["profile"] = profile
			// Only a chat Start and an embed carry a request over 1 MiB; every
			// other remote contract keeps the default request bound.
			if len(frame) > remoteRequestBytes && !(remoteChatStart(contract, method)) && !(contract == "abstraction.inference/embed@1" && method == "Embed") {
				attempt.observation = "too-large-refused"
				return &fwire.ServiceError{Code: fwire.ServiceErrorCode("invalid"), Message: "remote:too_large"}
			}
			if !remoteOfferedMethod(contract, method) {
				attempt.observation = "local-only-refused"
				return &fwire.ServiceError{Code: fwire.ServiceErrorCode("unsupported"), Message: "remote:local_only"}
			}
			if err := remoteDecisionError(rights.decideRemote(ctx, peer, admit, remoteServeAction, "account", minimum)); err != nil {
				attempt.observation = "rights-refused"
				return err
			}
			attempt.accept()
			if contract == inferenceservice.RouterContract {
				replyLimit = remoteRouterReplyBytes
			}
			// A chat Start (chat@1, @3 or @4) and Embed obtain their display
			// claim from the existing typed decoder, then log before invoking
			// the real service. Other methods
			// have no claim field and log at this validated admission boundary.
			if remoteUploadPiece(contract, method) {
				// One upload is audited at its Begin and at its Commit or
				// Abort; its pieces and the Missing before it are not.
				attempt.tried = true
				attempt.observation = "admitted"
				return nil
			}
			if !remoteChatStart(contract, method) && !(contract == "abstraction.inference/embed@1" && method == "Embed") {
				attempt.attrs["claim"] = "not-applicable"
				// An upload's audit waits for the slot within the call, so
				// a busy slot never ends a chat in the middle.
				attempt.queue = contract == "abstraction.storage/content-writer@1"
				if err := attempt.write(""); err != nil {
					return err
				}
				attempt.observation = "admitted"
				return nil
			}
			return nil
		}, offered...)
		if err != nil {
			return nil, err
		}
		if len(reply) > replyLimit {
			return nil, errors.New("remote: contract reply bound exceeded")
		}
		return reply, nil
	}
	if err := server.Validate(); err != nil {
		return nil, err
	}
	return &runtimeRemote{server: server, address: selected.Address}, nil
}

// Sink has no cancellation API. One runtime-wide remote slot bounds incomplete
// writes. A write waits for its sink as long as its caller's context allows.
// A remote peer's write finding the slot taken is refused at once; a writer
// with queue set waits for the slot within its context. An attempt whose
// context ended never invokes a handler later; the sole writer retains the
// slot until its real completion. The local runtime owns Sink.Close.
type remoteAudit struct {
	sink   logstore.Sink
	slot   chan struct{}
	report func(error)
	queue  bool
}

func (a *remoteAudit) write(ctx context.Context, record logstore.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.queue {
		select {
		case a.slot <- struct{}{}:
		case <-ctx.Done():
			return fmt.Errorf("remote: audit writer busy: %w", ctx.Err())
		}
	} else {
		select {
		case a.slot <- struct{}{}:
		default:
			return errAuditBusy
		}
	}
	done := make(chan error, 1)
	go func() {
		var err error
		defer func() {
			if recover() != nil {
				err = errors.New("remote: audit sink panic")
			}
			if err != nil && a.report != nil {
				a.report(errors.New("remote: audit write failed"))
			}
			<-a.slot
			done <- err
		}()
		err = a.sink.Write(record)
	}()
	select {
	case err := <-done:
		if err != nil {
			return errAuditRefused
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errAuditRefused is a sink that refused an audit record, and errAuditBusy a
// remote write that found the slot taken.
var (
	errAuditRefused = errors.New("remote: audit write refused")
	errAuditBusy    = errors.New("remote: audit writer busy")
)

// auditFailureCause is the cause word of a failed audit write, for the reason
// audit:failed:<cause> (ruling 49.2): deadline when the caller's time ended,
// canceled when the caller left, refused when the sink refused the record.
func auditFailureCause(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errAuditBusy):
		return "busy"
	}
	return "refused"
}

type remoteAuditAttempt struct {
	audit          *remoteAudit
	ctx            context.Context
	attrs          map[string]string
	tried, written bool
	// queue waits for the audit slot within the call's context.
	queue       bool
	observation string
	accepted    func()
}

func (a *remoteAuditAttempt) accept() {
	if a.accepted != nil {
		a.accepted()
	}
}

func (a *remoteAuditAttempt) write(claim string) error {
	if a.tried {
		return errors.New("remote: duplicate audit admission")
	}
	a.tried = true
	if claim != "" {
		a.attrs["claim"] = remoteAuditLabel(claim)
	}
	attrs := make(map[string]string, len(a.attrs))
	for k, v := range a.attrs {
		// Verified identity and generated method metadata are already bounded;
		// preserve the key hash used for attribution. Only the display claim is
		// untrusted application text and uses the shared redactor above.
		attrs[k] = v
	}
	audit := a.audit
	if a.queue && !audit.queue {
		waiting := *audit
		waiting.queue = true
		audit = &waiting
	}
	err := audit.write(a.ctx, logstore.Record{Time: logstore.At(time.Now()), Level: logstore.LevelInfo, Msg: "remote.call.attempt", Attrs: attrs})
	a.written = err == nil
	return err
}

// Display labels are bounded and cannot inject log lines. Content, arbitrary
// extensions, certificates and headers never enter this projection.
func remoteAuditLabel(value string) string {
	return redact.Line(value, 128)
}

type remoteAuditedChat struct {
	iwire.Chat
	attempt *remoteAuditAttempt
}

func (s *remoteAuditedChat) Start(request iwire.Request) (iwire.Admission, error) {
	s.attempt.attrs["claim"] = "absent"
	if err := s.attempt.write(request.Extensions[inference.ClaimExtension]); err != nil {
		return iwire.Admission{}, err
	}
	s.attempt.observation = "handler-entered"
	result, err := s.Chat.Start(request)
	if err != nil {
		s.attempt.observation = "handler-return-error"
	}
	return result, err
}

// remoteAuditedChatV3 logs a chat@3 Start with the display claim its
// request carries, as chat@1's.
type remoteAuditedChatV3 struct {
	iwire.ChatV3
	attempt *remoteAuditAttempt
}

func (s *remoteAuditedChatV3) Start(request iwire.RequestV3) (iwire.ChatAdmission, error) {
	if err := s.attempt.started(request.Content.Extensions); err != nil {
		return iwire.ChatAdmission{}, err
	}
	result, err := s.ChatV3.Start(request)
	s.attempt.returned(err)
	return result, err
}

// remoteAuditedChatV4 logs a chat@4 Start as remoteAuditedChatV3 does.
type remoteAuditedChatV4 struct {
	iwire.ChatV4
	attempt *remoteAuditAttempt
}

func (s *remoteAuditedChatV4) Start(request iwire.RequestV4) (iwire.ChatAdmission, error) {
	if err := s.attempt.started(request.Content.Extensions); err != nil {
		return iwire.ChatAdmission{}, err
	}
	result, err := s.ChatV4.Start(request)
	s.attempt.returned(err)
	return result, err
}

// started writes the attempt's audit line with the display claim extensions
// carry, before the handler runs.
func (a *remoteAuditAttempt) started(extensions map[string]string) error {
	a.attrs["claim"] = "absent"
	if err := a.write(extensions[inference.ClaimExtension]); err != nil {
		return err
	}
	a.observation = "handler-entered"
	return nil
}

// returned notes a handler that answered an error.
func (a *remoteAuditAttempt) returned(err error) {
	if err != nil {
		a.observation = "handler-return-error"
	}
}

type remoteAuditedEmbed struct {
	iwire.Embedder
	attempt *remoteAuditAttempt
}

func (s *remoteAuditedEmbed) Embed(request iwire.EmbedRequest) (iwire.Embeddings, error) {
	s.attempt.attrs["claim"] = "absent"
	if err := s.attempt.write(request.Extensions[inference.ClaimExtension]); err != nil {
		return iwire.Embeddings{}, err
	}
	s.attempt.observation = "handler-entered"
	result, err := s.Embedder.Embed(request)
	if err != nil {
		s.attempt.observation = "handler-return-error"
	}
	return result, err
}

// remoteUploadPiece is a call inside one audited upload: a Missing before
// it, or one Append.
func remoteUploadPiece(contract, method string) bool {
	return contract == "abstraction.storage/content-reader@1" && method == "Missing" ||
		contract == "abstraction.storage/content-writer@1" && method == "Append"
}

// remoteChatStart is a chat Start, the one call whose request may pass the
// default request bound.
func remoteChatStart(contract, method string) bool {
	switch contract {
	case "abstraction.inference/chat@1", inference.ChatV3Contract, inference.ChatV4Contract:
		return method == "Start"
	}
	return false
}

func remoteOfferedMethod(contract, method string) bool {
	switch contract {
	case fwire.EndpointContract:
		return method == "Describe"
	case "abstraction.inference/chat@1":
		return method == "Start" || method == "Observe" || method == "Cancel"
	case inference.ChatV3Contract, inference.ChatV4Contract:
		return method == "GetHistoryWindow" || method == "Start" || method == "Observe" || method == "Cancel"
	case "abstraction.storage/content-reader@1":
		return method == "Missing"
	case "abstraction.storage/content-writer@1":
		return method == "Begin" || method == "Append" || method == "Commit" || method == "Abort"
	case "abstraction.inference/embed@1":
		return method == "Embed"
	case inferenceservice.RouterContract:
		return method == "Models" || method == "Hosts" || method == "Modalities"
	case "abstraction.facade/messages@1":
		return method == "Send" || method == "InboxesList" || method == "ObserveDelivery"
	}
	return false
}

func remoteDecisionError(decision rwire.Decision) error {
	if decision.Outcome == rwire.DecisionOutcomePermitted && decision.PolicyRevision != "" {
		return nil
	}
	code := "forbidden"
	if !enforce.Evaluated(decision.Outcome) || decision.PolicyRevision == "" {
		code = "unavailable"
	}
	return &fwire.ServiceError{Code: fwire.ServiceErrorCode(code), Message: "remote: receiving policy refused"}
}

// start opens only the admitted listener. stop closes and joins its owned worker.
// An unexpected server failure cancels the composed runtime through fail.
func (r *runtimeRemote) start(ctx context.Context, fail func(error), listen func(string, string) (net.Listener, error)) (func(), error) {
	if r == nil {
		return func() {}, nil
	}
	if err := r.server.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listener, err := listen("tcp", r.address)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := r.server.Serve(ctx, listener)
		if closeErr := listener.Close(); closeErr != nil {
			fail(errors.Join(errRemoteExposure, closeErr))
		}
		if err != nil && ctx.Err() == nil {
			fail(err)
		}
	}()
	return func() { cancel(); listener.Close(); <-done }, nil
}
