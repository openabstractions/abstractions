package main

import (
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	router "github.com/openabstractions/abstraction-router/go"
)

// When Lemonade and the model host's picture server both list a model, a
// pick answers Lemonade, which serve orders first; a pick whose allowed
// hosts name the picture server answers the picture server.
func TestPictureServerAnswersOnlyWhenAllowedNamesIt(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	signedByRuntimeSigner(t, program)
	machine := installedPerMachine(t)
	shipped := func(name, file string) providerFile {
		t.Helper()
		path := filepath.Join(machine, shippedFixtureProgram(file))
		if err := os.WriteFile(path, []byte("MZ"), 0o755); err != nil {
			t.Fatal(err)
		}
		f := pictureProviderFile(path, name, "user.Z-Image-Turbo")
		f.Source = declarationSourceInstallation
		return f
	}
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
	mediated := map[string]mediatedProvider{}
	// The picture server registers first; serve's order still puts Lemonade first.
	for _, file := range []providerFile{shipped("modelhost-media", "modelhostd.exe"), shipped("lemonade-image", "lemonaded.exe")} {
		if field := validProviderDeclaration(file.Declaration); field != "" {
			t.Fatalf("%s declaration refused: %s", file.Declaration.Name, field)
		}
		p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
		p.supervisors[file.Declaration.Name].readiness = wire.DeclarationReadinessReady
		mediated[file.bindingID()] = mediatedProvider{Endpoint: "oa-" + file.Declaration.Name, Ready: true}
	}
	p.setMediated(mediated)
	routes := router.New(p.nativeInferenceHosts()...)
	routes.Survey()
	pick := func(allowed ...string) *router.Decision {
		request := router.Request{Op: router.OpRoute, Model: "user.Z-Image-Turbo", Profile: router.ProfileImage}
		if allowed != nil {
			request.Hosts = &allowed
		}
		d, _ := routes.Route(request)
		return d
	}
	if d := pick(); d.Verdict != router.WouldLoad || d.Host != "lemonade-image" {
		t.Fatalf("with both servers listing the model, the pick answered %s %q (%s), want lemonade-image", d.Verdict, d.Host, d.Why)
	}
	if d := pick("modelhost-media"); d.Verdict != router.WouldLoad || d.Host != "modelhost-media" {
		t.Fatalf("with allowed naming the picture server, the pick answered %s %q (%s), want modelhost-media", d.Verdict, d.Host, d.Why)
	}
}
