//go:build windows

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// hostPieceStart names a chat lifecycle start call in a host piece's source.
var hostPieceStart = regexp.MustCompile(`['"](oa_chat_start|oa_[a-z0-9-]+_session_start)['"]`)

// hostPieceMost is the most bytes read from one host piece file.
const hostPieceMost = 4 << 20

// placedStartTool is the start call the host piece the agent's connection
// placed makes, read from its source in the plug's records folder
// (<gateway state>/<slug>-mod), and where it was read. When no placed host
// piece names one, from says so and the call is the one offered lists.
func placedStartTool(slug string, offered []string) (tool, from string) {
	state, err := layout.GatewayState()
	if err != nil {
		return offeredStartTool(offered, "no placed host piece could be looked for ("+err.Error()+")")
	}
	return startToolIn(filepath.Join(state, slug+"-mod"), offered)
}

// offeredStartTool is the start call of a helper without a placed host piece:
// the generic oa_chat_start when the helper lists it, else the app's own
// oa_<app>_session_start an older helper lists, else the generic one.
func offeredStartTool(offered []string, why string) (tool, from string) {
	if !slices.Contains(offered, "oa_chat_start") {
		for _, name := range offered {
			if strings.HasPrefix(name, "oa_") && strings.HasSuffix(name, "_session_start") {
				return name, why + "; the helper's own list"
			}
		}
	}
	return "oa_chat_start", why + "; the generic oa_chat_start"
}

// startToolIn reads the first start call a .js or .mjs file under root
// names, in lexical order, following no link.
func startToolIn(root string, offered []string) (tool, from string) {
	found := ""
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return filepath.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 || d.IsDir() || !(strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".mjs")) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > hostPieceMost {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if m := hostPieceStart.FindSubmatch(raw); m != nil {
			tool, found = string(m[1]), path
		}
		return nil
	})
	if found == "" {
		return offeredStartTool(offered, "no placed host piece under "+root+" names a start call")
	}
	return tool, found
}
