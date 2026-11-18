// Package gateway is the loopback window of abstraction.inference/chat@3: an
// OpenAI chat completions, Anthropic messages and the served /api surface for
// programs that only know a base URL and an API key. It binds every
// connection's peer through the socket-owner table before reading a byte,
// verifies the key a request presents before reading its body, and serves
// each request through the same provider, rights decisions and audit as the
// native route. An /api request may present no key and then reaches local
// model servers only.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// PeerNeed is the least the window asks of a loopback peer: user, process and
// path bound to the process that opened the connection.
var PeerNeed = identity.Need{User: identity.ProofBound, Process: identity.ProofBound, Path: identity.ProofBound}

// MaxBodyBytes is the size of one chat@1 control frame: a body within it is
// read without counting, and one past it counts against its caller's share.
const MaxBodyBytes = 1 << 20

// Key outcome words a KeyCheck returns.
const (
	KeyVerified     = "verified"
	KeyUnknown      = "unknown"
	KeyRevoked      = "revoked"
	KeyWrongProgram = "wrong_program"
	KeyUnavailable  = "unavailable"
)

// Transcriber is the optional transcription profile on the same endpoint.
type Transcriber interface {
	StartTranscription(context.Context, inference.Subject, wire.TranscriptionRequest) wire.Admission
	ObserveTranscription(context.Context, inference.Subject, string, int64, int64, int64, int64) wire.DeltaPage
	CancelTranscription(context.Context, inference.Subject, string) wire.Cancellation
}

type SpeechSynthesizer interface {
	StartSpeech(context.Context, inference.Subject, wire.SpeechRequest) wire.Admission
	ObserveSpeech(context.Context, inference.Subject, string, int64, int64, int64, int64) wire.DeltaPage
	CancelSpeech(context.Context, inference.Subject, string) wire.Cancellation
}

type ImageGenerator interface {
	StartImage(context.Context, inference.Subject, wire.ImageRequest) wire.Admission
	ObserveImage(context.Context, inference.Subject, string, int64, int64, int64, int64) wire.DeltaPage
	CancelImage(context.Context, inference.Subject, string) wire.Cancellation
}

// LiveProvider is the service-owned live voice profile exposed through the
// compatibility window. The browser-facing WebSocket remains a gateway wire;
// provider state and upstream transport stay behind these native calls.
type LiveProvider interface {
	// PreflightLive decides host routing, wire support and
	// abstraction.inference/complete for the request's model, admitting
	// nothing. The window calls it before it completes the upgrade.
	PreflightLive(context.Context, inference.Subject, wire.LiveRequest) wire.Admission
	StartLive(context.Context, inference.Subject, wire.LiveRequest) wire.Admission
	AppendLive(context.Context, inference.Subject, string, int64, []byte) wire.LiveInputResult
	ObserveLive(context.Context, inference.Subject, string, int64, int64, int64, int64) wire.DeltaPage
	CommitLive(context.Context, inference.Subject, string) wire.LiveInputResult
	CancelLive(context.Context, inference.Subject, string) wire.Cancellation
}

// ContentWriter authorizes content.write for subject and stores verified bytes
// under digest. The provider separately authorizes content.read during Start.
type ContentWriter func(context.Context, inference.Subject, string, []byte) inference.ContentOutcome

// ContentReader authorizes content.read for subject and resolves complete bytes.
type ContentReader func(context.Context, inference.Subject, string, int64) ([]byte, inference.ContentOutcome)

// Grant is what a presented key lets the window ask for (INF-W5): the hosted
// credential name a minted key's requests may spend under, or none for
// local-only. Declared is a placeholder key's grant: chat and messages reach
// hosted model servers under the credential each server declares, and
// abstraction.credentials/apply for the bound program decides every use.
type Grant struct {
	Credential string
	Declared   bool
}

// KeyCheck verifies a presented key for the bound subject and returns a Key*
// outcome word. A key minted for another program is KeyWrongProgram.
type KeyCheck func(ctx context.Context, subject inference.Subject, key string) (Grant, string)

// Bound is a connection's bound peer.
type Bound interface {
	Subject() inference.Subject
	Rung() string
	// Peer is the identity evidence Subject was bound from, code included,
	// or nil when the binder kept none.
	Peer() *identity.Peer
	// Recheck returns an error once the connection no longer answers for the
	// peer it was bound to.
	Recheck() error
	Close() error
}

// Binder binds the peer of an accepted connection. It runs before any byte is
// read.
type Binder func(c net.Conn, acceptedAt time.Time) (Bound, error)

// Config composes a window. Chat, Keys and Account are required.
type Config struct {
	Chat Chat
	Keys KeyCheck
	// Account is the runtime's account; a peer of another account is refused.
	Account string
	// Models lists the names the window reports for subject. It also supplies
	// /v1/models when OpenAIModels is nil. An error says the list is not
	// ready; the window answers it as such and lists nothing.
	Models func(ctx context.Context, subject inference.Subject) ([]string, error)
	// OpenAIModels supplies the names for /v1/models in either response envelope.
	OpenAIModels func(ctx context.Context, subject inference.Subject) ([]string, error)
	// Families reads the router's latest model reading. The /api routes
	// report each name Models lists with its family, capabilities and
	// context length from it; nil reports the names alone.
	Families func(ctx context.Context) []router.Family
	// Hosts reads the router's latest host reading. /api/ps reports the
	// residents among the names Models lists from it; nil reports none.
	Hosts        func(ctx context.Context) []router.HostState
	StoreContent ContentWriter
	ReadContent  ContentReader
	// StageInput stores a chat's inputs as its body arrives: the lists that
	// close past one frame, long texts and pictures. Nil keeps a chat body
	// whole and stores its pictures through StoreContent at Start.
	StageInput InputStager
	// Requests counts large bodies. The runtime passes its provider's table,
	// which its native endpoints share; nil counts in a table of the
	// window's own.
	Requests *listen.RequestTable
	// Bind replaces the socket-owner binding, for tests.
	Bind Binder
	// Record receives one record per window refusal before admission. Admitted
	// and refused requests are recorded by the provider.
	Record  func(inference.Record)
	OnError func(error)
	// Await holds a call whose refusal admitted first-use questions
	// (INF-W10): chat, messages, images, speech, transcription and
	// embeddings alike. It returns true once a rights change permits what one of
	// the questions asked, and false when every question was answered
	// otherwise or ctx ended. Nil answers every refusal at once.
	Await func(ctx context.Context, subject inference.Subject, questions []string) bool
	// QuestionWait bounds how long one call is held for its questions;
	// zero is DefaultQuestionWait.
	QuestionWait time.Duration
	// ExtensionOrigins reads the browser extension origins the person added
	// (operator@1 SetOllama). A request to an /api route, or to /, that
	// carries exactly one of them as its Origin is answered as the bound
	// browser program, with the origin attached to the call
	// (inference.WithExtension). Every other Origin is refused. Nil admits
	// none.
	ExtensionOrigins func() []string
	// APIOnly limits the window to the /api routes, HEAD / and GET /. The
	// standard-port window (port 11434) is one.
	APIOnly bool
	// Log receives the window's one line when the machine cannot bind IPv6
	// loopback and the window serves 127.0.0.1 alone. Nil writes nothing.
	Log func(line string)
	// Pending returns which of a refusal's questions are still pending about
	// subject when the hold ends; the refusal names each as
	// rights:question_pending:<id> after its grant words (INF-W11). Nil names
	// none.
	Pending func(ctx context.Context, subject inference.Subject, questions []string) []string
}

// DefaultQuestionWait is how long the window holds a call open for the
// first-use questions its refusal admitted (INF-W10): the one 40 s wait every
// OA call that waits on the person uses (backlog/RIGHTS-FLOW.md, Wait policy).
// The person's asks.answer_wait setting, carried as
// PendingQuestion.answer_wait_ms, replaces it once the window reads it.
const DefaultQuestionWait = 40 * time.Second

// maxQuestionRounds bounds the admissions one held call makes: one question
// per right a call needs (complete on the server, then the credential's use)
// and a retry after each answer.
const maxQuestionRounds = 4

// Window is a listening gateway window. It listens on 127.0.0.1 first and
// on [::1] at the same port.
type Window struct {
	cfg       Config
	listeners []net.Listener
	server    *http.Server
	once      sync.Once
	cancel    context.CancelFunc
	liveMu    sync.Mutex
	live      map[*liveWindowSession]struct{}
	closed    bool
	work      sync.WaitGroup
	// served is the model-server API the window speaks under its prefix.
	served servedProtocol
	// echo keeps reasoning seals for clients that cannot carry them.
	echo sealEcho
	// unreclaim ends echo's claim on room in cfg.Requests.
	unreclaim func()
	// bodyPace is how long a counted body may take for each listen.DefaultMaxFrame.
	bodyPace time.Duration
}

// Listen opens the window on address, which must name 127.0.0.1 and a port.
// The window holds that port on 127.0.0.1 and on [::1] and serves both
// alike; a machine that cannot bind IPv6 loopback at all is served on
// 127.0.0.1 alone, with one line to cfg.Log. Another program on either
// address keeps the window closed, and the error names it.
func Listen(address string, cfg Config) (*Window, error) {
	if cfg.Chat == nil || cfg.Keys == nil || cfg.Account == "" {
		return nil, errors.New("gateway: chat provider, key check and account required")
	}
	host, port, err := net.SplitHostPort(address)
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || host != "127.0.0.1" || n < 0 || n > 65535 {
		return nil, fmt.Errorf("gateway: %q is not 127.0.0.1:<port>; the window listens on loopback at 127.0.0.1:<port> and [::1]:<port>", address)
	}
	if cfg.Requests == nil {
		cfg.Requests = listen.NewRequestTable()
	}
	if cfg.Bind == nil {
		account := cfg.Account
		cfg.Bind = func(c net.Conn, at time.Time) (Bound, error) { return BindLoopback(c, at, account) }
	}
	listeners, missing, err := listenLoopbacks(n)
	if err != nil {
		return nil, err
	}
	if missing != nil && cfg.Log != nil {
		cfg.Log(fmt.Sprintf("gateway: %s serves 127.0.0.1 alone: this machine cannot bind IPv6 loopback [::1] (%v)", listeners[0].Addr(), missing))
	}
	requests, cancel := context.WithCancel(context.Background())
	w := &Window{cfg: cfg, cancel: cancel, bodyPace: bodyPace, served: windowProtocol}
	w.echo.table = cfg.Requests
	w.unreclaim = cfg.Requests.AddReclaimer(w.echo.reclaim)
	for _, l := range listeners {
		w.listeners = append(w.listeners, &boundListener{Listener: l, window: w})
	}
	w.server = &http.Server{Handler: http.HandlerFunc(w.serveHTTP), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return requests },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if b, ok := c.(*boundConn); ok {
				return context.WithValue(ctx, boundKey{}, b)
			}
			return ctx
		}}
	return w, nil
}

// Addr is the listening address on 127.0.0.1.
func (w *Window) Addr() net.Addr { return w.listeners[0].Addr() }

// Serve accepts connections on both loopback addresses until Close or ctx
// ends. When either address stops accepting, the window closes: neither
// address is served alone, and neither port is let go while the other is
// held. Serve joins connection binding and all admitted handlers before it
// returns.
func (w *Window) Serve(ctx context.Context) error {
	//unchecked: best-effort shutdown triggered asynchronously by context cancellation; Serve already returns its own error and has no way to receive a second one from this later callback
	stop := context.AfterFunc(ctx, func() { w.Close() })
	defer stop()
	served := make(chan error, len(w.listeners))
	for _, l := range w.listeners {
		go func(l net.Listener) {
			err := w.server.Serve(l)
			//unchecked: the window closes because one address stopped accepting; that address's own error is the one Serve returns
			w.Close()
			served <- err
		}(l)
	}
	var first error
	for range w.listeners {
		if err := <-served; first == nil && err != nil && !errors.Is(err, http.ErrServerClosed) {
			first = err
		}
	}
	w.work.Wait()
	return first
}

// Close stops accepting, cancels requests and closes the connections. Serve
// owns the wait for admitted work to end.
func (w *Window) Close() error {
	var err error
	w.once.Do(func() {
		w.liveMu.Lock()
		w.closed = true
		sessions := make([]*liveWindowSession, 0, len(w.live))
		for session := range w.live {
			sessions = append(sessions, session)
		}
		w.liveMu.Unlock()
		w.cancel()
		w.unreclaim()
		w.echo.forgetAll()
		for _, session := range sessions {
			session.interrupt()
		}
		err = w.server.Close()
		// The server closes only a listener its Serve has reached. Closing
		// each here as well frees the port on both addresses when Close
		// returns, ready for the next Listen on the same port.
		for _, l := range w.listeners {
			if lerr := l.Close(); lerr != nil && !errors.Is(lerr, net.ErrClosed) && err == nil {
				err = lerr
			}
		}
	})
	return err
}

// admit counts work under the same lock Close uses to seal admission.
func (w *Window) admit() bool {
	w.liveMu.Lock()
	defer w.liveMu.Unlock()
	if w.closed {
		return false
	}
	w.work.Add(1)
	return true
}

func (w *Window) record(r inference.Record) {
	r.Route = inference.RouteWindow
	if w.cfg.Record != nil {
		w.cfg.Record(r)
	}
}

func (w *Window) report(err error) {
	if err != nil && w.cfg.OnError != nil {
		w.cfg.OnError(err)
	}
}

type boundKey struct{}

// boundConn is an accepted connection whose peer is bound once, on first use:
// its first Read, or the handler's first call to bound. Both run in the
// connection's own goroutine, so one program's code verification never holds
// the accept loop, and no byte is read before the peer is bound.
type boundConn struct {
	net.Conn
	window     *Window
	acceptedAt time.Time
	bindOnce   sync.Once

	mu       sync.Mutex
	b        Bound
	bindErr  error
	closed   bool
	closeErr error
}

// bound binds the connection's peer on first use and returns the binding or
// the reason it failed. A failed binding has been recorded and answered 403.
func (c *boundConn) bound() (Bound, error) {
	c.bindOnce.Do(c.bind)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b, c.bindErr
}

func (c *boundConn) bind() {
	if !c.window.admit() {
		c.mu.Lock()
		c.bindErr = net.ErrClosed
		c.mu.Unlock()
		return
	}
	defer c.window.work.Done()
	b, err := c.window.cfg.Bind(c.Conn, c.acceptedAt)
	c.mu.Lock()
	closed := c.closed
	switch {
	case closed && err == nil:
		c.bindErr = net.ErrClosed
	case closed:
		c.bindErr = err
	default:
		c.b, c.bindErr = b, err
	}
	c.mu.Unlock()
	switch {
	case closed && b != nil:
		//unchecked: release of a binding that finished after the connection was closed; nothing is left to report it to
		b.Close()
	case closed:
	case err != nil:
		word := BindingWord(err)
		c.window.record(inference.Record{Rung: identity.TransportLoopback + "/" + runtime.GOOS + " unbound", Outcome: wire.ReplyOutcomeForbidden.String(), Reason: "binding:" + word})
		refuseConnection(c.Conn, word, err)
	}
}

// Read binds the peer before the first byte is read. A failed binding has
// already been answered; it reads as a failed read, which net/http closes
// without writing a reply of its own.
func (c *boundConn) Read(p []byte) (int, error) {
	if _, err := c.bound(); err != nil {
		return 0, &net.OpError{Op: "read", Net: "tcp", Source: c.LocalAddr(), Addr: c.RemoteAddr(), Err: err}
	}
	return c.Conn.Read(p)
}

func (c *boundConn) Close() error {
	c.mu.Lock()
	if c.closed {
		defer c.mu.Unlock()
		return c.closeErr
	}
	c.closed = true
	b := c.b
	c.mu.Unlock()
	var err error
	if b != nil {
		err = b.Close()
	}
	err = errors.Join(err, c.Conn.Close())
	c.mu.Lock()
	c.closeErr = err
	c.mu.Unlock()
	return err
}

// boundListener hands each accepted connection to net/http at once, wrapped so
// that its peer is bound before net/http reads from it. A connection whose peer
// cannot be bound is answered 403 and closed without reading its request.
type boundListener struct {
	net.Listener
	window *Window
}

func (l *boundListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &boundConn{Conn: c, window: l.window, acceptedAt: time.Now()}, nil
}

// refuseConnection answers before reading. Closing a socket that holds
// unread bytes resets it on Windows, and the reset can reach the peer ahead
// of the answer: the window ends its side of the stream first and reads what
// the peer already sent, up to one frame, before it closes.
func refuseConnection(c net.Conn, word string, cause error) {
	//unchecked: errorBody returns a map of plain strings; json.Marshal on plain data types cannot fail
	body, _ := json.Marshal(errorBody(http.StatusForbidden, "forbidden", "the window could not bind the program on this connection ("+word+"): "+cause.Error()))
	//unchecked: one deadline bounds the best-effort refusal write and the drain after it; this helper returns nothing and there is no caller left to report a failed deadline to
	c.SetDeadline(time.Now().Add(time.Second))
	//unchecked: best-effort raw refusal write before closing; this helper returns nothing and there is no caller left to report a failed write to
	fmt.Fprintf(c, "HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	if half, ok := c.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
		//unchecked: what the peer sent is discarded; a read error ends the drain
		io.CopyN(io.Discard, c, int64(chatFrame))
	}
	//unchecked: best-effort close after the refusal write; this helper returns nothing and there is no caller left to report the failure to
	c.Close()
}

// BindingWord names a binding failure in an audit reason.
func BindingWord(err error) string {
	switch {
	case errors.Is(err, identity.ErrPeerMoved):
		return "peer_moved"
	case errors.Is(err, identity.ErrPeerGone):
		return "peer_gone"
	case errors.Is(err, identity.ErrRemotePeer):
		return "remote_peer"
	case errors.Is(err, identity.ErrNoBinding):
		return "no_binding"
	case errors.Is(err, identity.ErrLowIntegrity):
		// Ruling 40: a low-integrity Windows caller is proven to its user
		// only, and the window needs its program.
		return "low_integrity"
	case errors.Is(err, identity.ErrNotProven):
		return "not_proven"
	case errors.Is(err, errOtherAccount):
		return "other_account"
	}
	return "unbound"
}

var errOtherAccount = errors.New("gateway: the peer runs as another account")

// clock is the time a binding's evidence lifetime is measured against; tests
// replace it.
var clock = time.Now

type loopbackBound struct {
	conn       net.Conn
	acceptedAt time.Time

	mu      sync.Mutex
	closed  bool
	binding *identity.Binding
	peer    *identity.Peer
	newest  atomic.Pointer[loopbackGeneration]
	subject inference.Subject
	rung    string
	// servedUnchecked: the current binding, whose code check could not be
	// performed, has served its one exchange.
	servedUnchecked bool
}

type loopbackGeneration struct {
	peer    *identity.Peer
	expires time.Time
}

// Subject is fixed at bind time; a re-verification that names another subject
// is refused.
func (b *loopbackBound) Subject() inference.Subject { return b.subject }

func (b *loopbackBound) Rung() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rung
}

func (b *loopbackBound) Peer() *identity.Peer {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peer
}

// Close releases the binding; the lock keeps it from racing a Recheck that
// reads or replaces it.
func (b *loopbackBound) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.newest.Store(nil)
	return b.binding.Close()
}

// Recheck confirms the connection still answers for its peer. Once the
// binding's evidence has outlived its lifetime (identity ID-W2: a code verdict
// is reused for five minutes), the peer is bound again through the identity
// layer before the next decision, and the new binding must name the same
// subject.
func (b *loopbackBound) Recheck() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	current, err := b.binding.Peer()
	if err != nil {
		b.newest.Store(nil)
		return err
	}
	until := b.binding.EvidenceValidUntil()
	stale := !until.IsZero() && !clock().Before(until)
	if current.CodeUnavailable() {
		// A code check that could not be performed serves one exchange;
		// the next one binds the peer again.
		stale = stale || b.servedUnchecked
		b.servedUnchecked = true
	}
	if !stale {
		return nil
	}
	fresh, err := identity.BindLoopback(b.conn, &identity.Options{ConnectedAt: b.acceptedAt})
	if err != nil {
		b.newest.Store(nil)
		return err
	}
	peer, subject, rung, err := subjectOf(fresh)
	if err == nil && subject != b.subject {
		err = fmt.Errorf("%w: the connection now answers for %s", identity.ErrPeerMoved, subject.Program)
	}
	if err != nil {
		b.newest.Store(nil)
		//unchecked: cleanup of a binding this recheck is abandoning before returning the more specific error
		fresh.Close()
		return err
	}
	prior := b.binding
	b.binding, b.peer, b.rung = fresh, peer, rung
	b.servedUnchecked = false
	b.newest.Store(&loopbackGeneration{peer: peer, expires: fresh.EvidenceValidUntil()})
	//unchecked: release of the binding this recheck replaced; the connection answers through the fresh one from here on
	prior.Close()
	return nil
}

// BindLoopback binds c's peer through the socket-owner table and requires
// PeerNeed and account. It verifies the peer's code signature as the native
// pipe does: a first-use question the window's refusal admits names the
// publisher from it (ASK-A6). A process's verdict is reused for five minutes
// by its later connections (identity ID-W2), and Recheck verifies a
// connection again once its verdict is older than that.
func BindLoopback(c net.Conn, at time.Time, account string) (Bound, error) {
	b, err := identity.BindLoopback(c, &identity.Options{ConnectedAt: at})
	if err != nil {
		return nil, err
	}
	peer, subject, rung, err := subjectOf(b)
	if err != nil {
		//unchecked: cleanup of a binding this function is abandoning before returning subjectOf's more specific error
		b.Close()
		return nil, err
	}
	if subject.Account != account {
		//unchecked: cleanup of a binding this function is abandoning before returning the more specific errOtherAccount
		b.Close()
		return nil, errOtherAccount
	}
	bound := &loopbackBound{conn: c, acceptedAt: at, binding: b, peer: peer, subject: subject, rung: rung}
	bound.newest.Store(&loopbackGeneration{peer: peer, expires: b.EvidenceValidUntil()})
	return bound, nil
}

func subjectOf(b *identity.Binding) (*identity.Peer, inference.Subject, string, error) {
	peer, err := b.Peer()
	if err != nil {
		return nil, inference.Subject{}, "", err
	}
	subject, err := LoopbackSubject(peer)
	if err != nil {
		return nil, inference.Subject{}, peer.Rung(), err
	}
	return peer, subject, peer.Rung(), nil
}

// LoopbackSubject is the subject the window binds from a loopback peer: its
// account and program, which PeerNeed requires at bound (identity.SubjectOf).
func LoopbackSubject(peer *identity.Peer) (inference.Subject, error) {
	s, err := identity.SubjectOf(peer, PeerNeed)
	if err != nil {
		return inference.Subject{}, err
	}
	return inference.Subject{Account: s.Account, Program: s.Program}, nil
}

// routed is ctx for one of b's provider calls: the window route and rung for
// the audit, and the peer b was bound from for the rights decision
// (inference.WithPeer).
func routed(ctx context.Context, b Bound) context.Context {
	return inference.WithPeer(inference.WithRoute(ctx, inference.RouteWindow, b.Rung()), b.Peer())
}

// wireKind is the vendor wire a request path speaks.
type wireKind int

const (
	wireOpenAI wireKind = iota
	wireAnthropic
)

// presentedKey reads the key an OpenAI client sends as a bearer token or an
// Anthropic client sends as x-api-key.
func presentedKey(r *http.Request) string {
	if key := r.Header.Get("X-Api-Key"); key != "" {
		return key
	}
	if auth := r.Header.Get("Authorization"); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

// embeds reports whether the provider serves embeddings.
func (w *Window) embeds() bool {
	_, ok := w.cfg.Chat.(Embedder)
	return ok
}

func (w *Window) transcribes() bool {
	_, ok := w.cfg.Chat.(Transcriber)
	return ok && w.cfg.StoreContent != nil
}

func (w *Window) speaks() bool { _, ok := w.cfg.Chat.(SpeechSynthesizer); return ok }
func (w *Window) images() bool {
	_, ok := w.cfg.Chat.(ImageGenerator)
	return ok && w.cfg.ReadContent != nil
}
func (w *Window) lives() bool { _, ok := w.cfg.Chat.(LiveProvider); return ok }

type verifiedKeyContext struct{}

// serveHTTP checks the binding, the route and the key before the body is read.
func (w *Window) serveHTTP(rw http.ResponseWriter, r *http.Request) {
	// A served protocol's route answers in its error shape.
	apiRoute := w.owns(r)
	answer := func(status int, word, message string) {
		if apiRoute {
			w.protocol().writeError(rw, status, message)
			return
		}
		writeError(rw, status, word, message)
	}
	if !w.admit() {
		rw.Header().Set("Connection", "close")
		answer(http.StatusServiceUnavailable, "unavailable", "the gateway window is closing")
		return
	}
	defer w.work.Done()
	conn, _ := r.Context().Value(boundKey{}).(*boundConn)
	if conn == nil {
		writeError(rw, http.StatusForbidden, "forbidden", "unbound connection")
		return
	}
	b, err := conn.bound()
	if err != nil {
		word := BindingWord(err)
		rw.Header().Set("Connection", "close")
		writeError(rw, http.StatusForbidden, "forbidden", "the window could not bind the program on this connection ("+word+"): "+err.Error())
		return
	}
	subject := b.Subject()
	refuse := func(status int, word, reason, message string) {
		w.record(inference.Record{Rung: b.Rung(), Account: subject.Account, Program: subject.Program, Outcome: word, Reason: reason})
		rw.Header().Set("Connection", "close")
		answer(status, word, message)
	}
	if err := b.Recheck(); err != nil {
		refuse(http.StatusForbidden, "forbidden", "binding:"+BindingWord(err), "the connection no longer answers for the program that opened it: "+err.Error())
		return
	}
	// Ruling F's guards (rulings 2026-11-22 F, 2026-11-24 item 39) on every
	// route, before its key and body are read: a browser page is refused by
	// the Origin its browser sends, and a page reached through a rebound name
	// by its Host. A page on a rebound name may set any header, the key
	// included. An /api route, and /, also answer a browser extension
	// whose exact origin the person added; a web origin is always refused.
	root := r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead)
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		if len(origins) != 1 || !(apiRoute || root) || !w.extensionAdmitted(origins[0]) {
			refuse(http.StatusForbidden, "forbidden", "window:origin", "the window does not answer web pages; a request with an Origin header is refused unless it is a browser extension added in OpenAbstractions")
			return
		}
		r = r.WithContext(inference.WithExtension(r.Context(), inference.BrowserExtension{Origin: origins[0]}))
	}
	if !loopbackHost(r.Host) {
		refuse(http.StatusForbidden, "forbidden", "window:host", "the window answers 127.0.0.1, [::1] and localhost only")
		return
	}
	if root {
		w.protocol().liveness(rw)
		return
	}
	if w.cfg.APIOnly && !apiRoute {
		rw.Header().Set("Connection", "close")
		w.protocol().onlyRefusal(rw)
		return
	}
	if apiRoute && w.protocol().catalogPath(r.URL.Path) {
		answer(http.StatusBadRequest, "unsupported", "Add models in OpenAbstractions' Catalog")
		return
	}
	var route func(http.ResponseWriter, *http.Request, Bound, Grant)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		route = w.openAIChat
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		route = w.anthropicMessages
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		route = w.models
	case r.Method == http.MethodPost && r.URL.Path == "/v1/embeddings" && w.embeds():
		route = w.openAIEmbeddings
	case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/transcriptions" && w.transcribes():
		route = w.openAITranscription
	case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech" && w.speaks():
		route = w.openAISpeech
	case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations" && w.images():
		route = w.openAIImageGeneration
	case r.Method == http.MethodPost && r.URL.Path == "/v1/images/edits" && w.images() && w.cfg.StoreContent != nil:
		route = w.openAIImageEdit
	case r.Method == http.MethodGet && r.URL.Path == "/v1/realtime" && w.lives():
		route = w.openAIRealtime
	case apiRoute && w.protocol().route(w, r.Method, r.URL.Path) != nil:
		route = w.protocol().route(w, r.Method, r.URL.Path)
	default:
		rw.Header().Set("Connection", "close")
		answer(http.StatusNotFound, "not_found", "the window serves POST /v1/chat/completions, POST /v1/messages, POST /v1/embeddings, POST /v1/audio/transcriptions, POST /v1/audio/speech, POST /v1/images/generations, POST /v1/images/edits, GET /v1/realtime, GET /v1/models, and "+w.protocol().routeList())
		return
	}
	held := &requestHold{}
	defer func() { held.keep()() }()
	r = r.WithContext(context.WithValue(r.Context(), requestHoldContext{}, held))
	key := presentedKey(r)
	if key == "" && apiRoute {
		// /api clients send no key. The bound program reaches local model
		// servers only, under its own rights.
		route(rw, r, b, Grant{})
		return
	}
	if key == "" {
		refuse(http.StatusUnauthorized, "forbidden", "key:missing", "a key is required: any non-empty text, or a gateway key from openabstractions inference key issue --for <program>")
		return
	}
	grant, word := w.cfg.Keys(r.Context(), subject, key)
	switch word {
	case KeyVerified:
	case KeyWrongProgram:
		refuse(http.StatusForbidden, "forbidden", "key:"+word, "this key was issued to another program")
		return
	case KeyUnavailable:
		refuse(http.StatusServiceUnavailable, "unavailable", "key:"+word, "the key could not be verified")
		return
	default:
		refuse(http.StatusUnauthorized, "forbidden", "key:"+word, "the key is not a local key issued to this program")
		return
	}
	route(rw, r.WithContext(context.WithValue(r.Context(), verifiedKeyContext{}, key)), b, grant)
}

// extensionAdmitted reports whether origin is exactly one of the extension
// origins the person added, and itself an extension origin.
func (w *Window) extensionAdmitted(origin string) bool {
	if w.cfg.ExtensionOrigins == nil || !IsExtensionOrigin(origin) {
		return false
	}
	return slices.Contains(w.cfg.ExtensionOrigins(), origin)
}

// chromeExtensionID is a Chromium extension id: 32 letters a to p.
var chromeExtensionID = regexp.MustCompile(`^[a-p]{32}$`)

// firefoxExtensionUUID is a Firefox extension's per-profile internal UUID,
// lowercase.
var firefoxExtensionUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsExtensionOrigin reports whether origin is exactly one browser extension
// origin, chrome-extension://<id> or moz-extension://<uuid>, with no path,
// port or wildcard (ruling 39, 3).
func IsExtensionOrigin(origin string) bool {
	if id, ok := strings.CutPrefix(origin, "chrome-extension://"); ok {
		return chromeExtensionID.MatchString(id)
	}
	if uuid, ok := strings.CutPrefix(origin, "moz-extension://"); ok {
		return firefoxExtensionUUID.MatchString(uuid)
	}
	return false
}

func (w *Window) models(rw http.ResponseWriter, r *http.Request, b Bound, _ Grant) {
	var names []string
	list := w.cfg.OpenAIModels
	if list == nil {
		list = w.cfg.Models
	}
	if list != nil {
		var err error
		if names, err = list(r.Context(), b.Subject()); err != nil {
			writeError(rw, http.StatusServiceUnavailable, modelListNotReady, modelListNotReadyMessage(err))
			return
		}
	}
	rw.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Anthropic-Version") != "" {
		data := make([]map[string]any, 0, len(names))
		for _, name := range names {
			data = append(data, map[string]any{"type": "model", "id": name, "display_name": name, "created_at": "1970-01-01T00:00:00Z"})
		}
		out := map[string]any{"data": data, "has_more": false, "first_id": nil, "last_id": nil}
		if len(names) > 0 {
			out["first_id"], out["last_id"] = names[0], names[len(names)-1]
		}
		//unchecked: terminal write of the response; headers and status are already committed and this package has no logger to report a write failure to (matches writeError and the other Encode calls in this package)
		json.NewEncoder(rw).Encode(out)
		return
	}
	data := make([]map[string]any, 0, len(names))
	for _, name := range names {
		data = append(data, map[string]any{"id": name, "object": "model", "created": 0, "owned_by": "openabstractions"})
	}
	//unchecked: terminal write of the response; headers and status are already committed and this package has no logger to report a write failure to (matches writeError and the other Encode calls in this package)
	json.NewEncoder(rw).Encode(map[string]any{"object": "list", "data": data})
}

// readBody reads a request body within the caller's share after the key
// was verified, and rechecks the binding before anything is admitted. A body
// past one frame counts against the share as it arrives; the host's own
// limits on what it carries pass through.
func (w *Window) readBody(rw http.ResponseWriter, r *http.Request, b Bound, into any) bool {
	return w.readBodyWithin(rw, r, b, into, w.bodyShare())
}

// readBodyWithin is readBody with its own bound, for a chat body that carries
// images.
func (w *Window) readBodyWithin(rw http.ResponseWriter, r *http.Request, b Bound, into any, limit int64) bool {
	// A served protocol's route answers in its error shape.
	answer := writeError
	if w.owns(r) {
		answer = func(rw http.ResponseWriter, status int, _, message string) {
			w.protocol().writeError(rw, status, message)
		}
	}
	body, err := w.readWeighed(rw, r, b, limit)
	if err == nil {
		err = json.NewDecoder(bytes.NewReader(body)).Decode(into)
	}
	if err != nil {
		if w.refuseSize(rw, r, limit, err, answer) {
			return false
		}
		answer(rw, http.StatusBadRequest, "invalid", fmt.Sprintf("the request body is not a JSON object within %d MiB: %s", limit>>20, err))
		return false
	}
	if err := b.Recheck(); err != nil {
		subject := b.Subject()
		w.record(inference.Record{Rung: b.Rung(), Account: subject.Account, Program: subject.Program, Outcome: "forbidden", Reason: "binding:" + BindingWord(err)})
		rw.Header().Set("Connection", "close")
		answer(rw, http.StatusForbidden, "forbidden", "the connection no longer answers for the program that opened it: "+err.Error())
		return false
	}
	return true
}

// startHeld admits one request of any profile through holdForQuestions. A
// refused admission's reason names each question still pending; a connection
// that stopped answering for its program is refused forbidden.
func (w *Window) startHeld(r *http.Request, ctx context.Context, b Bound, model, profile string, start func(context.Context) wire.Admission) wire.Admission {
	admission, _ := w.startStored(r, ctx, b, model, profile, nil, start)
	return admission
}

// storeRefusedReason is the reason of an upload the content store refused for
// want of a grant (INF-V1).
const storeRefusedReason = "content:write:forbidden"

// startStored is startHeld for a request whose input the window stores
// first. store and start run as one attempt inside one hold, so an upload
// refused for want of its input profile holds for the input question the
// store admitted, as a refused start holds for its own (INF-W10). When the
// last attempt stopped at the store, stored is the store's outcome and, for
// ContentForbidden, the admission's reason is storeRefusedReason followed by
// one rights:question_pending:<id> word for each question still pending
// (INF-W11). Otherwise stored is ContentResolved. A nil store stores nothing.
func (w *Window) startStored(r *http.Request, ctx context.Context, b Bound, model, profile string, store func(context.Context) inference.ContentOutcome, start func(context.Context) wire.Admission) (admission wire.Admission, stored inference.ContentOutcome) {
	reason, bound := w.holdForQuestions(r, ctx, b, model, profile, func(ctx context.Context) (bool, string) {
		stored = inference.ContentResolved
		if store != nil {
			if stored = store(ctx); stored != inference.ContentResolved {
				return stored == inference.ContentForbidden, storeRefusedReason
			}
		}
		admission = start(ctx)
		return admission.Outcome == wire.StartOutcomeNotPermitted || admission.Outcome == wire.StartOutcomeForbidden, admission.Reason
	})
	if !bound {
		return wire.Admission{Outcome: wire.StartOutcomeForbidden, Reason: reason}, inference.ContentResolved
	}
	if stored != inference.ContentResolved {
		return wire.Admission{Outcome: wire.StartOutcomeForbidden, Reason: reason}, stored
	}
	admission.Reason = reason
	return admission, stored
}

// holdForQuestions runs each attempt with the current connection and a fresh
// first-use collector. An attempt refused for want of a grant that admitted or
// found first-use questions holds the call open until they are answered or
// QuestionWait ends. A rights change that answered one runs attempt again
// (INF-W10).
// Every route that admits a request holds through it. It returns the last
// attempt's reason followed by one rights:question_pending:<id> word for each
// of its questions still pending about the caller (INF-W11). bound is false
// when the connection stopped answering for its program before a retry;
// reason is then that refusal's binding word. Nothing has been written to the
// client before it returns.
func (w *Window) holdForQuestions(r *http.Request, ctx context.Context, b Bound, model, profile string, attempt func(context.Context) (grantRefused bool, reason string)) (reason string, bound bool) {
	wait := w.cfg.QuestionWait
	if wait <= 0 {
		wait = DefaultQuestionWait
	}
	// The caller's own deadline ends the hold sooner (INF-W10).
	held, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for round := 1; ; round++ {
		attemptCtx := routed(ctx, b)
		asked := &inference.Asked{}
		refused, reason := attempt(inference.WithAsked(attemptCtx, asked))
		questions := asked.IDs()
		if refused {
			for _, word := range asked.Causes() {
				if !strings.Contains(" "+reason+" ", " "+word+" ") {
					reason = strings.TrimSpace(reason + " " + word)
				}
			}
		}
		if !refused || len(questions) == 0 {
			return reason, true
		}
		if w.cfg.Await == nil || round == maxQuestionRounds {
			return w.namePending(attemptCtx, b.Subject(), questions, reason), true
		}
		allowed := w.cfg.Await(held, b.Subject(), questions)
		// The connection must still answer for the program it was bound to
		// after the hold, before the call is admitted again or its refusal
		// names the pending questions (INF-W3).
		if err := b.Recheck(); err != nil {
			subject := b.Subject()
			reason := "binding:" + BindingWord(err)
			w.record(inference.Record{Profile: profile, Rung: b.Rung(), Account: subject.Account, Program: subject.Program, Model: model, Outcome: "forbidden", Reason: reason})
			return reason, false
		}
		if !allowed {
			return w.namePending(routed(ctx, b), b.Subject(), questions, reason), true
		}
	}
}

// namePending appends one rights:question_pending:<id> word to a refusal
// reason for each of its questions still pending about subject (INF-W11).
func (w *Window) namePending(ctx context.Context, subject inference.Subject, questions []string, reason string) string {
	if w.cfg.Pending == nil || len(questions) == 0 {
		return reason
	}
	for _, id := range w.cfg.Pending(ctx, subject, questions) {
		word := "rights:question_pending:" + id
		if id != "" && !strings.ContainsAny(id, " \t\r\n") && !slices.Contains(strings.Fields(reason), word) {
			reason += " " + word
		}
	}
	return reason
}

// refusal is the HTTP answer to a refused admission or a reply that ended
// other than completed (INF-W7). Every route answers through refusalOf.
// retryAfter, when set, is the Retry-After the provider named.
type refusal struct {
	status        int
	bodyStatus    int // HTTP status used for the established foreign body category.
	code, message string
	retryAfter    time.Duration
}

// overflowReason starts the reason of a reply the model server refused as
// larger than its context window (INF-Q7).
const overflowReason = "upstream:context_length_exceeded:"

// pairedPicturesReason, followed by the paired computer's name, is the reason
// of a chat with a picture that a paired computer before 0.9.1 cannot receive.
const pairedPicturesReason = "remote:pictures_unsupported:"

// pictureTooLarge answers a chat with one message or picture larger than the
// model's host or the caller's share takes.
var pictureTooLarge = refusal{status: http.StatusBadRequest, code: "invalid", message: "A message or picture in this chat is too large to send."}

// partTooLarge answers a chat the provider refused for the size of one tool
// call or one picture, in words that name it. A shorter conversation keeps
// that part, so it is no context overflow.
func partTooLarge(reason string) (refusal, bool) {
	if reason == "content:too-large" {
		return pictureTooLarge, true
	}
	if computer, found := strings.CutPrefix(reason, pairedPicturesReason); found {
		return refusal{status: http.StatusBadRequest, code: "unsupported",
			message: fmt.Sprintf("%s can't receive pictures from this computer yet. Update OpenAbstractions there.", computer)}, true
	}
	most, found := strings.CutPrefix(reason, "tool_call:too_large:")
	n, err := strconv.ParseUint(most, 10, 31)
	if !found || err != nil {
		return refusal{}, false
	}
	return refusal{status: http.StatusBadRequest, code: "invalid",
		message: fmt.Sprintf("This local model's engine takes tool calls of up to %d KiB. Ask for the file in smaller parts, or choose another model.", n>>10)}, true
}

// refusalOf answers outcome and its reason. A context overflow, under any
// outcome, is the client's own invalid request: 400 with the code context_length_exceeded
// that OpenAI-compatible and Anthropic clients read, and a message naming the
// window and the input when they are known.
func refusalOf(outcome, reason string) refusal {
	if window, input, ok := contextOverflow(reason); ok {
		return refusal{status: http.StatusBadRequest, code: "context_length_exceeded", message: overflowMessage(window, input)}
	}
	if reason == inference.DamagedPartWord {
		return refusal{status: http.StatusBadGateway, code: outcome, message: inference.DamagedModelSentence("")}
	}
	message := outcome
	if reason != "" {
		message += ": " + reason
	}
	status := http.StatusServiceUnavailable
	switch outcome {
	case "invalid", "unsupported", "unsupported_feature":
		status = http.StatusBadRequest
	case "not_permitted", "forbidden":
		status = http.StatusForbidden
	case "no_host":
		status = http.StatusNotFound
	case "budget_exceeded", "exhausted":
		status = http.StatusTooManyRequests
	case "refused":
		status = http.StatusBadGateway
	}
	return refusal{status: status, code: outcome, message: message}
}

// contextOverflow reads the window and the counted input from an INF-Q7
// reason, each 0 when unknown.
func contextOverflow(reason string) (window, input int64, ok bool) {
	rest, found := strings.CutPrefix(reason, overflowReason)
	if !found {
		return 0, 0, false
	}
	w, i, found := strings.Cut(rest, ":")
	if !found {
		return 0, 0, false
	}
	wn, werr := strconv.ParseUint(w, 10, 63)
	in, ierr := strconv.ParseUint(i, 10, 63)
	if werr != nil || ierr != nil {
		return 0, 0, false
	}
	return int64(wn), int64(in), true
}

// overflowMessage names what is known of a context overflow in words that
// agent clients' overflow classifiers also recognise.
func overflowMessage(window, input int64) string {
	const exceeds = "the request exceeds the context window"
	switch {
	case window > 0 && input > 0:
		return fmt.Sprintf("%s: the input is %d tokens and the context window is %d tokens", exceeds, input, window)
	case window > 0:
		return fmt.Sprintf("%s of %d tokens", exceeds, window)
	case input > 0:
		return fmt.Sprintf("%s: the input is %d tokens", exceeds, input)
	}
	return exceeds
}

// body is the error body of the refusal, readable by both wires.
func (f refusal) body() map[string]any {
	status := f.status
	if f.bodyStatus != 0 {
		status = f.bodyStatus
	}
	return errorBody(status, f.code, f.message)
}

// write answers the request with the refusal.
func (f refusal) write(rw http.ResponseWriter) {
	if f.retryAfter > 0 {
		rw.Header().Set("Retry-After", retryAfterHeader(f.retryAfter))
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(f.status)
	//unchecked: terminal write of the response; headers and status are already committed and this package has no logger to report a write failure to
	json.NewEncoder(rw).Encode(f.body())
}

func errorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	return "api_error"
}

// errorBody is readable by both wires: Anthropic reads type and error.type,
// OpenAI reads error.message and error.code.
func errorBody(status int, code, message string) map[string]any {
	return map[string]any{"type": "error", "error": map[string]any{"type": errorType(status), "message": message, "code": code}}
}

// modelListNotReady is the code of a model list that is not ready yet; the
// client asks again.
const modelListNotReady = "model_list_not_ready"

func modelListNotReadyMessage(err error) string {
	return "the model list isn't ready yet; ask again: " + err.Error()
}

func writeError(rw http.ResponseWriter, status int, code, message string) {
	refusal{status: status, code: code, message: message}.write(rw)
}
