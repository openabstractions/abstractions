package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
)

// A virtualized or unknown view refuses with exit status 4 and names the
// package; a real view passes.
func TestVirtualizedProfileRefusesWithExitThree(t *testing.T) {
	real := func() (bootstrap.ProfileView, error) { return bootstrap.ProfileView{}, nil }
	if err := oasetup.RefuseVirtualizedProfile("serve runtime", real); err != nil {
		t.Fatalf("real view refused: %v", err)
	}
	for name, probe := range map[string]func() (bootstrap.ProfileView, error){
		"virtualized": func() (bootstrap.ProfileView, error) {
			return bootstrap.ProfileView{Virtualized: true, Family: "Claude_pzs8sxrjxfjjc"}, nil
		},
		"unknown": func() (bootstrap.ProfileView, error) { return bootstrap.ProfileView{}, errors.New("probe failed") },
	} {
		err := oasetup.RefuseVirtualizedProfile("serve runtime", probe)
		var exit *oasetup.ExitError
		if !errors.As(err, &exit) || exit.Code != oasetup.ExitVirtualizedProfile || !strings.Contains(err.Error(), oasetup.WrongRuntimeFirstLine) {
			t.Fatalf("%s view: %v", name, err)
		}
		if name == "virtualized" && !strings.Contains(err.Error(), "Claude_pzs8sxrjxfjjc") {
			t.Fatalf("refusal names no package: %v", err)
		}
	}
}

// From a contained shell, serve runtime on the account's default state exits 4
// before it opens any listener. Elsewhere the check would start a real runtime,
// so it is skipped.
func TestServeRuntimeRefusesAVirtualizedDefaultState(t *testing.T) {
	view, err := bootstrap.CurrentProfileView()
	if err != nil || !view.Virtualized {
		t.Skipf("profile view %s %v: not inside a packaged app", view, err)
	}
	err = serveRuntime([]string{})
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitVirtualizedProfile || !strings.Contains(err.Error(), view.Family) {
		t.Fatalf("serve runtime: %v", err)
	}
}

// From a contained shell, a CLI command that writes the account's default state
// directly exits 4 before it writes anything.
func TestDefaultStateWritersRefuseAVirtualizedView(t *testing.T) {
	view, err := bootstrap.CurrentProfileView()
	if err != nil || !view.Virtualized {
		t.Skipf("profile view %s %v: not inside a packaged app", view, err)
	}
	// The store choice refuses off Linux first; judge its profile refusal as
	// the Linux command would reach it.
	saved := credentialsBackendGOOS
	credentialsBackendGOOS = "linux"
	t.Cleanup(func() { credentialsBackendGOOS = saved })
	for name, run := range map[string]func() error{
		"credentials backend": func() error { return credentialsBackend(io.Discard, io.Discard, "file", "") },
	} {
		err := run()
		var exit *oasetup.ExitError
		if !errors.As(err, &exit) || exit.Code != oasetup.ExitVirtualizedProfile {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
