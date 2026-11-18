package main

import (
	"os"
	"path/filepath"
	"testing"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// The runtime's table: a Temp folder and a repeated call go to an agent; a
// command, an unknown word, the home folder, a key folder, a link into one,
// a missing path, a wildcard pattern and OA's own folder go to the person.
func TestActionApprovalAnswerableTable(t *testing.T) {
	home, err := layout.AccountHome()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	state := t.TempDir()
	protected := []string{state}
	folder := func(targets ...string) askswire.ActionApproval {
		return askswire.ActionApproval{Kind: askswire.ActionApprovalKindOutsideFolder, Tool: "external_directory", Targets: targets, Context: "c"}
	}
	link := filepath.Join(work, "keys")
	linked := os.Symlink(filepath.Join(home, ".ssh"), link) == nil
	for name, c := range map[string]struct {
		action askswire.ActionApproval
		agent  bool
	}{
		"temp folder":   {folder(work), true},
		"repeated call": {askswire.ActionApproval{Kind: askswire.ActionApprovalKindRepeatedCall, Tool: "doom_loop", Context: "c"}, true},
		"command":       {askswire.ActionApproval{Kind: askswire.ActionApprovalKindOther, Tool: "bash", Context: "c"}, false},
		"unknown kind":  {askswire.ActionApproval{Kind: askswire.ActionApprovalKind(99), Tool: "x", Context: "c"}, false},
		"home folder":   {folder(home), false},
		"key folder":    {folder(filepath.Join(home, ".ssh")), false},
		"missing path":  {folder(filepath.Join(work, "missing", "deeper")), false},
		"own state":     {folder(state), false},
		"no folder":     {folder(), false},
		// OpenCode names a folder as the folder joined with "*"; the plugin
		// sends the folder, and a pattern that reaches the runtime goes to
		// the person.
		"opencode pattern": {folder(filepath.Join(work, "*")), false},
	} {
		if got := actionApprovalAnswerable(c.action, protected) == nil; got != c.agent {
			t.Errorf("%s: agent may answer %v, want %v", name, got, c.agent)
		}
	}
	if linked && actionApprovalAnswerable(folder(link), protected) == nil {
		t.Error("a link into .ssh went to an agent")
	}
}
