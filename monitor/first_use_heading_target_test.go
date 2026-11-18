package main

import (
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// firstUseHeadingSamples holds one resource per first-use action and the
// target its heading must name; "" marks an action whose words name none.
// Every first-use action needs a row, so a new one is decided here.
var firstUseHeadingSamples = map[string]struct{ resource, target string }{
	"abstraction.asks/question.answer":                  {"apps", ""},
	"abstraction.credentials/apply":                     {"credential:deepseek", "DeepSeek"},
	"abstraction.download/operation.restart":            {"download", ""},
	"abstraction.facade/application.message":            {"app:codex", "“codex”"},
	"abstraction.facade/application.message_full_tools": {"app:notes/chat/main", "notes"},
	"abstraction.facade/application.message_start":      {"app:codex/start:" + strings.Repeat("b", 64), "codex"},
	"abstraction.facade/application.receive":            {"app:notes", "“notes”"},
	"abstraction.facade/command.propose":                {"comfyui", ""},
	"abstraction.facade/command.read":                   {"comfyui", ""},
	"abstraction.facade/command.reveal":                 {"comfyui", ""},
	"abstraction.inference/complete":                    {"host:llama-cpp", ""},
	"abstraction.job/acceptance.submit":                 {"job:inference", ""},
	"abstraction.model/lookup":                          {"hf", "Hugging Face"},
	"abstraction.router/inventory.read":                 {"models", ""},
	"abstraction.router/resident.load":                  {"llama-cpp", ""},
	"abstraction.router/resident.unload":                {"llama-cpp", ""},
	"abstraction.storage/content.remove":                {grants.ContentRemoveAccount, ""},
	"abstraction.storage/content.write":                 {"output:image", ""},
	"abstraction.storage/lend":                          {"engine:llama-cpp", "in \u201cllama-cpp\u201d"},
}

// A first-use question's heading names the target its words name, so a
// rewording cannot leave out who or what the permission reaches.
func TestFirstUseHeadingsNameTheirTarget(t *testing.T) {
	var list strings.Builder
	for _, d := range grants.PermissionDefinitions() {
		if d.FirstUse == wire.PermissionFirstUseNone {
			continue
		}
		sample, ok := firstUseHeadingSamples[d.Action]
		if !ok {
			t.Errorf("first-use action %s has no heading sample", d.Action)
			continue
		}
		heading := firstUseHeadingPhrase(newProgramTitler(nil), d.Action, sample.resource)
		if sample.target != "" && !strings.Contains(heading, sample.target) {
			t.Errorf("%s on %s: heading %q leaves out %q", d.Action, sample.resource, heading, sample.target)
		}
		list.WriteString("Allow App to " + heading + "?\n")
	}
	if out := os.Getenv("OA_FIRST_USE_HEADINGS"); out != "" {
		if err := os.WriteFile(out, []byte(list.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
