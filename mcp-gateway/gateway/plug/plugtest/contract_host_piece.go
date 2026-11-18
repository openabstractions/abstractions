package plugtest

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// HostPiece is an integration's own host piece, run against a chat of its
// plug in the stage host_piece_runs.
//
// Run runs the host piece and returns when it is done; a failure is
// reported on t. bridge is the URL of an HTTP endpoint on 127.0.0.1 that
// takes JSON POSTs:
//
//   - /call {"tool", "arguments"} makes one tool call on the chat's plug,
//     as the host piece's program does, and answers {"text", "is_error"},
//     or {"error"} when the call did not reach the plug.
//   - /send {"context", "body"} sends body from another chat of the run to
//     the inbox context names and answers the send's result.
//   - /received {"text"} waits until that other chat reads a message that
//     holds text and answers {"outcome": "received"}.
type HostPiece struct {
	// Name names the run in the test's output.
	Name string
	// Chat is the chat the plug serves for the host piece.
	Chat ContractChat
	Run  func(t *testing.T, bridge string)
}

// hostPieceRuns runs each host piece against a chat of its own.
func (r *contractRun) hostPieceRuns(t *testing.T) {
	for _, piece := range r.c.HostPieces {
		t.Run(piece.Name, func(t *testing.T) {
			chat := r.connect(t, piece.Chat)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: r.hostPieceBridge(t, chat), BaseContext: func(net.Listener) context.Context { return t.Context() }}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			piece.Run(t, "http://"+listener.Addr().String())
		})
	}
}

// hostPieceBridge serves the bridge HostPiece describes.
func (r *contractRun) hostPieceBridge(t *testing.T, chat *contractChat) http.Handler {
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /call", func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			answer(w, map[string]string{"error": err.Error()})
			return
		}
		var arguments any = map[string]any{}
		if len(in.Arguments) != 0 && string(in.Arguments) != "null" {
			arguments = in.Arguments
		}
		res, err := chat.session.CallTool(req.Context(), &mcp.CallToolParams{Name: in.Tool, Arguments: arguments, Meta: chat.meta})
		if err != nil {
			answer(w, map[string]string{"error": err.Error()})
			return
		}
		var text []string
		for _, part := range res.Content {
			if c, ok := part.(*mcp.TextContent); ok {
				text = append(text, c.Text)
			}
		}
		answer(w, map[string]any{"text": strings.Join(text, "\n"), "is_error": res.IsError})
	})
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Context string `json:"context"`
			Body    string `json:"body"`
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			answer(w, map[string]string{"error": err.Error()})
			return
		}
		out, err := r.chats[0].call(req.Context(), gateway.ToolMessagesSend, map[string]any{"receiver": "app:" + r.app, "context": in.Context, "body": in.Body})
		if err != nil {
			answer(w, map[string]string{"error": err.Error()})
			return
		}
		answer(w, out)
	})
	mux.HandleFunc("POST /received", func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Text == "" {
			answer(w, map[string]string{"error": errors.Join(err, errors.New("received needs text")).Error()})
			return
		}
		ctx := req.Context()
		for ctx.Err() == nil {
			out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
			if err == nil {
				if raw, _ := json.Marshal(out); strings.Contains(string(raw), in.Text) {
					answer(w, map[string]string{"outcome": "received"})
					return
				}
			}
		}
		answer(w, map[string]string{"error": "the other chat read no message holding the text"})
	})
	return mux
}

// hostPieceCallsAreServed: a new chat's plug serves every tool the
// integration's own host pieces call, and lists each on the session's first
// tools/list when the host pieces call through their program's tool list.
func (r *contractRun) hostPieceCallsAreServed(t *testing.T) {
	cmd := r.plugCommand(r.c.Chats[1])
	session, err := mcp.NewClient(&mcp.Implementation{Name: "plugtest", Version: "contract"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("start %s as a chat's MCP server: %v", r.c.Plug, err)
	}
	defer session.Close()
	first := map[string]bool{}
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		first[tool.Name] = true
	}
	all, err := gateway.DiscloseAll(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	served := maps.Clone(first)
	for _, tool := range all {
		served[tool.Name] = true
	}
	for _, name := range r.c.HostPieceCalls {
		if !served[name] {
			t.Errorf("the host pieces call %s, which the plug does not serve", name)
		}
		if r.c.HostPieceCallsListed && !first[name] {
			t.Errorf("the host pieces call %s through the program's tool list, and the plug's first tools/list lacks it", name)
		}
	}
}
