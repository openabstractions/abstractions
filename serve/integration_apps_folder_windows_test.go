package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
)

// A package installed into the account's OpenAbstractions apps folder runs a
// discovery pass, whose connection check finds what the package carries.
func TestAnAppPackageInstallRunsADiscoveryPass(t *testing.T) {
	run, _ := newIntegrationRun(t)
	programs := filepath.Join(t.TempDir(), "Programs", "OpenAbstractions")
	if err := os.MkdirAll(filepath.Join(programs, "integrations"), 0o700); err != nil {
		t.Fatal(err)
	}
	oasetup.IntegrationAccountRoot = func() string { return filepath.Join(programs, "integrations") }
	passes := make(chan struct{}, 16)
	run.d.afterDiscovery = func(context.Context) {
		select {
		case passes <- struct{}{}:
		default:
		}
	}
	armed := make(chan []string, 16)
	saved := integrationWatchArmed
	integrationWatchArmed = func(folders []string) {
		select {
		case armed <- folders:
		default:
		}
	}
	t.Cleanup(func() { integrationWatchArmed = saved })
	run.d.followIntegrationDiscovery(run.ctx)
	apps := filepath.Join(programs, "apps")
	for watched := false; !watched; {
		select {
		case <-run.ctx.Done():
			t.Fatal("the apps folder's place was never watched")
		case folders := <-armed:
			for _, f := range folders {
				watched = watched || f == programs || f == apps
			}
		}
	}
	for drained := false; !drained; {
		select {
		case <-passes:
		default:
			drained = true
		}
	}
	if err := os.MkdirAll(filepath.Join(apps, "opencode", "plugin", "0.9.1"), 0o700); err != nil {
		t.Fatal(err)
	}
	select {
	case <-passes:
	case <-run.ctx.Done():
		t.Fatal("installing into the apps folder ran no discovery pass")
	}
}

// A program in the account's apps folder is no integration: the removal of
// uninstalled integrations and their connection checks never reach it, so a
// package update that moves its folder keeps its registration.
func TestAProgramInTheAppsFolderIsNoIntegration(t *testing.T) {
	newIntegrationRun(t)
	programs := filepath.Join(t.TempDir(), "Programs", "OpenAbstractions")
	program := filepath.Join(programs, "apps", "opencode", "opencode.exe")
	for _, folder := range []string{filepath.Join(programs, "integrations"), filepath.Dir(program)} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oasetup.IntegrationAccountRoot = func() string { return filepath.Join(programs, "integrations") }
	if folder, ok := underIntegrationRoot(program); ok {
		t.Fatalf("a program in the apps folder counts as the integration in %s", folder)
	}
}
