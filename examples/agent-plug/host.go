// Package example is the reference plug's Host: the fixture agent program
// example-agent as its plug knows it. Copy this module, and replace the
// Host's methods with your own program's layout, running check, chats and
// turn command.
//
// Its Panel manifest declares a signer for the agent program, so the
// contract test runs with stand-ins only in a build with the tag
// oa_identitytest:
//
//	go test -tags oa_identitytest ./...
package example

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

// The _meta keys example-agent's hooks put on every tool call.
const (
	MetaChat  = "example/session"
	MetaTitle = "example/title"
	// MetaFolder is the absolute folder the chat runs in.
	MetaFolder = "example/folder"
)

// Host is example-agent installed under Root: its executable in Root/bin,
// its settings file Root/settings.json, and Root/running while a window of
// it is open.
type Host struct {
	Root string
	// Plug is the plug program the settings file starts as the MCP server.
	Plug string
}

var _ plug.Host = Host{}

// HomeVariable names example-agent's home folder in the plug's environment.
// example-agent's hooks set it when they start the plug.
const HomeVariable = "OA_EXAMPLE_AGENT_HOME"

// Home is example-agent's home folder: HomeVariable when it is set, and
// example-agent under the person's configuration folder otherwise.
func Home() string {
	if home := os.Getenv(HomeVariable); home != "" {
		return home
	}
	config := plug.ReadPersonFolders().Config
	if config == "" {
		return ""
	}
	return filepath.Join(config, "example-agent")
}

// Executable is example-agent's program file under root.
func Executable(root string) string {
	name := "example-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(root, "bin", name)
}

func (h Host) settings() string { return filepath.Join(h.Root, "settings.json") }

// Program finds example-agent's executable and reads its version file.
func (h Host) Program(context.Context) (plug.Program, error) {
	path := Executable(h.Root)
	if _, err := os.Stat(path); err != nil {
		return plug.Program{}, plug.ErrNotFound
	}
	version, _ := os.ReadFile(filepath.Join(h.Root, "bin", "version"))
	return plug.Program{Path: path, Install: h.Root, Version: strings.TrimSpace(string(version))}, nil
}

// Running reports whether example-agent's running file exists.
func (h Host) Running(context.Context) (bool, error) {
	_, err := os.Stat(filepath.Join(h.Root, "running"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, plug.ErrUnavailable
}

// TurnCommand continues a closed chat with "example-agent resume", in the
// chat's folder when the chat reported one that exists, and queues a turn
// for an open chat with "example-agent queue".
func (h Host) TurnCommand(_ context.Context, t plug.Turn) (plug.Command, error) {
	exe := Executable(h.Root)
	if t.Resume != nil {
		if t.Resume.HostChat == "" {
			return plug.Command{}, plug.ErrUnsupported
		}
		dir := h.Root
		if l := t.Resume.Chat.Launch; l != nil {
			if info, err := os.Stat(l.Cwd); err == nil && info.IsDir() {
				dir = l.Cwd
			}
		}
		return plug.Command{Program: exe, Args: []string{"--home", h.Root, "resume", t.Resume.HostChat, t.Pointer}, Dir: dir}, nil
	}
	return plug.Command{Program: exe, Args: []string{"--home", h.Root, "queue", t.Inbox, t.Pointer}, Dir: h.Root}, nil
}

// ChatLifecycle: example-agent's hooks call oa_chat_start and oa_chat_end.
func (Host) ChatLifecycle() bool { return true }

// ChatOf reads the chat example-agent's hooks name in each call's _meta,
// beside the other entries an MCP client adds there.
func (Host) ChatOf(_ context.Context, meta []byte) (messages.ChatBinding, error) {
	var m map[string]any
	if json.Unmarshal(meta, &m) != nil {
		return messages.ChatBinding{}, plug.ErrNotFound
	}
	chat, _ := m[MetaChat].(string)
	title, _ := m[MetaTitle].(string)
	if chat == "" {
		return messages.ChatBinding{}, plug.ErrNotFound
	}
	binding := messages.ChatBinding{ChatID: chat, ChatTitle: title}
	if folder, _ := m[MetaFolder].(string); filepath.IsAbs(folder) {
		binding.Launch = &messages.ChatLaunch{Session: chat, Origin: messages.ChatOriginCli, Cwd: folder, Mode: messages.ChatModeDefault}
	}
	return binding, nil
}

// Settings is example-agent's settings file: the MCP server each chat starts.
type Settings struct {
	MCP struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	} `json:"mcp"`
}

// Connection reports whether the settings file starts this plug.
func (h Host) Connection(context.Context) (plug.Connection, error) {
	raw, err := os.ReadFile(h.settings())
	if errors.Is(err, os.ErrNotExist) {
		return plug.Connection{Detail: "OpenAbstractions is not in example-agent's settings."}, nil
	}
	if err != nil {
		return plug.Connection{}, plug.ErrUnavailable
	}
	var s Settings
	if json.Unmarshal(raw, &s) != nil || s.MCP.Command != h.Plug {
		return plug.Connection{Detail: "example-agent's settings start another MCP server."}, nil
	}
	return plug.Connection{Connected: true}, nil
}

// UpdateConnection writes the settings file that starts this plug.
func (h Host) UpdateConnection(context.Context) error {
	var s Settings
	s.MCP.Command = h.Plug
	s.MCP.Args = []string{}
	raw, _ := json.Marshal(s)
	if err := os.WriteFile(h.settings(), raw, 0o600); err != nil {
		return plug.ErrUnavailable
	}
	return nil
}

// RemoveConnection deletes the settings file.
func (h Host) RemoveConnection(context.Context) error {
	if err := os.Remove(h.settings()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return plug.ErrUnavailable
	}
	return nil
}
