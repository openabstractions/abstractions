package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

type claudeBackgroundHelperKey struct{}
type claudeBackgroundReceiverKey struct{}

func claudeBackgroundTransport(ctx context.Context, transport mcp.Transport) *agentStdio {
	s, _ := ctx.Value(claudeBackgroundHelperKey{}).(*agentStdio)
	if s == nil || !s.Owns(transport) {
		return nil
	}
	s.LockOutput()
	s.claudeBackgroundEnabled = true
	s.UnlockOutput()
	return s
}

func (s *agentStdio) currentClaudeBackgroundRoute() bool {
	return !s.Moved() && !s.ImageMoved()
}

type claudeBackgroundRouteWatch struct {
	id      string
	current func() bool
	cancel  context.CancelFunc
	done    <-chan struct{}
}

func (s *agentStdio) queueClaudeBackground(message handover.RPC) bool {
	if message.Method != "tools/call" {
		return true
	}
	id := handover.ListenKey(message.ID)
	var params struct {
		Name string `json:"name"`
	}
	if id == "" || json.Unmarshal(message.Params, &params) != nil || params.Name != modBackgroundWatchTool {
		return true
	}
	s.LockOutput()
	defer s.UnlockOutput()
	if !s.claudeBackgroundEnabled {
		return true
	}
	if s.claudeBackground != nil && s.claudeBackground.id == id {
		// Only the original request may settle this JSON-RPC ID.
		return false
	}
	if s.claudeBackground != nil || !s.currentClaudeBackgroundRoute() {
		// The host must receive a terminal result even if the old route is
		// occupied. No competing request may enter the native watcher.
		_, _ = s.HostOut().Write(claudeBackgroundUnavailableLine(message.ID))
		return false
	}
	s.claudeBackground = &claudeBackgroundRouteWatch{id: id}
	return true
}

func (s *agentStdio) bindClaudeBackground(current func() bool, cancel context.CancelFunc, done <-chan struct{}) bool {
	s.LockOutput()
	defer s.UnlockOutput()
	watch := s.claudeBackground
	if watch == nil || watch.done != nil || !s.currentClaudeBackgroundRoute() {
		return false
	}
	watch.current, watch.cancel, watch.done = current, cancel, done
	return true
}

func claudeBackgroundUnavailableLine(id json.RawMessage) []byte {
	out, _ := claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": out})
	return append(line, '\n')
}

// Match the exact old reply while holding the same lock as the route switch.
// An expired occurrence still receives a terminal unavailable result.
func (s *agentStdio) claudeBackgroundReplyLocked(line []byte) []byte {
	watch := s.claudeBackground
	if watch == nil {
		return line
	}
	var message handover.RPC
	if json.Unmarshal(line, &message) != nil || message.Method != "" || handover.ListenKey(message.ID) != watch.id {
		return line
	}
	s.claudeBackground = nil
	if !s.currentClaudeBackgroundRoute() || watch.current == nil || !watch.current() {
		return claudeBackgroundUnavailableLine(message.ID)
	}
	return line
}

type claudeBackgroundWatchInput struct {
	AdapterKey      string `json:"adapter_key"`
	ChildInstance   string `json:"child_instance"`
	SessionID       string `json:"session_id"`
	Revision        string `json:"revision"`
	AsksWake        string `json:"asks_wake"`
	WaitingAsksWake string `json:"waiting_asks_wake"`
}

// The Mod's background watch is a host tool that waits for the host while
// its chat is parked.
const modBackgroundWatchTool = "oa_claude_watch_background"

func decodeClaudeBackgroundWatch(raw json.RawMessage) (claudeBackgroundWatchInput, bool) {
	var input claudeBackgroundWatchInput
	fields, err := claudeConfigObject(raw)
	if err != nil || len(fields) != 6 {
		return input, false
	}
	for _, key := range []string{"adapter_key", "child_instance", "session_id", "revision", "asks_wake", "waiting_asks_wake"} {
		value := fields[key]
		if len(value) == 0 || value[0] != '"' {
			return input, false
		}
	}
	err = json.Unmarshal(raw, &input)
	return input, err == nil && messagesAdapterKeyPattern.MatchString(input.AdapterKey) &&
		input.ChildInstance != "" && len(input.ChildInstance) <= 64 && validClaudeSessionID(input.SessionID) &&
		len(input.Revision) <= 128 && utf8.ValidString(input.Revision) &&
		validMessageWake(input.AsksWake) && validMessageWake(input.WaitingAsksWake)
}

func claudeBackgroundReply(out gateway.MessagesWatchResult) (*mcp.CallToolResult, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
}

func claudeBackgroundOutcome(outcome wire.Outcome) gateway.MessagesWatchResult {
	return gateway.MessagesWatchResult{Page: wire.Page{Outcome: outcome}, WatchMetadata: gateway.WatchMetadata{HealthSupported: true}}
}

func (b *messagesBackend) addClaudeBackgroundWatch(server *mcp.Server,
	claim func(context.Context, claudeBackgroundWatchInput) (context.Context, func(), bool)) {
	tool := modBackgroundWatchTool
	props := map[string]any{"adapter_key": map[string]any{"type": "string", "pattern": messagesAdapterKeyPattern.String()}}
	for field, limit := range map[string]int{"child_instance": 64, "session_id": 256, "revision": 128, "asks_wake": 128, "waiting_asks_wake": 128} {
		props[field] = map[string]any{"type": "string", "maxLength": limit}
	}
	server.AddTool(&mcp.Tool{Name: tool, Description: "Internal observation for this Claude Mod's existing chat binding.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema: map[string]any{"type": "object", "properties": props, "additionalProperties": false,
			"required": []string{"adapter_key", "child_instance", "session_id", "revision", "asks_wake", "waiting_asks_wake"}},
	}, func(call context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		receiver, _ := call.Value(claudeBackgroundReceiverKey{}).(*messagesBackend)
		if receiver == nil || req.Params == nil {
			return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
		}
		input, ok := decodeClaudeBackgroundWatch(req.Params.Arguments)
		if !ok {
			return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
		}
		return claudeBackgroundReply(b.observeClaudeBackground(call, receiver, input))
	})
	gateway.ListHostTool(server, tool)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(call context.Context, method string, req mcp.Request) (mcp.Result, error) {
			params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if method != "tools/call" || !ok || params == nil || params.Name != tool {
				return next(call, method, req)
			}
			input, ok := decodeClaudeBackgroundWatch(params.Arguments)
			if !ok {
				return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
			}
			owned, release, admitted := claim(call, input)
			if !admitted {
				return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
			}
			defer release()
			return next(gateway.WithParkedHostTool(owned, modBackgroundWatchTool), method, req)
		}
	})
}

type claudeHeadersResult struct {
	page   wire.Page
	parked bool
	err    error
}

func claudeParkedBinding(frame *listen.FrameSession) error {
	pin, err := frame.RetainParkedServerProcess()
	if err != nil {
		return err
	}
	return pin.Close()
}

func (s nativeCodexHeaders) claudeParkedBinding() error {
	return claudeParkedBinding(s.FrameSession)
}

func (o *openCodeAsksObserver) claudeParkedBinding() error {
	if frame, ok := o.session.(*listen.FrameSession); ok {
		return claudeParkedBinding(frame)
	}
	if checked, ok := o.session.(interface{ claudeParkedBinding() error }); ok {
		return checked.claudeParkedBinding()
	}
	return identity.ErrNoBinding
}

func (b *messagesBackend) observeClaudeBackground(call context.Context, receiver *messagesBackend, in claudeBackgroundWatchInput) gateway.MessagesWatchResult {
	unavailable := claudeBackgroundOutcome(wire.OutcomeUnavailable)
	ctx, release, admitted := receiver.status.admission.Begin(call)
	defer release()
	if !admitted {
		return unavailable
	}
	setup, cancelSetup := context.WithTimeout(ctx, messagesWatchBudget)
	defer cancelSetup()
	current := func() bool {
		b.chatMu.Lock()
		same := b.chatReceiver == receiver
		b.chatMu.Unlock()
		return same && chatReceivingPresence(ctx, b) == nil && chatReceivingPresence(ctx, receiver) == nil
	}
	finite := func() gateway.MessagesWatchResult {
		if !current() {
			return unavailable
		}
		out, err := b.MessagesWatch(setup, gateway.MessagesWatchInput{Revision: in.Revision, WaitMs: codexHeadersLegacyWaitMs})
		if err != nil || !current() {
			return unavailable
		}
		return out
	}
	failure := func(err error) gateway.MessagesWatchResult {
		if !current() {
			return unavailable
		}
		outcome, _ := wire.ParseOutcome(messagesWatchFailure(err, "unavailable"))
		return claudeBackgroundOutcome(outcome)
	}
	if b.codexHeaders == nil {
		return finite()
	}
	instance := receiver.inboxInstance()
	session, err := b.codexHeaders(setup, ctx)
	if err != nil {
		var hello *codexHeadersHelloError
		if errors.As(err, &hello) && messagesWatchFailure(err, "unavailable") == "unavailable" && setup.Err() == nil {
			return finite()
		}
		return failure(err)
	}
	defer session.Close()
	checked, ok := session.(interface{ claudeParkedBinding() error })
	if !ok {
		return finite()
	}
	if err := checked.claudeParkedBinding(); err != nil {
		if err == identity.ErrNoBinding {
			return finite()
		}
		return failure(err)
	}
	finish := func(page wire.Page, meta gateway.WatchMetadata) gateway.MessagesWatchResult {
		if !current() || instance == "" || instance != receiver.inboxInstance() {
			return unavailable
		}
		if page.Outcome != wire.OutcomePage || !validMessagesWatchPage(page) {
			if page.Outcome == wire.OutcomePage {
				page.Outcome = wire.OutcomeInvalid
			}
			return claudeBackgroundOutcome(page.Outcome)
		}
		observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
		defer cancel()
		if (meta.AsksWake != "" || meta.WaitingAsksWake != "") && b.asksEnrollment(observe) != rights.DecisionOutcomePermitted.String() {
			copyAsksWake(&meta, &gateway.WatchMetadata{})
		}
		meta.Context, meta.HealthSupported = receiver.contextName, true
		meta.PeerFullTools, meta.ReplyOnlySender = receiver.peerFullTools(observe, true)
		if page.Wake != "" {
			meta.WakeSender = receiver.wakeSender(observe, page.Headers)
		}
		if observe.Err() != nil || !current() || instance != receiver.inboxInstance() {
			return unavailable
		}
		return gateway.MessagesWatchResult{Page: page, WatchMetadata: meta}
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	var asks *openCodeAsksObserver
	var meta gateway.WatchMetadata
	var observeAsks bool
	if b.asksAnswering {
		switch b.asksEnrollment(setup) {
		case rights.DecisionOutcomePermitted.String():
			observeAsks = true
		case rights.DecisionOutcomeDenied.String(), rights.DecisionOutcomeNotGranted.String(), rights.DecisionOutcomeForbidden.String():
			// The independent Messages watch can park without Asks authority.
		default:
			// An unreadable Asks grant keeps the earlier bounded combined path.
			return finite()
		}
	}
	if observeAsks {
		if b.openResponderObserve == nil {
			return finite()
		}
		asks, err = b.openResponderObserve(setup, work)
		if errors.Is(err, errOpenCodeAsksObserveLegacy) {
			return finite()
		}
		if err != nil {
			return failure(err)
		}
		defer asks.Close()
		err := asks.claudeParkedBinding()
		if err == identity.ErrNoBinding {
			return finite()
		}
		if err != nil {
			return failure(err)
		}
		// Seed Observe before reading eligibility. A change between the Mod's
		// page and this seed is picked up by the confirmed wake snapshot.
		b.readAsksWake(setup, &meta)
	}
	page, err := session.wait(setup, receiver.contextName, "", 0)
	if err != nil {
		return failure(err)
	}
	changedAsks := func(meta gateway.WatchMetadata) bool {
		return meta.AsksWake != in.AsksWake || meta.WaitingAsksWake != in.WaitingAsksWake
	}
	if page.Outcome != wire.OutcomePage || !validMessagesWatchPage(page) || page.Revision == "" || page.Revision != in.Revision || changedAsks(meta) {
		return finish(page, meta)
	}
	cancelSetup()
	changes := make(chan gateway.WatchMetadata, 1)
	var asksDone <-chan error
	if asks != nil {
		done := make(chan error, 1)
		asksDone = done
		go func() {
			done <- asks.follow(func(observe context.Context, waiting *waitwire.WaitingPage) {
				var next gateway.WatchMetadata
				b.readAsksWakeFrom(observe, &next, waiting)
				if !changedAsks(next) || observe.Err() != nil {
					return
				}
				select {
				case changes <- next:
				default:
				}
			})
		}()
		defer func() {
			stop()
			if asksDone != nil {
				<-asksDone
			}
		}()
	}
	result := make(chan claudeHeadersResult, 1)
	go func() {
		next, parked, err := session.waitHeaders(work, receiver.contextName, page, 0)
		result <- claudeHeadersResult{page: next, parked: parked, err: err}
	}()
	defer func() {
		stop()
		if result != nil {
			<-result
		}
	}()
	select {
	case next := <-result:
		result = nil
		if next.err != nil {
			return failure(next.err)
		}
		if !next.parked {
			return unavailable
		}
		if next.page.Outcome == wire.OutcomeGap {
			observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
			next.page, err = session.wait(observe, receiver.contextName, "", 0)
			cancel()
			if err != nil {
				return failure(err)
			}
		} else if next.page.Outcome == wire.OutcomePage && next.page.Revision == page.Revision {
			return unavailable
		}
		if asks != nil {
			observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
			b.readAsksWake(observe, &meta)
			cancel()
		}
		return finish(next.page, meta)
	case meta := <-changes:
		return finish(page, meta)
	case err := <-asksDone:
		asksDone = nil
		return failure(err)
	case <-ctx.Done():
		return unavailable
	}
}
