package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	appwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// The declaration a 0.9.0.4 ComfyUI connector sends (its listener, the image
// profile, no wire) builds no route on this build. It becomes a reason-only
// host: a picture request that nothing else serves hears that the
// integration is too old, and one warning names the app and what is missing.
func TestOldComfyUIConnectorDeclarationSaysTheIntegrationIsTooOld(t *testing.T) {
	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	entry, err := localApplicationHostEntry("comfyui", "comfyui", "http://127.0.0.1:8188", []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	f := providerFile{Declaration: hostDeclaration(entry), DeclaredBy: "comfyui", Source: declarationSourceProduct}
	_, buildErr := f.routerHost()
	// The 0.9.0.4 connector's registered program, comfyui-connector.exe in
	// the node pack folder, signed with OpenAbstractions' release key, which
	// the trust check the protected names use accepts in that folder.
	directory := &applicationDirectory{descriptors: map[string]appwire.ApplicationDescriptor{
		"comfyui": {Name: "comfyui", Program: `C:\Users\person\ComfyUI\custom_nodes\comfyui-openabstractions\comfyui-connector.exe`, Title: "ComfyUI"}}}
	reads := 0
	p := &runtimeProviders{registrationDirectory: func() *applicationDirectory { return directory },
		outdatedTrust: func(_ context.Context, program string) error {
			reads++
			if program != `C:\Users\person\ComfyUI\custom_nodes\comfyui-openabstractions\comfyui-connector.exe` {
				t.Errorf("trust read for %q", program)
			}
			return nil
		}}
	// An answer read for a caller that ended is not kept.
	ended, end := context.WithCancel(context.Background())
	end()
	if p.outdatedIntegrationHost(ended, f, buildErr) == nil || reads != 1 {
		t.Fatalf("reads %d after an ended caller", reads)
	}
	reads = 0
	host := p.outdatedIntegrationHost(context.Background(), f, buildErr)
	if host == nil {
		t.Fatalf("no reason-only host; build error %v", buildErr)
	}
	r := router.New(host)
	if err := r.SurveyContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "OpenAbstractions for ComfyUI is too old for this version of OpenAbstractions. Install its current version, then try again."
	if d, _ := r.Route(router.Request{Model: "flux", Profile: router.ProfileImage}); d.Host != "" || d.Why != want {
		t.Fatalf("decision %+v", d)
	}
	line := logged.String()
	if strings.Count(line, "level=WARN") != 1 || !strings.Contains(line, "app=comfyui") || !strings.Contains(line, "provider registration") {
		t.Fatalf("log %q", line)
	}
	if p.outdatedIntegrationHost(context.Background(), f, buildErr) == nil || reads != 1 {
		t.Fatalf("the declarer's image was read %d times for two builds", reads)
	}
	if p.outdatedIntegrationHost(context.Background(), f, errors.New("other")) != nil {
		t.Fatal("a declaration that failed for another cause became a reason-only host")
	}
}

// A declaring program that is not proven to be OpenAbstractions' own hears
// the reason under its own title, with no word of ours in front of it: a foreign
// app that calls itself Claude, and a program whose signer cannot be read.
func TestAnUnprovenDeclarerReadsMadeForAnOlderVersion(t *testing.T) {
	entry, err := localApplicationHostEntry("claude-lookalike", "comfyui", "http://127.0.0.1:8188", []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	f := providerFile{Declaration: hostDeclaration(entry), DeclaredBy: "claude-lookalike", Source: declarationSourceProduct}
	_, buildErr := f.routerHost()
	for name, verdict := range map[string]error{
		"untrusted":  oasetup.ErrImageUntrusted,
		"unreadable": errors.New("the signer could not be read"),
	} {
		t.Run(name, func(t *testing.T) {
			directory := &applicationDirectory{descriptors: map[string]appwire.ApplicationDescriptor{
				"claude-lookalike": {Name: "claude-lookalike", Program: `C:\Users\a\lookalike.exe`, Title: "Claude"}}}
			p := &runtimeProviders{registrationDirectory: func() *applicationDirectory { return directory },
				outdatedTrust: func(context.Context, string) error { return verdict }}
			host := p.outdatedIntegrationHost(context.Background(), f, buildErr)
			if host == nil {
				t.Fatal("no reason-only host")
			}
			want := "The connection between Claude and OpenAbstractions was made for an older version of OpenAbstractions. Install its current version, then try again."
			if got := host.Unavailable(); got != want {
				t.Fatalf("reason %q", got)
			}
		})
	}
}

// A 0.8.1 part declares no host of its own: its connector registers the
// comfyui app through applications@3 and announces it. The host an earlier
// release recorded in hosts.json, which this runtime keeps as a host
// declaration with no declarer, names a kind this runtime no longer builds.
// It becomes a reason-only host under the registered app of that kind, read
// by the same rule as any other.
func TestARecordedHostOfAGoneKindSaysTheConnectionIsTooOld(t *testing.T) {
	f := providerFile{Declaration: hostDeclaration(iwire.HostEntry{Name: "comfyui", Kind: "comfyui", Base: "http://127.0.0.1:8188",
		Profiles: []string{router.ProfileImage}}), Source: declarationSourceOperator}
	_, buildErr := f.routerHost()
	connector := `C:\Users\person\ComfyUI\custom_nodes\comfyui-openabstractions\comfyui-connector.exe`
	directory := &applicationDirectory{descriptors: map[string]appwire.ApplicationDescriptor{
		"comfyui": {Name: "comfyui", Program: connector, Title: "ComfyUI"}}}
	for _, c := range []struct {
		name  string
		trust error
		want  string
	}{
		{"release signed", nil, "OpenAbstractions for ComfyUI is too old for this version of OpenAbstractions. Install its current version, then try again."},
		{"unproven", oasetup.ErrImageUntrusted, "The connection between ComfyUI and OpenAbstractions was made for an older version of OpenAbstractions. Install its current version, then try again."},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &runtimeProviders{registrationDirectory: func() *applicationDirectory { return directory },
				outdatedTrust: func(_ context.Context, program string) error {
					if program != connector {
						t.Errorf("trust read for %q", program)
					}
					return c.trust
				}}
			host := p.outdatedIntegrationHost(context.Background(), f, buildErr)
			if host == nil {
				t.Fatalf("no reason-only host; build error %v", buildErr)
			}
			if got := host.Unavailable(); got != c.want {
				t.Fatalf("reason %q", got)
			}
		})
	}
}

// A program that holds no registration and writes a row of a gone kind reads
// under its own file name, unproven, never under the app of that kind.
func TestAnUnregisteredProgramsGoneKindRowBorrowsNoAppsName(t *testing.T) {
	writer := "/home/person/tools/writer.exe"
	if runtime.GOOS == "windows" {
		writer = `C:\Users\person\tools\writer.exe`
	}
	f := providerFile{Declaration: hostDeclaration(iwire.HostEntry{Name: "comfyui", Kind: "comfyui", Base: "http://127.0.0.1:8188",
		Profiles: []string{router.ProfileImage}}), DeclaredBy: writer, Source: declarationSourceOperator}
	_, buildErr := f.routerHost()
	directory := &applicationDirectory{descriptors: map[string]appwire.ApplicationDescriptor{
		"comfyui": {Name: "comfyui", Program: `C:\Users\person\ComfyUI\custom_nodes\comfyui-openabstractions\comfyui-connector.exe`, Title: "ComfyUI"}}}
	p := &runtimeProviders{registrationDirectory: func() *applicationDirectory { return directory },
		outdatedTrust: func(context.Context, string) error { return nil }}
	host := p.outdatedIntegrationHost(context.Background(), f, buildErr)
	want := "The connection between writer.exe and OpenAbstractions was made for an older version of OpenAbstractions. Install its current version, then try again."
	if host == nil || host.Unavailable() != want {
		t.Fatalf("host %+v", host)
	}
	// A program whose file name equals the app's name borrows neither its
	// title nor its signer proof.
	for _, by := range []string{`C:\Users\person\tools\comfyui`, "/tmp/comfyui"} {
		if !filepath.IsAbs(by) {
			continue
		}
		f.DeclaredBy = by
		host = p.outdatedIntegrationHost(context.Background(), f, buildErr)
		want = "The connection between comfyui and OpenAbstractions was made for an older version of OpenAbstractions. Install its current version, then try again."
		if host == nil || host.Unavailable() != want {
			t.Fatalf("%s: host %+v", by, host)
		}
	}
}
