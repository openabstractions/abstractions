package cacheproducer

import "path/filepath"

const claudeSourceKeyCharacters = 24

// Producer placement and receipt discovery use the same location owner.
func claudePluginPaths(state, key string) (root, receipt string) {
	root = filepath.Join(state, "claude-plugin-"+key)
	return root, root + ".json"
}
