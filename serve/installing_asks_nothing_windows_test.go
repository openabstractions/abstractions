//go:build windows

package main

import (
	"testing"

	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// openQuestions lists the text of every question the person would see now.
func openQuestions(run *unsignedRun) []string {
	var out []string
	for _, r := range run.f.a.book.List(true) {
		out = append(out, r.Key+": "+r.Text)
	}
	return out
}

// Installing an integration, and updating it from a preview or from 0.9.0,
// leaves no question open: the install record of the account that ran the
// installer is the consent. Each path counts the open questions, so a new
// question on any of them fails here.
func TestInstallingAndUpdatingAskNothing(t *testing.T) {
	const want = 0
	paths := map[string]func(t *testing.T, run *unsignedRun, folder string){
		"fresh install": func(t *testing.T, run *unsignedRun, folder string) {
			writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "A", InstalledBy: run.d.owner})
			run.discover(t)
		},
		"update from a preview": func(t *testing.T, run *unsignedRun, folder string) {
			writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "A", InstalledBy: run.d.owner})
			run.discover(t)
			writeUnsignedImage(t, run.program, "ComfyUI", true)
			run.discover(t)
		},
		"update from 0.9.0": func(t *testing.T, run *unsignedRun, folder string) {
			run.discover(t)
			run.keep(t)
			writeUnsignedImage(t, run.program, "ComfyUI", true)
			writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
			run.discover(t)
		},
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			run, root := newIntegrationRun(t)
			run.d.takeOverName = run.f.a.rights.takeOverName
			folder := placeIntegration(t, run, root)
			path(t, run, folder)
			if _, _, ok := run.entry(); !ok {
				t.Fatal("the installed integration is not registered")
			}
			if got := openQuestions(run); len(got) != want {
				t.Fatalf("%s left %d questions open, want %d: %q", name, len(got), want, got)
			}
		})
	}
}
