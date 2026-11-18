package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Every catalogue entry with a helper here is answered by the read form; the
// read runs and reports its own result, never the refusal of an unknown name.
// An unknown name and extra arguments are refused with status 2.
func TestInstalledConnectionCommandAnswersEveryCatalogueEntryByForm(t *testing.T) {
	answered := 0
	for _, e := range integrations.All() {
		if integrations.HelperOf(e.Name) == "" {
			continue
		}
		answered++
		for _, args := range [][]string{
			{"--read-" + e.Name + "-connection"},
			{"--connect-" + e.Name},
			{"-prepare-" + e.Name + "-integration", "receipt.json"},
			{"-prepare-" + e.Name + "-integration=receipt.json"},
		} {
			cmd, matched, err := parseInstalledConnectionCommand(args)
			if !matched || err != nil || string(cmd.connection.party) != e.Name || cmd.connection.title != e.Title {
				t.Fatalf("%q: matched %v, err %v, connection %+v", args, matched, err, cmd.connection)
			}
		}
		cmd, matched, refused := parseInstalledConnectionCommand([]string{"--read-" + e.Name + "-connection"})
		var stderr bytes.Buffer
		code := runInstalledConnectionCommand(cmd, refused, &stderr)
		if !matched || code == 2 || strings.Contains(stderr.String(), "names no integration") {
			t.Fatalf("read of %s was refused: status %d, %s", e.Name, code, stderr.String())
		}
	}
	if answered == 0 {
		t.Fatal("the catalogue gave no entry with a helper on this platform")
	}

	for _, args := range [][]string{
		{"--read-x-connection"},
		{"--connect-x"},
		{"-prepare-x-integration", "receipt.json"},
		{"--read-opencode-connection", "extra"},
		{"--connect-opencode", "-native=false"},
		{"-prepare-opencode-integration"},
	} {
		cmd, matched, refused := parseInstalledConnectionCommand(args)
		var stderr bytes.Buffer
		if !matched || refused == nil || runInstalledConnectionCommand(cmd, refused, &stderr) != 2 {
			t.Fatalf("%q was not refused: matched %v, err %v", args, matched, refused)
		}
	}
	for _, args := range [][]string{{"-prepare-integration", "oa-opencode-integration", "r"}, {"-addr", "x"}, {}} {
		if _, matched, _ := parseInstalledConnectionCommand(args); matched {
			t.Fatalf("%q matched an installed-connection form", args)
		}
	}
}
