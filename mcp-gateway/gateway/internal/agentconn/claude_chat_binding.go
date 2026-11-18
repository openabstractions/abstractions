package agentconn

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"log"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

const claudeSessionStartTool = "oa_claude_session_start"
const claudeSessionEndTool = "oa_claude_session_end"

type hostLaunchInput struct {
	Cwd    string `json:"cwd"`
	Origin string `json:"origin"`
	Mode   string `json:"mode"`
}

// The child fixes the session and native startup directory. Host metadata can
// corroborate those facts; it cannot select another session, program or folder.
func hostLaunch(ctx context.Context, session string, startup fileid.FileID, in *hostLaunchInput) *wire.ChatLaunch {
	if in == nil || !codexQueueThread.MatchString(session) {
		return nil
	}
	current, err := fileid.Resolve(ctx, fileid.Self, startup.Path(), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil || !current.IsDir() || !current.Equal(startup) {
		return nil
	}
	reported, err := fileid.Resolve(ctx, fileid.Self, in.Cwd, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil || !reported.Equal(startup) {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{"chat_id": session, "launch": map[string]string{"session": session, "cwd": startup.Path(), "origin": in.Origin, "mode": in.Mode}})
	claim, err := wire.DecodeChatBinding(raw)
	if err != nil {
		return nil
	}
	switch claim.Launch.Origin {
	case wire.ChatOriginDesktop, wire.ChatOriginCli:
	default:
		return nil
	}
	switch claim.Launch.Mode {
	case wire.ChatModePlan, wire.ChatModeReadOnly, wire.ChatModeDefault, wire.ChatModeAcceptEdits:
	default:
		return nil
	}
	return claim.Launch
}

// hostSessionStartToolSpec is the start tool as the Mod calls it.
func hostSessionStartToolSpec() *mcp.Tool {
	return &mcp.Tool{Name: claudeSessionStartTool, Description: "Internal Claude host lifecycle correlation; optional host launch facts and chat title (the host session title, else the folder label) grant no identity, permissions or launch authority.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, IdempotentHint: true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"chat_title": map[string]any{"type": "string", "maxLength": 800}, "launch": map[string]any{"anyOf": []any{map[string]any{"type": "null"}, map[string]any{"type": "object", "required": []string{"cwd", "origin", "mode"}, "properties": map[string]any{"cwd": map[string]any{"type": "string", "maxLength": 4096}, "origin": map[string]any{"type": "string"}, "mode": map[string]any{"type": "string"}}, "additionalProperties": false}}}, "adapter_key": map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "The Mod's own key for this child. The first key registers; a later different key is refused."}}, "additionalProperties": false}}
}

// hostSessionEndToolSpec is the end tool as the Mod calls it.
func hostSessionEndToolSpec() *mcp.Tool {
	return &mcp.Tool{Name: claudeSessionEndTool, Description: "Internal Claude host lifecycle teardown. Echo only fixed metadata from this child's start result. Retirement fences a mismatched child; ordinary end permits a fresh association.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, IdempotentHint: true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"child_instance": map[string]any{"type": "string", "minLength": 1, "maxLength": 64}, "session_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256}, "retire": map[string]any{"type": "boolean"}, "adapter_key": map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "The Mod's key from start; required once a key registered."}}, "required": []string{"child_instance", "session_id"}, "additionalProperties": false}}
}

// hostSessionStartInput is the start tool's arguments.
type hostSessionStartInput struct {
	ChatTitle  string           `json:"chat_title"`
	Launch     *hostLaunchInput `json:"launch"`
	AdapterKey string           `json:"adapter_key"`
}

// decodeHostSessionStart reads a start call's arguments, refusing unknown
// fields.
func decodeHostSessionStart(request *mcp.CallToolRequest) (hostSessionStartInput, bool) {
	var input hostSessionStartInput
	if request.Params == nil {
		return input, false
	}
	decoder := json.NewDecoder(bytes.NewReader(request.Params.Arguments))
	decoder.DisallowUnknownFields()
	return input, decoder.Decode(&input) == nil
}

// hostSessionReply is a start or end answer in the fields the Mod reads.
func hostSessionReply(outcome, session, contextName, childInstance string, adapterOutcome ...string) *mcp.CallToolResult {
	fields := map[string]string{"outcome": outcome, "session_id": session, "context": contextName, "child_instance": childInstance, "launch_facts": "supported"}
	if len(adapterOutcome) == 1 {
		fields["adapter"] = adapterOutcome[0]
	}
	raw, _ := json.Marshal(fields)
	return &mcp.CallToolResult{IsError: outcome == "unavailable", Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

type hostSessionEndInput struct {
	ChildInstance string `json:"child_instance"`
	SessionID     string `json:"session_id"`
	Retire        bool   `json:"retire,omitempty"`
	// AdapterKey is the Mod's key from start. Once a key registered, end
	// needs it (security review CLAUDE-SESSION-TOOLS-HIDDEN 2026-11-28).
	AdapterKey string `json:"adapter_key,omitempty"`
}

// The host supplies an opaque session string. Reuse the native ChatBinding
// byte/control bounds, preserving its exact value for the Mod's comparison.
func validChatBindingID(id string) bool {
	raw, err := json.Marshal(map[string]string{"chat_id": id})
	if err != nil || id == "" {
		return false
	}
	claim, err := wire.DecodeChatBinding(raw)
	return err == nil && claim.ChatID == id
}

func validHostSessionID(id string) bool { return validChatBindingID(id) }

func (b *messagesBackend) bindHostChat(id string) error {
	if !validHostSessionID(id) {
		return errors.New("native Claude chat metadata unavailable")
	}
	if err := b.bindChatID(id); err != nil {
		return err
	}
	// The predecessor's own transcript must exist beside this one's.
	config := claudeConfigDirectory()
	if predecessor := claudeTranscriptPredecessor(claudeTranscriptPath(config, id), id); claudeTranscriptPath(config, predecessor) != "" {
		b.setChatPredecessor(predecessor)
	}
	return nil
}

func hostWakeReceipt(ctx context.Context, application, nativeContext, session string) (*wakeTicketState, error) {
	if !validHostSessionID(session) {
		return nil, errors.New("Claude durable wake binding unavailable")
	}
	return chatWakeReceiptWithRandom(ctx, application, nativeContext, session, rand.Reader)
}

// The host documents its session id environment variable for stdio MCP
// children. It is an untrusted launch correlation, never model tool input or
// vendor authority. Its value remains fixed for this child. The Mod
// independently compares it with $.session.id(), and refuses a stale child
// after clear/implicit resume.
func runClaudeChatServer(ctx context.Context, server *mcp.Server, b *messagesBackend, transport mcp.Transport) error {
	adapter := new(messagesAdapter)
	b.chatMu.Lock()
	b.requireChat = true
	b.adapter = adapter
	b.chatMu.Unlock()
	id := os.Getenv("CLAUDE_CODE_SESSION_ID")
	launchReason := "none"
	if !validHostSessionID(id) {
		launchReason = "invalid_child_session"
	}
	diagnostic.ObserveBinding(ctx, "awaiting_start", "none", launchReason)
	startupCwd, _ := os.Getwd()
	startupDirectory, _ := fileid.Resolve(ctx, fileid.Self, startupCwd, fileid.Options{Links: fileid.RefuseLinks})
	if cold, ok := ctx.Value(claudeColdBindingKey{}).(*claudeColdBinding); ok {
		receiving, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); runConfiguredClaudeReceiver(receiving, b, cold, id, startupDirectory) }()
		defer func() { cancel(); <-done }()
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	child := hex.EncodeToString(nonce[:])
	var mu sync.Mutex
	var stop func()
	var backgroundStop context.CancelFunc
	var backgroundEpoch atomic.Uint64
	var generation uint64
	retired := false
	background := claudeBackgroundTransport(ctx, transport)
	// The Mod sends its title with every observation. Only a changed one is
	// applied, so a rename the transcript carries is not reverted by the
	// Mod's older title.
	modTitle := ""
	instance := func() string { return child + "-" + strconv.FormatUint(generation, 16) }
	reply := func(outcome, contextName, childInstance string, adapterOutcome ...string) *mcp.CallToolResult {
		fields := map[string]string{"outcome": outcome, "session_id": id, "context": contextName, "child_instance": childInstance, "launch_facts": "supported"}
		if len(adapterOutcome) == 1 {
			fields["adapter"] = adapterOutcome[0]
			if outcome == "observed" && adapterOutcome[0] == "accepted" && background != nil && background.currentClaudeBackgroundRoute() {
				fields["background_watch"] = "supported"
			}
		}
		raw, _ := json.Marshal(fields)
		return &mcp.CallToolResult{IsError: outcome == "unavailable", Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
	}
	end := func() {
		mu.Lock()
		backgroundEpoch.Add(1)
		if backgroundStop != nil {
			backgroundStop()
		}
		release := stop
		stop = nil
		mu.Unlock()
		if release != nil {
			release()
		}
	}
	defer end()
	// The Mod reaches OA through $.mcp.call, which the host resolves through
	// tools/list: its receiving tool stays listed from the start (MCPG-T1).
	gateway.ListHostTool(server, gateway.ToolMessagesWatch)
	server.AddTool(hostSessionStartToolSpec(), func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		diagnostic.ObserveBinding(ctx, "start", "pending", "none")
		input, ok := decodeHostSessionStart(request)
		if !ok {
			diagnostic.ObserveBinding(ctx, "start", "unavailable", "invalid_request")
			return reply("unavailable", "", ""), nil
		}
		// The Mod's chat title (host session title or folder label) is metadata. The generated
		// native claim grammar and title owner retain their byte/display bounds.
		raw, _ := json.Marshal(map[string]string{"chat_id": id, "chat_title": input.ChatTitle})
		claim, err := wire.DecodeChatBinding(raw)
		if err != nil {
			reason := "invalid_request"
			if !validHostSessionID(id) {
				reason = "invalid_child_session"
			}
			diagnostic.ObserveBinding(ctx, "start", "unavailable", reason)
			return reply("unavailable", "", ""), nil
		}
		title := hostChatTitle(claim.ChatTitle)
		// "supported" advertises the key input before the Mod sends it, as
		// launch_facts does; an older child refuses the unknown field.
		adapterOutcome := "supported"
		if input.AdapterKey != "" {
			adapterOutcome = adapter.present(input.AdapterKey)
		}
		launch := hostLaunch(call, id, startupDirectory, input.Launch)
		// While OA refuses this connection or the runtime is down, an unbound
		// start waits for the next admission or the call's own end. The Mod
		// makes one call per outage instead of a retry every 30 s, each a row
		// of the host's resumed ledger.
		mu.Lock()
		unbound := stop == nil && !retired
		mu.Unlock()
		if unbound && b.status != nil {
			log.Printf("agent chat: session start waits for this chat's admission")
			b.status.admission.Hold(call)
			log.Printf("agent chat: session start admission wait ended: %v", context.Cause(call))
		}
		outcome := "unavailable"
		reason := "retired"
		mu.Lock()
		b.chatMu.Lock()
		b.chatLaunch = launch
		if b.chatReceiver != nil {
			b.chatReceiver.status.routingMu.Lock()
			b.chatReceiver.status.chatLaunch = launch
			b.chatReceiver.status.routingMu.Unlock()
		}
		b.chatMu.Unlock()
		if stop == nil && !retired {
			reason = "binding_unavailable"
			if !validHostSessionID(id) {
				reason = "invalid_child_session"
			}
			if err := b.bindHostChat(id); err == nil {
				release, err := b.followChatReceiverFor(ctx, call, func(route context.Context, receiver *messagesBackend) error {
					receiver.status.setChatTitle(title)
					state, err := hostWakeReceipt(route, b.application, receiver.contextName, id)
					if err != nil {
						return err
					}
					receiver.useWakeState(state)
					refresh := b.claudeTitleRefresh
					if refresh == 0 {
						refresh = claudeTitleRefresh
					}
					go followClaudeSessionTitle(route, receiver.status, claudeConfigDirectory(), id, refresh, time.After)
					return nil
				})
				if err == nil {
					modTitle = title
					stop = release
				} else {
					reason = "receiver_" + chatpresence.LossWord(err)
				}
			}
		}
		if stop != nil {
			outcome = "observed"
			reason = "none"
		}
		contextName := ""
		if outcome == "observed" {
			b.chatMu.Lock()
			if b.chatReceiver != nil {
				contextName = b.chatReceiver.contextName
				if input.ChatTitle != "" && title != modTitle {
					modTitle = title
					b.chatReceiver.status.setChatTitle(title)
				}
			}
			b.chatMu.Unlock()
		}
		result := reply(outcome, contextName, instance(), adapterOutcome)
		diagnostic.ObserveBinding(ctx, "start", outcome, reason)
		mu.Unlock()
		return result, nil
	})
	mcp.AddTool(server, hostSessionEndToolSpec(), func(call context.Context, _ *mcp.CallToolRequest, in hostSessionEndInput) (*mcp.CallToolResult, any, error) {
		mu.Lock()
		if in.ChildInstance != instance() || in.SessionID != id || !validHostSessionID(id) {
			diagnostic.ObserveBinding(ctx, "end", "unavailable", "metadata_mismatch")
			mu.Unlock()
			return reply("unavailable", "", ""), nil, nil
		}
		// The Mod registered its key: only the Mod ends this child.
		if adapter.latched() && !adapter.admits(in.AdapterKey, true) {
			diagnostic.ObserveBinding(ctx, "end", "unavailable", "adapter_key")
			mu.Unlock()
			return reply("unavailable", "", ""), nil, nil
		}
		backgroundEpoch.Add(1)
		if backgroundStop != nil {
			backgroundStop()
		}
		release := stop
		stop = nil
		outcome := "ended"
		if in.Retire || retired {
			retired, outcome = true, "retired"
		} else {
			generation++
			if generation == 0 {
				retired = true
			}
		}
		mu.Unlock()
		if release != nil {
			release()
		}
		diagnostic.ObserveBinding(ctx, "end", outcome, "none")
		return reply(outcome, "", ""), nil, nil
	})
	if background != nil {
		b.addClaudeBackgroundWatch(server, func(call context.Context, in claudeBackgroundWatchInput) (context.Context, func(), bool) {
			mu.Lock()
			defer mu.Unlock()
			if !background.currentClaudeBackgroundRoute() || retired || stop == nil || backgroundStop != nil || in.ChildInstance != instance() ||
				in.SessionID != id || !validHostSessionID(id) || !adapter.admits(in.AdapterKey, true) {
				return call, nil, false
			}
			b.chatMu.Lock()
			receiver := b.chatReceiver
			b.chatMu.Unlock()
			if receiver == nil || receiver.chatID != id || chatReceivingPresence(call, b) != nil || chatReceivingPresence(call, receiver) != nil {
				return call, nil, false
			}
			sourceInstance, receiverInstance := b.inboxInstance(), receiver.inboxInstance()
			if sourceInstance == "" || receiverInstance == "" {
				return call, nil, false
			}
			epoch := backgroundEpoch.Load()
			current := func() bool {
				return epoch == backgroundEpoch.Load() && sourceInstance == b.inboxInstance() && receiverInstance == receiver.inboxInstance() &&
					chatReceivingPresence(ctx, b) == nil && chatReceivingPresence(ctx, receiver) == nil
			}
			owned, cancel := context.WithCancel(call)
			done := make(chan struct{})
			if !background.bindClaudeBackground(current, cancel, done) {
				cancel()
				return call, nil, false
			}
			backgroundStop = cancel
			owned = context.WithValue(owned, claudeBackgroundReceiverKey{}, receiver)
			return owned, func() {
				cancel()
				mu.Lock()
				backgroundStop = nil
				mu.Unlock()
				close(done)
			}, true
		})
	}
	guardAgentServer(server)
	return server.Run(ctx, transport)
}

// legacyBindingKey is where helpers before 0.9.1 wrote their binding record.
// Release 0.10.0 drops it (backlog DIAGNOSTIC-LEGACY-BINDING-KEY).
const legacyBindingKey = "claude_binding"
