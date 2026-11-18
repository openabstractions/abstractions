package cacheproducer

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/setupio"
	public "github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
)

// Claude's cache key is an opaque manifest version, separate from OA's public
// release train. Build metadata is deliberately not used as an update signal.
func ClaudeGeneration(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var content []byte
	for _, name := range names {
		content = append(content, []byte(name+"\x00"+PluginHash(files[name])+"\n")...)
	}
	return "oa-cache-" + PluginHash(content)
}

func SetClaudeGeneration(files map[string][]byte) string {
	version := ClaudeGeneration(files)
	var manifest map[string]any
	if json.Unmarshal(files["plugin/.claude-plugin/plugin.json"], &manifest) != nil {
		panic("invalid embedded Claude manifest")
	}
	manifest["version"] = version
	manifest["metadata"] = map[string]string{"oaRelease": "0.8.0"}
	files["plugin/.claude-plugin/plugin.json"] = PluginJSON(manifest)
	return version
}

// The vendor owns this registry and cache. Observe only the exact owned entry;
// never repair cache files or adopt an arbitrary path reported by the CLI.
func ClaudeInstalledFolder(ctx context.Context, entry map[string]json.RawMessage, id, scope, project, version, source string) (string, error) {
	home, err := setupio.ClaudeConfigDir()
	if err != nil {
		return "", err
	}
	folder, err := public.InstalledPluginFolder(ctx, home, id, scope, project, version, source, PluginString(entry, "installPath"), claudePayloadLimit)
	if errors.Is(err, public.ErrCopyDiffers) {
		return "", errors.Join(ErrClaudeUpdate, err)
	}
	return folder, err
}

func verifyClaudePluginCopies(ctx context.Context, folders []string, files map[string][]byte) error {
	if len(folders) == 0 {
		return ErrClaudeUpdate
	}
	for _, folder := range folders {
		if err := VerifyClaudeCopy(ctx, folder, files); err != nil {
			return err
		}
	}
	return nil
}

func readClaudePluginHeld(ctx context.Context, h fileid.Handle) ([]byte, error) {
	return public.ReadHeld(ctx, h, claudePayloadLimit)
}

func VerifyClaudeCopy(ctx context.Context, folder string, files map[string][]byte) error {
	if public.VerifyCopy(ctx, folder, files, "plugin/", claudePayloadLimit) != nil {
		return ErrClaudeUpdate
	}
	return nil
}
