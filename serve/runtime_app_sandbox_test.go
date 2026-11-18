//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

func TestRuntimeAppAdmissionUsesConfiguredListenerNames(t *testing.T) {
	options := runtimeFlags{endpoint: `\\.\pipe\oa-app-fixture`, logEndpoint: `\\.\pipe\oa-app-log`, configEndpoint: `\\.\pipe\oa-app-config`,
		jobEndpoint: `\\.\pipe\oa-app-jobs`, stateDir: t.TempDir()}
	endpoints, err := runtimeAppEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{options.endpoint, options.logEndpoint, options.configEndpoint, options.jobEndpoint,
		options.endpoint + "-model", options.endpoint + "-credentials", options.endpoint + "-rights", options.endpoint + "-inference",
		options.endpoint + "-inference-remote", options.endpoint + "-asks", options.endpoint + "-router", options.endpoint + "-resource-table",
		options.endpoint + "-registry", options.endpoint + "-lend", options.endpoint + "-applications", options.endpoint + "-content",
		options.endpoint + "-opencode-session-messages"} {
		if !slices.Contains(endpoints, endpoint) {
			t.Fatalf("missing actual configured listener %s from %v", endpoint, endpoints)
		}
	}
	if len(endpoints) != 17 {
		t.Fatalf("unexpected extra admitted endpoint: %v", endpoints)
	}
	options.withoutJobs, options.withoutModels = true, true
	endpoints, err = runtimeAppEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(endpoints, options.jobEndpoint) || slices.Contains(endpoints, options.endpoint+"-model") {
		t.Fatalf("disabled services admitted: %v", endpoints)
	}
}

// TestRuntimeAppAdmissionAdmitsNoFixedProfile: before any box exists the
// runtime's application pipes admit no AppContainer. The fixed OpenCode
// profile of earlier releases is admitted nowhere (box admission ruling §1).
func TestRuntimeAppAdmissionAdmitsNoFixedProfile(t *testing.T) {
	state := t.TempDir()
	endpoint := `\\.\pipe\oa-before-setup-` + filepath.Base(state)
	release, err := configureRuntimeAppSandbox(runtimeFlags{endpoint: endpoint, logEndpoint: endpoint + "-logging", configEndpoint: endpoint + "-config", jobEndpoint: endpoint + "-jobs", stateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	if entries, err := os.ReadDir(state); err != nil || len(entries) != 0 {
		t.Fatalf("absent record created state: %v %v", entries, err)
	}
	// Inspect the fixture descriptors, without launching a guest.
	for _, fixture := range []struct {
		name string
		want []string
	}{
		{endpoint, nil}, {endpoint + "-unconfigured", nil},
	} {
		listener, err := listen.Listen(fixture.name)
		if err != nil {
			t.Fatal(err)
		}
		name, err := windows.UTF16PtrFromString(fixture.name)
		if err != nil {
			listener.Close()
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(name, windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			listener.Close()
			t.Fatal(err)
		}
		descriptor, readErr := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
		closeErr := windows.CloseHandle(handle)
		listenerErr := listener.Close()
		if readErr != nil || closeErr != nil || listenerErr != nil {
			t.Fatalf("fixture descriptor read/close: %v %v %v", readErr, closeErr, listenerErr)
		}
		got := regexp.MustCompile(`S-1-15-2(?:-[0-9]+){7}`).FindAllString(descriptor.String(), -1)
		if !slices.Equal(got, fixture.want) {
			t.Fatalf("profile admission for %s = %v, want %v", fixture.name, got, fixture.want)
		}
	}
}

func TestRuntimeAppAdmissionPreservesEndpointAndUnconfiguredStateDefaults(t *testing.T) {
	state := t.TempDir()
	options := runtimeFlags{withoutJobs: true, withoutModels: true}
	if endpoints, err := runtimeAppEndpoints(options); len(endpoints) != 0 || !errors.Is(err, bootstrap.ErrNoTrustedInstallation) {
		t.Fatalf("default wrapper refusal: %v %v", endpoints, err)
	}

	if _, err := os.Stat(filepath.Join(state, "apps")); !os.IsNotExist(err) {
		t.Fatalf("unconfigured state touched: %v", err)
	}
}
