package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// The @3 owned host uses OA length framing as a private custom MCP transport.
// External standard newline MCP is a separate binding; there is no fallback.
const ownedApplicationFrameLimit = 1 << 20

type ownedApplicationParams []byte

var errOwnedApplicationUncertain = errors.New("application host: delivery uncertain; session retired")

// errOwnedApplicationCatalogue is a call that crossed the application's
// notifications/tools/list_changed: the description it was checked against
// is no longer the served one. The session stays; the next call reads the
// description again (FAC-M17).
var errOwnedApplicationCatalogue = errors.New("application host: the application changed its commands")

// errOwnedApplicationVirtualized is a runtime whose profile view is
// virtualized: it starts no application host (FAC-M18).
var errOwnedApplicationVirtualized = errors.New("application host: virtualized runtime profile")

// errOwnedApplicationAbandoned is a command whose caller stopped waiting
// before the application answered. The session stays: its answer is read and
// dropped before the next call is sent.
var errOwnedApplicationAbandoned = errors.New("application host: the caller stopped waiting; the application still works on the command")

// A correlated error reply follows a sent request. The gateway maps this code
// to FAC-M32 command unknown/read unavailable; it never redispatches the call.
type ownedApplicationRPCError struct {
	code    int64
	message string
}

type ownedApplicationInvalidAnswer struct{ cause error }

func (e *ownedApplicationInvalidAnswer) Error() string { return "application host: invalid answer" }
func (e *ownedApplicationInvalidAnswer) Unwrap() error { return e.cause }

func (e *ownedApplicationRPCError) Error() string {
	return fmt.Sprintf("application host: answer:%d: %s", e.code, e.message)
}

// This value is supplied by the native launch owner, never by MCP metadata.
// The live guard must recheck its retained process, image and pipe association.
type ownedApplicationBinding struct {
	application, instance, account, desktop, runtimeEpoch, manifestRevision, imageCode string
	pid                                                                                int
	started                                                                            time.Time
	generation                                                                         uint32
}

type ownedApplicationRequestMatcher func(*identity.Binding, *identity.SealedResourceEvidence) (identity.Code, identity.Proof, error)
type ownedApplicationAnnounceAuthenticator func(context.Context, *identity.Peer, ownedApplicationRequestMatcher) (*identity.Peer, error)

type ownedApplicationMessage struct {
	frame []byte
	err   error
}

// A session owns only these pipe ends. It has no process termination operation.
// A single request is admitted at a time, bounding correlation state to one ID.
type ownedApplicationSession struct {
	// Set before the gateway publishes an agent's authenticated start.
	starter string
	// jobs records which caller started which App Model job of this
	// instance and sent which idempotency key (FAC-M34).
	jobs          applicationV3JobTable
	announceMu    sync.Mutex
	initialized   chan struct{}
	descriptionMu sync.Mutex
	description   *appmodel.Description
	// descriptionRead is the description read in progress that callers
	// arriving meanwhile share; descriptionMu guards it.
	descriptionRead *applicationV3DescriptionRead
	bindMu          sync.RWMutex
	binding         ownedApplicationBinding
	in              io.WriteCloser
	out             io.ReadCloser
	guard           func(context.Context, ownedApplicationBinding) error
	turn            chan struct{}
	messages        chan ownedApplicationMessage
	done            chan struct{}
	once            sync.Once
	release         func() error
	next            uint64
	protocol        string
	// catalogue counts the application's notifications/tools/list_changed.
	// A kept description is current while the count it was read at holds.
	// Context list changes need no count: contexts are read on every call,
	// and an Invocation names its context's epoch.
	catalogue atomic.Uint64
	// resourcesChanged runs on each notifications/resources/list_changed
	// the application sends: an agent integration's notice that its chats
	// changed.
	resourcesChanged atomic.Pointer[func()]
	// descriptionAt is the catalogue count the kept description was read at;
	// descriptionMu guards it with description.
	descriptionAt            uint64
	failure                  atomic.Pointer[ownedApplicationMessage]
	authenticateAnnouncement ownedApplicationAnnounceAuthenticator
	// launch is the tree every process of the owned launch runs in, nil
	// where the platform keeps none (application_owned_launch_job.go).
	launch *ownedLaunch
	// exited is set by the launch owner once it has waited for the owned
	// process's exit. A closed session whose process exited leaves nothing
	// running, and the next open may start the application again.
	exited atomic.Bool
	// abandoned holds the request ids whose callers stopped waiting, in
	// abandonedOrder; the reader drops a late answer to one of them. An
	// answer to a later request shows the handler alive and uncounts the
	// older ids, which stay remembered, at most ownedApplicationAbandonedKept,
	// to drop their late answers. abandonedMu guards both.
	abandonedMu    sync.Mutex
	abandoned      map[string]*ownedAbandonedCall
	abandonedOrder []string
	// abandonedRoom is the application's declared calls in flight, 0 where
	// none is declared yet.
	abandonedRoom atomic.Int32
	// written, when set, runs after a request's write returns and before its
	// result is reported. Tests use it to reach that instant.
	written func()
	// undeclared holds the served commands the kept declaration lacks that
	// the runtime has recorded for this instance (ruling 2026-11-24 item 33).
	// A session serves one manifest revision, so the set is per application,
	// instance, manifest generation and command.
	undeclaredMu sync.Mutex
	undeclared   map[string]bool
	// frameMu orders whole frame writes to in: the turn holder's and the
	// side calls' (application_owned_session_side.go).
	frameMu sync.Mutex
	// side holds the waiters of side calls by request id; sideNext numbers
	// them.
	sideMu   sync.Mutex
	side     map[string]chan ownedApplicationMessage
	sideNext uint64
}

// processExited marks the owned process as waited for, then closes the
// session. Only the launch owner that started the process calls it.
func (s *ownedApplicationSession) processExited() error {
	s.exited.Store(true)
	return s.Close()
}

func newOwnedApplicationSession(binding ownedApplicationBinding, in io.WriteCloser, out io.ReadCloser, guard func(context.Context, ownedApplicationBinding) error, release ...func() error) (*ownedApplicationSession, error) {
	if binding.started.IsZero() || binding.generation != 0 {
		return nil, errors.New("application host: incomplete owned process occurrence")
	}
	return newOwnedApplicationSessionState(binding, in, out, guard, nil, release...)
}

// Platform owners must establish the actual process occurrence before calling
// this shared state initializer. Authentication is installed before read starts.
func newOwnedApplicationSessionState(binding ownedApplicationBinding, in io.WriteCloser, out io.ReadCloser, guard func(context.Context, ownedApplicationBinding) error, authenticate ownedApplicationAnnounceAuthenticator, release ...func() error) (*ownedApplicationSession, error) {
	if in == nil || out == nil || guard == nil || binding.pid <= 0 || binding.application == "" || binding.account == "" || binding.desktop == "" || binding.runtimeEpoch == "" || binding.manifestRevision == "" || binding.imageCode == "" {
		return nil, errors.New("application host: incomplete owned binding")
	}
	s := &ownedApplicationSession{binding: binding, in: in, out: out, guard: guard, turn: make(chan struct{}, 1), messages: make(chan ownedApplicationMessage), done: make(chan struct{}), initialized: make(chan struct{}), authenticateAnnouncement: authenticate}
	if len(release) > 0 {
		s.release = release[0]
	}
	s.turn <- struct{}{}
	go s.read()
	return s, nil
}

func (s *ownedApplicationSession) bindingValue() ownedApplicationBinding {
	s.bindMu.RLock()
	defer s.bindMu.RUnlock()
	return s.binding
}

func (s *ownedApplicationSession) startedFor(c applicationV3Caller) bool {
	if s == nil || s.starter == "" || s.starter != c.subject.Program || c.peer == nil {
		return false
	}
	b := s.bindingValue()
	desktop, ok := applicationSession(c.peer)
	return ok && b.account == c.subject.Account && b.desktop == desktop
}

// The first authenticated empty-instance Announce returns the directory's handle.
// Binding freezes that returned handle before the application's Core is created.
// The process is already held by the launch owner. Program spelling alone is
// insufficient, and a pending channel cannot send application tools/call.
func (s *ownedApplicationSession) bindAnnouncedInstance(ctx context.Context, peer *identity.Peer, application, instance string, recheck func() error, matchers ...ownedApplicationRequestMatcher) (err error) {
	defer func() {
		if err != nil {
			log.Printf("applications: an announcement of %s did not bind the runtime's started helper pid %d, so its channel closes: %v", application, s.bindingValue().pid, err)
		}
	}()
	if peer == nil || recheck == nil || instance == "" || len(instance) > 128 || !utf8.ValidString(instance) {
		return errors.New("application host: unbound announcement")
	}
	if err := recheck(); err != nil {
		return err
	}
	var matcher ownedApplicationRequestMatcher
	if len(matchers) > 0 {
		matcher = matchers[0]
	}
	// The pinned process answers which process announced; the announcing
	// connection, which the kernel stamped and authenticate matched to that
	// process, answers its account and place.
	pinned, err := s.announcementPeer(ctx, peer, matcher)
	if err != nil {
		return err
	}
	if pinned == nil {
		return errors.New("application host: announcement identity unavailable")
	}
	process, err := pinned.Process.AtLeast(identity.ProofBound)
	if err != nil {
		return err
	}
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		return err
	}
	desktop, ok := applicationSession(peer)
	if !ok {
		return errors.New("application host: no bound desktop session")
	}
	b := s.bindingValue()
	if subject.Account != b.account || desktop != b.desktop || application != b.application || !s.matchesAnnouncementProcess(b, process) {
		return errors.New("application host: announcement from another process")
	}
	if err := s.guard(ctx, b); err != nil {
		return err
	}
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	if !sameOwnedApplicationProcessBinding(b, s.binding) {
		return errors.New("application host: owned binding changed")
	}
	b = s.binding
	if b.instance != "" && b.instance != instance {
		return errors.New("application host: instance already bound")
	}
	select {
	case <-s.done:
		return s.closedError()
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheck(); err != nil {
		return err
	}
	s.binding.instance = instance
	return nil
}

func (s *ownedApplicationSession) announcementPeer(ctx context.Context, peer *identity.Peer, matcher ownedApplicationRequestMatcher) (*identity.Peer, error) {
	if s.authenticateAnnouncement != nil {
		if matcher == nil {
			return nil, errors.New("application host: request matcher unavailable")
		}
		return s.authenticateAnnouncement(ctx, peer, matcher)
	}
	return peer, nil
}

func (s *ownedApplicationSession) matchesAnnouncementProcess(b ownedApplicationBinding, p identity.Process) bool {
	if p.Recycled || p.PID != b.pid {
		return false
	}
	if s.authenticateAnnouncement != nil {
		return b.generation != 0 && b.started.IsZero() && p.Generation == b.generation && p.StartTime.IsZero()
	}
	return b.generation == 0 && !p.StartTime.IsZero() && p.StartTime.Equal(b.started)
}

func sameOwnedApplicationProcessBinding(a, b ownedApplicationBinding) bool {
	// Instance is frozen by the session's one-time Announce transition. It is
	// not a kernel process attribute; all actual process/authority facts remain
	// exactly equal to the launch owner's immutable held binding.
	a.instance = ""
	b.instance = ""
	return a == b
}

func (s *ownedApplicationSession) Close() error {
	var err error
	s.once.Do(func() {
		close(s.done)
		err = errors.Join(s.in.Close(), s.out.Close())
		if s.release != nil {
			err = errors.Join(err, s.release())
		}
	})
	return err
}

func (s *ownedApplicationSession) read() {
	notifications := 0
	for {
		line, err := listen.ReadFrameFrom(s.out, ownedApplicationFrameLimit)
		if err == nil {
			err = ownedApplicationJSON(line)
			if err == nil {
				var notification struct {
					Version string          `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
					Method  string          `json:"method"`
					Result  json.RawMessage `json:"result"`
					Error   json.RawMessage `json:"error"`
				}
				err = json.Unmarshal(line, &notification)
				if err == nil && notification.Version == "2.0" && len(notification.ID) == 0 && notification.Method != "" && len(notification.Result) == 0 && len(notification.Error) == 0 {
					notifications++
					if notification.Method == "notifications/tools/list_changed" {
						s.catalogue.Add(1)
					}
					if notification.Method == "notifications/resources/list_changed" {
						if changed := s.resourcesChanged.Load(); changed != nil {
							(*changed)()
						}
					}
					if notifications <= 32 && notification.Method != "notifications/subscriptions/acknowledged" {
						continue
					}
					if notifications > 32 {
						err = errors.New("application host: notification budget exceeded")
					}
				}
			}
		}
		notifications = 0
		if err == nil && (s.answerSide(line) || s.dropAbandoned(line)) {
			continue
		}
		message := ownedApplicationMessage{frame: bytes.Clone(line), err: err}
		if err != nil {
			// A failure recorded first, as a retirement's reason, is kept:
			// the read error then is the closed pipe.
			s.failure.CompareAndSwap(nil, &message)
			s.Close()
			return
		}
		select {
		case s.messages <- message:
		case <-s.done:
			return
		}
	}
}

func (s *ownedApplicationSession) closedError() error {
	if terminal := s.failure.Load(); terminal != nil {
		return errors.Join(errOwnedApplicationUncertain, terminal.err)
	}
	return io.ErrClosedPipe
}

func (s *ownedApplicationSession) lock(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return s.closedError()
	case <-s.turn:
	}
	return nil
}

// retire records why the session ended, unless an earlier failure is
// recorded, and closes it.
func (s *ownedApplicationSession) retire(why string) {
	failure := ownedApplicationMessage{err: errors.New("application host: " + why)}
	s.failure.CompareAndSwap(nil, &failure)
	s.Close()
}

// ownedAbandonedCall is one abandoned request: seq is its number, counted
// whether no later request has been answered since.
type ownedAbandonedCall struct {
	seq     uint64
	counted bool
}

// ownedApplicationAbandonedKept bounds the abandoned ids kept to drop late
// answers.
const ownedApplicationAbandonedKept = 256

// abandonRoom is how many abandoned commands may stay unanswered beside a
// new one before a whole unanswered wait retires the session: the
// application's declared calls in flight, else 1.
func (s *ownedApplicationSession) abandonRoom() int {
	if n := s.abandonedRoom.Load(); n > 0 {
		return int(n)
	}
	return 1
}

// abandon records the outstanding request id as one whose answer the reader
// drops, tells the application with notifications/cancelled, and gives the
// turn back at once. Under the newest protocol an application sends no answer for a
// cancelled request; an older one answers, late or not at all. Each is
// served: a late answer is dropped by its id.
func (s *ownedApplicationSession) abandon(id string, cause error) error {
	s.abandonedMu.Lock()
	if s.abandoned == nil {
		s.abandoned = map[string]*ownedAbandonedCall{}
	}
	seq, _ := ownedRequestSeq(id)
	s.abandoned[id] = &ownedAbandonedCall{seq: seq, counted: true}
	s.abandonedOrder = append(s.abandonedOrder, id)
	for len(s.abandonedOrder) > ownedApplicationAbandonedKept {
		delete(s.abandoned, s.abandonedOrder[0])
		s.abandonedOrder = s.abandonedOrder[1:]
	}
	s.abandonedMu.Unlock()
	idJSON, _ := json.Marshal(id)
	note := []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":` + string(idJSON) + `}}`)
	go func() {
		if err := s.writeFrame(note); err != nil {
			select {
			case <-s.done:
				// The session ended first; its own reason stands.
			default:
				s.retire("the cancel of an abandoned command could not be written")
			}
		}
	}()
	return errors.Join(errOwnedApplicationAbandoned, cause)
}

// ownedRequestSeq reads the number of a request id the session wrote.
func ownedRequestSeq(id string) (uint64, bool) {
	digits, ok := strings.CutPrefix(id, "oa-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	return n, err == nil
}

// abandonedCount is how many abandoned commands are unanswered with no
// later request answered since.
func (s *ownedApplicationSession) abandonedCount() int {
	s.abandonedMu.Lock()
	defer s.abandonedMu.Unlock()
	n := 0
	for _, call := range s.abandoned {
		if call.counted {
			n++
		}
	}
	return n
}

// hungAfter reports whether a caller whose wait ended with err takes the
// application's handler as hung: its whole time limit passed and more
// abandoned commands than the room stay unanswered with nothing answered
// since. A caller that only cancelled never retires the session.
func (s *ownedApplicationSession) hungAfter(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) && s.abandonedCount() > s.abandonRoom()
}

// dropAbandoned reports whether frame answers an abandoned command, and
// forgets that command's id. An answer to any other request the session
// wrote uncounts the abandoned commands started before it.
func (s *ownedApplicationSession) dropAbandoned(frame []byte) bool {
	var reply struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(frame, &reply) != nil || len(reply.ID) == 0 || reply.Method != "" {
		return false
	}
	var id string
	if json.Unmarshal(reply.ID, &id) != nil {
		return false
	}
	s.abandonedMu.Lock()
	defer s.abandonedMu.Unlock()
	if _, ok := s.abandoned[id]; ok {
		delete(s.abandoned, id)
		s.abandonedOrder = slices.DeleteFunc(s.abandonedOrder, func(kept string) bool { return kept == id })
		return true
	}
	if seq, ok := ownedRequestSeq(id); ok {
		for _, call := range s.abandoned {
			if call.seq < seq {
				call.counted = false
			}
		}
	}
	return false
}

// Both dialect generations are already served by the canonical JS/Python host.
// A session pins one exact revision, without negotiation retries.
func (s *ownedApplicationSession) initialize(ctx context.Context, revision string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer func() { s.turn <- struct{}{} }()
	if s.protocol != "" {
		return errors.New("application host: already initialized")
	}
	params := map[string]any{}
	method := "initialize"
	switch revision {
	case "2026-07-28":
		method = "server/discover"
		params["_meta"] = ownedApplicationMeta(revision)
	case "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05":
		params["protocolVersion"] = revision
		params["capabilities"] = map[string]any{}
		params["clientInfo"] = map[string]string{"name": "OpenAbstractions", "version": "0.8"}
		params["_meta"] = map[string]any{"org.openabstractions/appmodel": applicationV3ExtensionsMeta()}
	default:
		return errors.New("application host: unsupported MCP revision")
	}
	result, err := s.exchange(ctx, method, params)
	if err != nil {
		return err
	}
	var reply struct {
		Protocol  string   `json:"protocolVersion"`
		Supported []string `json:"supportedVersions"`
	}
	if err := json.Unmarshal(result, &reply); err != nil {
		s.Close()
		return err
	}
	valid := reply.Protocol == revision
	if method == "server/discover" {
		valid = false
		for _, v := range reply.Supported {
			if v == revision {
				valid = true
			}
		}
	}
	if !valid {
		s.Close()
		return errors.New("application host: MCP revision mismatch")
	}
	if method == "server/discover" {
		_, err := s.exchange(ctx, "subscriptions/listen", map[string]any{"_meta": ownedApplicationMeta(revision), "notifications": map[string]bool{"toolsListChanged": true, "resourcesListChanged": true}})
		if err != nil {
			s.Close()
			return err
		}
	}
	if method == "initialize" {
		finished := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				select {
				case <-finished:
					return
				default:
					s.Close()
				}
			case <-finished:
			case <-s.done:
			}
		}()
		line := "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n"
		err := s.writeFrame([]byte(line))
		close(finished)
		if err != nil {
			s.Close()
			return errors.Join(errOwnedApplicationUncertain, err, io.ErrShortWrite)
		}
	}
	s.protocol = revision
	close(s.initialized)
	return nil
}

func ownedApplicationMeta(revision string) map[string]any {
	return map[string]any{"io.modelcontextprotocol/protocolVersion": revision, "io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"org.openabstractions/appmodel": applicationV3ExtensionsMeta()}
}

// call uses the canonical GatewayCall codec for the original argument bytes.
// validate is the gateway's generated decoder for the declared reply record.
// No error after attempting a write permits automatic redispatch. The call is
// fenced against the catalogue count current when it takes its turn.
func (s *ownedApplicationSession) call(ctx context.Context, call *appmodel.GatewayCall, validate func([]byte) error, authorize func(context.Context, ownedApplicationBinding, *appmodel.GatewayCall) error) ([]byte, error) {
	return s.callAt(ctx, nil, call, validate, authorize)
}

// callAt is call fenced against the catalogue count at, the count the
// caller's kept description was read at. A tools/list_changed before the
// write refuses the call unsent with errOwnedApplicationCatalogue; one during
// the dispatch makes the answer uncertain. Neither retires the session.
func (s *ownedApplicationSession) callAt(ctx context.Context, at *uint64, call *appmodel.GatewayCall, validate func([]byte) error, authorize func(context.Context, ownedApplicationBinding, *appmodel.GatewayCall) error) ([]byte, error) {
	canonical, _, err := s.callMarked(ctx, at, call, false, validate, authorize)
	return canonical, err
}

// callMarked is callAt for a call the gateway may mark as the person's:
// byPerson puts by_person in the tools/call _meta["org.openabstractions/appmodel"]
// (FAC-M9). It also returns the detail the answer's _meta carries beside an
// application's app: reason (FAC-M11), unchecked; the gateway screens it.
func (s *ownedApplicationSession) callMarked(ctx context.Context, at *uint64, call *appmodel.GatewayCall, byPerson bool, validate func([]byte) error, authorize func(context.Context, ownedApplicationBinding, *appmodel.GatewayCall) error) ([]byte, string, error) {
	if call == nil || validate == nil || authorize == nil {
		return nil, "", errors.New("application host: missing canonical call or reply decoder")
	}
	raw, err := appmodel.ToJSON(call)
	if err != nil {
		return nil, "", err
	}
	checked, err := appmodel.DecodeGatewayCall(raw)
	if err != nil {
		return nil, "", err
	}
	binding := s.bindingValue()
	if binding.instance == "" || checked.Application != binding.application || checked.Instance != binding.instance {
		return nil, "", errors.New("application host: call names another owned instance")
	}
	if err := s.lock(ctx); err != nil {
		return nil, "", err
	}
	defer func() { s.turn <- struct{}{} }()
	if s.protocol == "" {
		return nil, "", errors.New("application host: initialize first")
	}
	epoch := s.catalogue.Load()
	if at != nil {
		epoch = *at
	}
	fence := func() error {
		if s.catalogue.Load() != epoch {
			return errOwnedApplicationCatalogue
		}
		return nil
	}
	if err := fence(); err != nil {
		return nil, "", err
	}
	name, _ := json.Marshal(checked.Tool)
	params := append([]byte(`{"name":`), name...)
	params = append(params, `,"arguments":`...)
	params = append(params, checked.Arguments...)
	if s.protocol == "2026-07-28" || byPerson {
		meta := map[string]any{}
		if s.protocol == "2026-07-28" {
			meta = ownedApplicationMeta(s.protocol)
		}
		if byPerson {
			model, _ := meta["org.openabstractions/appmodel"].(map[string]any)
			if model == nil {
				model = map[string]any{}
			}
			model["by_person"] = true
			meta["org.openabstractions/appmodel"] = model
		}
		raw, _ := json.Marshal(meta)
		params = append(params, `,"_meta":`...)
		params = append(params, raw...)
	}
	params = append(params, '}')
	result, err := s.exchangeWith(ctx, true, fence, "tools/call", ownedApplicationParams(params), func() error { return authorize(ctx, binding, checked) })
	if err != nil {
		return nil, "", err
	}
	var reply struct {
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Meta json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(result, &reply); err != nil || len(reply.Structured) == 0 || len(reply.Content) != 1 || reply.Content[0].Type != "text" {
		s.Close()
		return nil, "", errors.Join(errOwnedApplicationUncertain, &ownedApplicationInvalidAnswer{cause: errors.New("malformed")})
	}
	canonical := []byte(reply.Content[0].Text)
	if err := ownedApplicationJSON(canonical); err != nil {
		s.Close()
		return nil, "", errors.Join(errOwnedApplicationUncertain, &ownedApplicationInvalidAnswer{cause: err})
	}
	if err := validate(canonical); err != nil {
		s.Close()
		return nil, "", errors.Join(errOwnedApplicationUncertain, &ownedApplicationInvalidAnswer{cause: err})
	}
	if fence() != nil {
		// The answer was read whole; the stream stays usable.
		return nil, "", errors.Join(errOwnedApplicationUncertain, errOwnedApplicationCatalogue)
	}
	return bytes.Clone(canonical), ownedApplicationDetail(reply.Meta), nil
}

// ownedApplicationDetail is the detail in a tools/call answer's
// _meta["org.openabstractions/appmodel"] (FAC-M11). A malformed _meta is a
// display field: it reads as no detail and writes one log line.
func ownedApplicationDetail(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var m struct {
		Model *struct {
			Detail string `json:"detail"`
		} `json:"org.openabstractions/appmodel"`
	}
	if err := json.Unmarshal(meta, &m); err != nil {
		log.Printf("application host: answer _meta unreadable, detail dropped: %v", err)
		return ""
	}
	if m.Model == nil {
		return ""
	}
	return m.Model.Detail
}

// Caller holds turn through the live authority check and exact dispatch.
func (s *ownedApplicationSession) exchange(ctx context.Context, method string, params any, checks ...func() error) ([]byte, error) {
	return s.exchangeWith(ctx, false, nil, method, params, checks...)
}

// exchangeWith sends one request. With abandonable, a caller that stops
// waiting after the request was written leaves the session open: the answer
// is drained before the next request (abandon). Without it, the session
// retires, as an initialization or one-shot dispatch requires. fence, when
// set, is checked again at the dispatch fence, after checks and the guard.
// The wait ends with ctx (the caller's close, its time limit or the
// runtime's stop) or with the application's host.
func (s *ownedApplicationSession) exchangeWith(ctx context.Context, abandonable bool, fence func() error, method string, params any, checks ...func() error) ([]byte, error) {
	select {
	case <-s.done:
		return nil, s.closedError()
	default:
	}
	// A caller whose wait for the turn used up its time runs no check:
	// its answer is its own end.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.next++
	id := fmt.Sprintf("oa-%d", s.next)
	var encoded []byte
	var err error
	if raw, ok := params.(ownedApplicationParams); ok {
		encoded = raw
	} else {
		encoded, err = json.Marshal(params)
	}
	idJSON, _ := json.Marshal(id)
	methodJSON, _ := json.Marshal(method)
	frame := append([]byte(`{"jsonrpc":"2.0","id":`), idJSON...)
	frame = append(frame, `,"method":`...)
	frame = append(frame, methodJSON...)
	frame = append(frame, `,"params":`...)
	frame = append(frame, encoded...)
	frame = append(frame, '}')
	if err != nil || len(frame) > ownedApplicationFrameLimit {
		s.Close()
		return nil, errors.New("application host: invalid or oversized MCP call")
	}
	// Authorization may block while the reader observes a catalogue change.
	// Recheck the live binding and observed invalidation at the dispatch fence.
	if err := s.guard(ctx, s.bindingValue()); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fence != nil {
		if err := fence(); err != nil {
			return nil, err
		}
	}
	select {
	case <-s.done:
		return nil, s.closedError()
	default:
	}
	uncertain := func(cause error) ([]byte, error) {
		s.Close()
		return nil, errors.Join(errOwnedApplicationUncertain, cause)
	}
	// The write records its own result under writeMu, which a cancel reads.
	// A write that has not returned means the application is not reading or
	// the frame may be partial: the cancel retires the session, which also
	// ends the write. A whole frame of an abandonable request is drained.
	var writeMu sync.Mutex
	var writeDone bool
	var writeErr error
	write := make(chan struct{})
	go func() {
		err := s.writeFrame(frame)
		writeMu.Lock()
		writeDone, writeErr = true, err
		writeMu.Unlock()
		if s.written != nil {
			s.written()
		}
		close(write)
	}()
	select {
	case <-write:
		if writeErr != nil {
			return uncertain(writeErr)
		}
	case <-ctx.Done():
		writeMu.Lock()
		done, err := writeDone, writeErr
		writeMu.Unlock()
		switch {
		case !done && s.abandonedCount() > 0:
			// A write that has not returned may have left a partial frame:
			// the session ends, as it does for any stalled write. With
			// abandoned commands unanswered and nothing answered since, the
			// application read nothing at all, and that is the reason kept.
			s.retire("an abandoned command never answered")
			return nil, errors.Join(errOwnedApplicationUncertain, ctx.Err())
		case !done || !abandonable:
			return uncertain(ctx.Err())
		case err != nil:
			return uncertain(err)
		}
		return nil, s.abandon(id, ctx.Err())
	case <-s.done:
		return uncertain(s.closedError())
	}
	for notifications := 0; notifications <= 32; notifications++ {
		var message ownedApplicationMessage
		select {
		case <-ctx.Done():
			if s.hungAfter(ctx.Err()) {
				s.retire("an abandoned command never answered")
				return nil, errors.Join(errOwnedApplicationUncertain, ctx.Err())
			}
			if abandonable {
				return nil, s.abandon(id, ctx.Err())
			}
			return uncertain(ctx.Err())
		case <-s.done:
			return uncertain(s.closedError())
		case message = <-s.messages:
		}
		if message.err != nil {
			return uncertain(message.err)
		}
		// The reader takes this frame before a caller that leaves records its
		// request as abandoned: such an answer is dropped here.
		if s.dropAbandoned(message.frame) {
			continue
		}
		if err := ownedApplicationJSON(message.frame); err != nil {
			return uncertain(err)
		}
		var reply struct {
			Version string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(message.frame, &reply); err != nil || reply.Version != "2.0" {
			return uncertain(errors.New("application host: invalid MCP response"))
		}
		if method == "subscriptions/listen" && reply.Method == "notifications/subscriptions/acknowledged" && len(reply.ID) == 0 {
			var ack struct {
				Notifications struct {
					Tools     bool `json:"toolsListChanged"`
					Resources bool `json:"resourcesListChanged"`
				} `json:"notifications"`
				Meta map[string]string `json:"_meta"`
			}
			if json.Unmarshal(reply.Params, &ack) != nil || ack.Meta["io.modelcontextprotocol/subscriptionId"] != id || !ack.Notifications.Tools || !ack.Notifications.Resources {
				return uncertain(errors.New("application host: invalid subscription acknowledgement"))
			}
			return bytes.Clone(reply.Params), nil
		}
		if len(reply.ID) == 0 && reply.Method != "" && len(reply.Result) == 0 && len(reply.Error) == 0 {
			continue
		}
		var gotID string
		if json.Unmarshal(reply.ID, &gotID) != nil || gotID != id || reply.Method != "" || (len(reply.Result) == 0) == (len(reply.Error) == 0) {
			return uncertain(errors.New("application host: uncorrelated MCP response"))
		}
		if len(reply.Error) != 0 {
			var failure struct {
				Code    *int64  `json:"code"`
				Message *string `json:"message"`
			}
			if json.Unmarshal(reply.Error, &failure) != nil || failure.Code == nil || failure.Message == nil {
				return uncertain(errors.New("application host: malformed MCP error"))
			}
			return nil, &ownedApplicationRPCError{code: *failure.Code, message: *failure.Message}
		}
		if method == "subscriptions/listen" {
			return uncertain(errors.New("application host: missing subscription acknowledgement"))
		}
		if method == "server/discover" || s.protocol == "2026-07-28" {
			var complete struct {
				Type string `json:"resultType"`
			}
			if json.Unmarshal(reply.Result, &complete) != nil || complete.Type != "complete" {
				return uncertain(errors.New("application host: incomplete MCP result"))
			}
		}
		return bytes.Clone(reply.Result), nil
	}
	return uncertain(errors.New("application host: notification budget exceeded"))
}

// The MCP envelope has no generated OA record. Bound and reject duplicate
// members before decoding it; payload semantics remain with generated codecs.
func ownedApplicationJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("application host: invalid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 1024 {
			return errors.New("application host: JSON nesting limit")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		if delim, ok := token.(json.Delim); ok {
			if delim != '{' && delim != '[' {
				return errors.New("application host: invalid JSON delimiter")
			}
			seen := map[string]bool{}
			for d.More() {
				if delim == '{' {
					key, err := d.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return errors.New("application host: duplicate JSON member")
					}
					seen[name] = true
				}
				if err := value(depth + 1); err != nil {
					return err
				}
			}
			_, err = d.Token()
		}
		return err
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("application host: trailing JSON")
	}
	return nil
}
