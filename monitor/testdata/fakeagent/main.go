// Command fakeagent answers the few setup commands OpenAbstractions runs of
// the Claude Code and Codex CLIs, and keeps their settings in the folder each
// CLI reads from its own variable.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func main() {
	codex := strings.Contains(filepath.Base(os.Args[0]), "codex")
	args := os.Args[1:]
	if slices.Equal(args, []string{"--version"}) {
		if codex {
			fmt.Println("codex-cli 0.164.0")
		} else {
			fmt.Println("2.1.308 (Claude Code)")
		}
		return
	}
	if len(args) < 3 || args[0] != "mcp" {
		fail("unsupported command")
	}
	path, key := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), "mcpServers"
	if codex {
		path = filepath.Join(os.Getenv("CODEX_HOME"), "servers.json")
	}
	document := map[string]map[string]any{key: {}}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &document); err != nil {
			fail(err.Error())
		}
	}
	servers := document[key]
	if args[1] != "get" {
		work(filepath.Dir(path))
	}
	switch {
	case args[1] == "add-json": // add-json NAME JSON --scope user
		var entry any
		if _, taken := servers[args[2]]; taken || json.Unmarshal([]byte(args[3]), &entry) != nil {
			fail("MCP server already exists")
		}
		servers[args[2]] = entry
	case args[1] == "remove":
		delete(servers, args[len(args)-1])
	case args[1] == "add": // add NAME -- PROGRAM ARGS...
		servers[args[2]] = map[string]any{"name": args[2], "enabled": true, "disabled_reason": nil,
			"transport":     map[string]any{"type": "stdio", "command": args[4], "args": args[5:], "env": nil, "env_vars": []string{}, "cwd": nil},
			"enabled_tools": nil, "disabled_tools": nil, "startup_timeout_sec": nil, "tool_timeout_sec": nil}
	case args[1] == "get": // get NAME --json
		entry, ok := servers[args[2]]
		if !ok {
			fail("Error: No MCP server named '" + args[2] + "' found.")
		}
		if err := json.NewEncoder(os.Stdout).Encode(entry); err != nil {
			fail(err.Error())
		}
		return
	default:
		fail("unsupported mcp command")
	}
	raw, err := json.Marshal(document)
	if err == nil {
		err = os.WriteFile(path, raw, 0o600)
	}
	if err != nil {
		fail(err.Error())
	}
}

func fail(text string) {
	fmt.Fprintln(os.Stderr, text)
	os.Exit(1)
}

// work stands in for a slow computer. A file named fake-work in the settings
// folder holds how long a change takes, or "hang" for a change that never
// ends; the CLI writes fake-started before it waits.
func work(dir string) {
	raw, err := os.ReadFile(filepath.Join(dir, "fake-work"))
	if err != nil {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "fake-started"), nil, 0o600); err != nil {
		fail(err.Error())
	}
	if strings.TrimSpace(string(raw)) == "hang" {
		select {}
	}
	took, err := time.ParseDuration(strings.TrimSpace(string(raw)))
	if err != nil {
		fail(err.Error())
	}
	time.Sleep(took)
}
