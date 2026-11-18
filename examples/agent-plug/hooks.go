package example

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The plug tools example-agent's hooks call.
const (
	ToolChatStart  = "oa_chat_start"
	ToolChatEnd    = "oa_chat_end"
	ToolPersonTurn = "oa_messages_person_turn"
)

// Chat is one chat in example-agent's chat store.
type Chat struct {
	Title string   `json:"title"`
	Turns []string `json:"turns"`
}

// Store is example-agent's chat store, one JSON file under its home.
type Store struct{ Home string }

func (s Store) path() string { return filepath.Join(s.Home, "chats.json") }

// Read returns every chat by its ID; a missing file is an empty store.
func (s Store) Read() (map[string]Chat, error) {
	chats := map[string]Chat{}
	raw, err := os.ReadFile(s.path())
	if os.IsNotExist(err) {
		return chats, nil
	}
	if err != nil {
		return nil, err
	}
	return chats, json.Unmarshal(raw, &chats)
}

// Update reads the store, applies change, and writes it back.
func (s Store) Update(change func(map[string]Chat)) error {
	chats, err := s.Read()
	if err != nil {
		return err
	}
	change(chats)
	raw, _ := json.Marshal(chats)
	return os.WriteFile(s.path(), raw, 0o600)
}

// Hook starts the MCP server example-agent's settings name, and calls tool
// for the chat with the chat's _meta, the way a chat of the program calls
// its MCP server.
func Hook(ctx context.Context, home, tool, chat, title string) error {
	return withServer(ctx, home, map[string]string{MetaChat: chat, MetaTitle: title}, func(call toolCall) error {
		_, err := call(tool, map[string]any{})
		return err
	})
}

// WokenTurn is the turn a wake starts in a closed chat, run in the chat's
// folder: it reads the waiting messages with the ticket the wake's pointer
// carries and replies to the first.
func WokenTurn(ctx context.Context, home, chat, title, pointer string) error {
	folder, err := os.Getwd()
	if err != nil {
		return err
	}
	ticket := WakeTicket(pointer)
	if ticket == "" {
		return fmt.Errorf("woken turn: no ticket in %q", pointer)
	}
	return withServer(ctx, home, map[string]string{MetaChat: chat, MetaTitle: title, MetaFolder: folder}, func(call toolCall) error {
		page, err := call(gateway.ToolMessagesRead, map[string]any{"wake_ticket": ticket})
		if err != nil {
			return err
		}
		if outcome := findString(page, "outcome"); outcome != "page" {
			return fmt.Errorf("woken turn: the read answered %s", page)
		}
		id := findString(page, "message_id")
		if id == "" {
			return fmt.Errorf("woken turn: no message in %s", page)
		}
		reply, err := call(gateway.ToolMessagesReply, map[string]any{"message_id": id, "body": "reply from the woken turn"})
		if err == nil && findString(reply, "outcome") != "sent" {
			err = fmt.Errorf("woken turn: the reply answered %s", reply)
		}
		return err
	})
}

// toolCall calls one tool and returns its result.
type toolCall func(tool string, arguments map[string]any) (json.RawMessage, error)

// withServer starts the MCP server example-agent's settings name and runs
// calls against it, each with the chat's _meta.
func withServer(ctx context.Context, home string, meta map[string]string, calls func(toolCall) error) error {
	raw, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		return fmt.Errorf("hook: no settings: %w", err)
	}
	var s Settings
	if err := json.Unmarshal(raw, &s); err != nil || s.MCP.Command == "" {
		return fmt.Errorf("hook: the settings name no MCP server")
	}
	cmd := exec.CommandContext(ctx, s.MCP.Command, s.MCP.Args...)
	cmd.Env = append(os.Environ(), HomeVariable+"="+home)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { in.Close(); _ = cmd.Wait() }()
	replies := bufio.NewScanner(out)
	replies.Buffer(nil, 1<<20)
	id := 0
	send := func(msg map[string]any) (json.RawMessage, error) {
		line, _ := json.Marshal(msg)
		if _, err := in.Write(append(line, '\n')); err != nil {
			return nil, err
		}
		if msg["id"] == nil {
			return nil, nil
		}
		if !replies.Scan() {
			return nil, fmt.Errorf("hook: the MCP server ended")
		}
		return append(json.RawMessage(nil), replies.Bytes()...), nil
	}
	id++
	if _, err := send(map[string]any{"jsonrpc": "2.0", "id": id, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "example-agent", "version": "1.2"}}}); err != nil {
		return err
	}
	if _, err := send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		return err
	}
	return calls(func(tool string, arguments map[string]any) (json.RawMessage, error) {
		id++
		line, err := send(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments, "_meta": meta}})
		if err != nil {
			return nil, err
		}
		var reply struct {
			Error  *struct{ Message string } `json:"error"`
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(line, &reply); err != nil || reply.Error != nil || reply.Result.IsError {
			return nil, fmt.Errorf("hook %s: %s", tool, line)
		}
		return line, nil
	})
}

// findString is the first string value under key anywhere in the JSON
// document raw, including JSON documents held in string values.
func findString(raw []byte, key string) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(v any) string {
		switch v := v.(type) {
		case map[string]any:
			if s, ok := v[key].(string); ok && s != "" {
				return s
			}
			for _, c := range v {
				if s := walk(c); s != "" {
					return s
				}
			}
		case []any:
			for _, c := range v {
				if s := walk(c); s != "" {
					return s
				}
			}
		case string:
			return findString([]byte(v), key)
		}
		return ""
	}
	return walk(v)
}

// wakeTicket is the ticket in a wake pointer, as a model reads it: after
// "ticket " or in parentheses.
var wakeTicket = regexp.MustCompile(`(?:ticket |\()([0-9a-f]{64}|[0-9a-f]{8})\b`)

// WakeTicket is the ticket the wake pointer text carries, or "".
func WakeTicket(pointer string) string {
	if m := wakeTicket.FindStringSubmatch(pointer); m != nil {
		return m[1]
	}
	return ""
}
