package agentconn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"strconv"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-identity/fileid"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// addHostSessionTools serves the host's start and end tools on a plug's chat,
// as the host's Mod calls them. Start binds the chat the plug's Host reads,
// like oa_chat_start; end releases it, like oa_chat_end. Both keep the Mod's
// contract: the reply fields, the child instance an end must echo,
// retirement, and the adapter key, whose first value registers and which end
// needs once registered.
func addHostSessionTools(ctx context.Context, server *mcp.Server, chat *hostChatBinding) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	child := hex.EncodeToString(nonce[:])
	startupCwd, _ := os.Getwd()
	startup, err := fileid.Resolve(ctx, fileid.Self, startupCwd, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		log.Printf("agent host chat: startup folder unread: %v", err)
	}
	// The Mod reaches OA through $.mcp.call, which the host resolves through
	// tools/list: its receiving tool stays listed from the start.
	gateway.ListHostTool(server, gateway.ToolMessagesWatch)
	var mu sync.Mutex
	var generation uint64
	retired := false
	session := ""
	instance := func() string { return child + "-" + strconv.FormatUint(generation, 16) }
	server.AddTool(hostSessionStartToolSpec(), func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		input, ok := decodeHostSessionStart(request)
		if !ok {
			return hostSessionReply("unavailable", "", "", ""), nil
		}
		adapterOutcome := "supported"
		if input.AdapterKey != "" {
			adapterOutcome = chat.presentAdapter(input.AdapterKey)
		}
		binding, err := chat.host.ChatOf(call, callMeta(request))
		if err != nil || !validHostSessionID(binding.ChatID) {
			return hostSessionReply("unavailable", "", "", ""), nil
		}
		if launch := hostLaunch(call, binding.ChatID, startup, input.Launch); launch != nil {
			chat.hostLaunch.Store(launch)
		}
		mu.Lock()
		defer mu.Unlock()
		if retired {
			return hostSessionReply("unavailable", binding.ChatID, "", ""), nil
		}
		call, _ = agentAdmissionUntil(call)
		receiver, err := chat.bind(call, callMeta(request))
		if err != nil || chatReceivingPresence(call, receiver) != nil {
			return hostSessionReply("unavailable", binding.ChatID, "", instance(), adapterOutcome), nil
		}
		if input.ChatTitle != "" {
			receiver.status.setChatTitle(hostChatTitle(input.ChatTitle))
		}
		session = binding.ChatID
		return hostSessionReply("observed", session, receiver.contextName, instance(), adapterOutcome), nil
	})
	mcp.AddTool(server, hostSessionEndToolSpec(), func(_ context.Context, _ *mcp.CallToolRequest, in hostSessionEndInput) (*mcp.CallToolResult, any, error) {
		mu.Lock()
		if session == "" || in.ChildInstance != instance() || in.SessionID != session {
			mu.Unlock()
			return hostSessionReply("unavailable", "", "", ""), nil, nil
		}
		// The Mod registered its key: only the Mod ends this child.
		if adapter := chat.adapter(); adapter.latched() && !adapter.admits(in.AdapterKey, true) {
			mu.Unlock()
			log.Printf("agentconn: chat end refused: the call does not carry the chat's adapter key")
			return hostSessionReply("unavailable", "", "", ""), nil, nil
		}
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
		if outcome == "retired" {
			chat.retire()
		} else {
			chat.release()
		}
		return hostSessionReply(outcome, "", "", ""), nil, nil
	})
	return nil
}
