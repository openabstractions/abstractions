//go:build windows

package main

import (
	"strings"
	"testing"
)

// End to end: the helper process's oa_messages_send with "Claude Code"
// reaches the real Prepare, which resolves the other name the kept Claude
// manifest declares and lists Claude's chat to choose from.
func TestAnOtherNameReachesTheRuntimeFromTheHelperSend(t *testing.T) {
	// The kept Claude manifest's host counts, as for an image in the
	// administrator-only folder of its name.
	honoured := agentHostHonoured
	agentHostHonoured = func(name string, _ applicationV3Source) bool { return name == routingClaude }
	t.Cleanup(func() { agentHostHonoured = honoured })

	rig := newChooseChatRig(t, "other-name-sender", "Pictures")
	d := rig.run.d
	d.mu.RLock()
	program := d.descriptors[routingClaude].Program
	d.mu.RUnlock()
	file := applicationV3ManifestFile{Panel: builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), Digest: "fixture-claude", Source: applicationV3Source{Program: program, FileKey: "fixture:claude"}}
	d.mu.Lock()
	d.keptManifestFile = func(name string) (applicationV3ManifestFile, bool) {
		if name == routingClaude {
			return file, true
		}
		if d.v3 == nil {
			return applicationV3ManifestFile{}, false
		}
		kept, ok := d.v3.files[name]
		return kept, ok
	}
	d.mu.Unlock()
	d.readAgentHostVerdict(routingClaude, file)

	// inbox_open waits for the names read: the helper then sends the word
	// as written.
	if _, text := rig.call("oa_messages_inbox_open", map[string]any{}); !strings.Contains(text, "The agent apps you can message by these names: ") {
		t.Fatalf("the names read did not answer:\n%s\n%s", text, rig.diagnostics.String())
	}
	out, text := rig.send(map[string]any{"receiver": "Claude Code", "kind": "note", "body": "Please check the draft."})
	choices, _ := out["choices"].([]any)
	if out["outcome"] != "chat_required" || len(choices) != 1 || !strings.Contains(text, "Pictures") {
		t.Fatalf("Claude Code did not reach Claude's chat: %v\n%s\n%s", out, text, rig.diagnostics.String())
	}
}
