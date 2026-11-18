package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A program whose move was skipped keeps its file at its name, whatever the
// reason, and no longer stays running; a moved one does.
func TestUpgradeKeptAfterMoveStopsEverySkippedProgram(t *testing.T) {
	folders := []string{filepath.Join("C:", "OA"), filepath.Join("C:", "OA2")}
	kept := []string{"panel.exe", "openabstractions-mcp.exe"}
	for _, tc := range []struct {
		reason  string
		atName  []string
		running []string
	}{
		{"both moved", nil, kept},
		{"tools folder let go", []string{"panel.exe", "openabstractions-mcp.exe"}, nil},
		{"record or admission failed", []string{"panel.exe", "openabstractions-mcp.exe"}, nil},
		{"bytes not vouched for one program", []string{"openabstractions-mcp.exe"}, []string{"panel.exe"}},
		{"skipped in the second folder only", []string{"panel.exe@2"}, []string{"openabstractions-mcp.exe"}},
	} {
		at := map[string]bool{}
		for _, name := range tc.atName {
			folder := folders[0]
			if n, ok := strings.CutSuffix(name, "@2"); ok {
				name, folder = n, folders[1]
			}
			at[filepath.Join(folder, "tools", name)] = true
		}
		got := oasetup.UpgradeKeptAfterMove(kept, folders, func(p string) bool { return at[p] })
		if !slices.Equal(got, tc.running) {
			t.Errorf("%s: kept running %q, want %q", tc.reason, got, tc.running)
		}
	}
}
