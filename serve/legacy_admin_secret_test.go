package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// An update removes the plaintext admin secrets the standalone asks and
// rights services left, and keeps every other file beside them.
func TestRuntimeStartRemovesLegacyAdminSecrets(t *testing.T) {
	config := t.TempDir()
	for _, service := range []string{"asks", "rights"} {
		dir := filepath.Join(config, "openabstractions", service)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"admin.secret", "kept.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeLegacyAdminSecrets(config)
	removeLegacyAdminSecrets(config)
	for _, service := range []string{"asks", "rights"} {
		dir := filepath.Join(config, "openabstractions", service)
		if _, err := os.Stat(filepath.Join(dir, "admin.secret")); !os.IsNotExist(err) {
			t.Fatalf("%s admin.secret remains: %v", service, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "kept.json")); err != nil {
			t.Fatalf("%s kept.json removed: %v", service, err)
		}
	}
}

// A runtime started on its own state folder leaves the account's files
// alone: the account's admin secrets stay for the account's runtime.
func TestPrivateStateRuntimeStartKeepsAccountAdminSecrets(t *testing.T) {
	skipWithoutScreenSession(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	account, err := os.UserConfigDir()
	if rel, relErr := filepath.Rel(home, account); err != nil || relErr != nil || !filepath.IsLocal(rel) && rel != "." {
		t.Skipf("the account's config folder is not redirectable here: %q %v", account, err)
	}
	var planted []string
	for _, service := range []string{"asks", "rights"} {
		dir := filepath.Join(account, "openabstractions", service)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "admin.secret")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		planted = append(planted, path)
	}
	options, _ := isolatedRuntime(t)
	if options.stateDir == "" {
		t.Fatal("the isolated runtime has no state folder of its own")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	cancel()
	if err := awaitStopped(t, done, "runtime"); err != nil {
		t.Error(err)
	}
	for _, path := range planted {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a private-state start removed %s: %v", path, err)
		}
	}
}
