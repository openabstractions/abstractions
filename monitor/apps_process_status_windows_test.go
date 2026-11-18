//go:build windows

package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
)

type appsProcessDirectory struct {
	fwire.Applications
	listener listen.Listener
	page     fwire.ApplicationPage
}

func (d *appsProcessDirectory) Observe(string, int64) (fwire.ApplicationPage, error) {
	return d.page, nil
}

func (d *appsProcessDirectory) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { d.listener.Close() })
	defer stop()
	dispatch := &fwire.ApplicationsDispatcher{Handler: d}
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return nil
		}
		go func() {
			defer conn.Close()
			call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
			if call != nil {
				defer call.Close()
			}
			if err == nil {
				if reply, err := dispatch.ExchangeFrame(call.Frame); err == nil {
					call.Reply(reply)
				}
			}
		}()
	}
}

func (d *appsProcessDirectory) Close() error { return d.listener.Close() }

func TestAppsRegistrationsReportsLiveProgramWithoutAnnouncement(t *testing.T) {
	own(t)
	// Use a signed Windows executable in temporary fixture paths. The same
	// basename is registered twice so a process-name match cannot pass.
	binary, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"))
	if err != nil {
		t.Fatal(err)
	}
	entry := func(name, title string) fwire.ApplicationEntry {
		program := filepath.Join(t.TempDir(), "ComfyUI.exe")
		if err := os.WriteFile(program, binary, 0o700); err != nil {
			t.Fatal(err)
		}
		return fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Instances: []fwire.ApplicationInstance{},
			Descriptor: fwire.ApplicationDescriptor{Name: name, Program: program, Title: title}}
	}
	comfy, other := entry("comfyui", "ComfyUI"), entry("another-copy", "Another copy")
	unknown := entry("unavailable", "Unavailable executable")
	if err := os.Remove(unknown.Descriptor.Program); err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(options *host.Options) {
		endpoint := options.ConfigEndpoint + "-apps-process-directory"
		listener, err := listen.Listen(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		options.Applications = &appsProcessDirectory{listener: listener, page: fwire.ApplicationPage{
			Outcome: fwire.ApplicationOutcomePage, Cursor: "process-test", Applications: []fwire.ApplicationEntry{comfy, other, unknown},
		}}
		options.ApplicationsEndpoint = endpoint
	})
	process := exec.Command(comfy.Descriptor.Program, "-n", "120", "127.0.0.1")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if process.ProcessState == nil {
			_ = process.Process.Kill()
			_ = process.Wait()
		}
	})
	panel := newTestPanel(t).handler("test-key")
	read := func(query string) map[string]string {
		t.Helper()
		response := panelRequest(t, panel, "/apps/registrations?source=applications&wait_ms=0"+query, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("Apps response = %d: %s", response.Code, response.Body)
		}
		page := decodePanel[appsRegistrationPage](t, response.Code, response.Body.Bytes())
		if page.Outcome != "page" || page.IdentityError != "" || len(page.Entries) != 3 {
			t.Fatalf("Apps snapshot = %+v", page)
		}
		states := make(map[string]string)
		for _, entry := range page.Entries {
			if len(entry.Application.Instances) != 0 {
				t.Fatalf("observed process gained an application instance: %+v", entry)
			}
			states[entry.Name] = entry.ProcessStatus
		}
		return states
	}
	if states := read(""); states["comfyui"] != "" {
		t.Fatalf("plain directory read includes process status: %v", states)
	}
	if states := read("&process=true"); states["comfyui"] != "running" || states["another-copy"] != "stopped" || states["unavailable"] != "unknown" {
		t.Fatalf("running registered program and same-name copy: %v", states)
	}
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = process.Wait()
	if states := read("&process=true"); states["comfyui"] != "stopped" {
		t.Fatalf("registration after process exit: %v", states)
	}
	if states, err := observeAppsProcesses(t.Context(), "unrelated-account", []string{comfy.Descriptor.Program}); err == nil || len(states) != 0 {
		t.Fatalf("unassociated process observation = %v, %v", states, err)
	}
}
