package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// standinRuntime is the openabstractions command as Setup's chat step meets
// it: provider list answers the declarations of the package roots the
// runtime has read, and models host records the hosted object.
type standinRuntime struct {
	packages string
	hosted   [][]string
	listed   int
}

func (r *standinRuntime) run(_ context.Context, args ...string) ([]byte, error) {
	switch {
	case len(args) > 1 && args[0] == "provider" && args[1] == "list":
		r.listed++
		var list fwire.DeclarationList
		list.Outcome = fwire.DeclarationListOutcomePage
		for _, pkg := range setup.InstalledEnginePackages(r.packages) {
			for _, facet := range pkg.Providers {
				list.Declarations = append(list.Declarations, fwire.DeclarationState{
					Declaration: fwire.Declaration{Name: facet.Name, Program: pkg.Program, Endpoint: facet.Endpoint,
						Transport: fwire.DeclarationTransportNative, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider},
					DeclaredBy: pkg.Program, Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider,
					Described: []fwire.ServiceState{}})
			}
		}
		return json.Marshal(list)
	case len(args) > 1 && args[0] == "models" && args[1] == "hosts":
		return []byte(`[{"Name":"coding","Store":"oa-chat-1","Object":"object-1"}]`), nil
	case len(args) > 1 && args[0] == "models" && args[1] == "host":
		r.hosted = append(r.hosted, args)
		return []byte(`{"steps":[]}`), nil
	}
	return nil, errors.New("the stand-in runtime has no command " + strings.Join(args, " "))
}

// placeStandinPackage writes a package root whose provider is a stand-in
// the core has never heard of, serving chat.
func placeStandinPackage(t *testing.T, packages string) string {
	t.Helper()
	root := filepath.Join(packages, "acmechat")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	declaration := `{"program":"acmechat-provider.exe","providers":[{"name":"acmechat-chat","arguments":["serve","--endpoint","{endpoint}"],` +
		`"endpoint":"acmechat-chat","services":["abstraction.inference/chat@1"],"guarantees":[],"activation":"on_demand","resources":[],` +
		`"models":[],"required_extensions":[],"engines":[{"id":"acmechat","name":"Acme chat"}],"recipes":[],"config_keys":[]}],` +
		`"servers":[],"remotes":[],"applications":[]}`
	if err := os.WriteFile(filepath.Join(root, "declaration.json"), []byte(declaration), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "acmechat-provider.exe"), []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// Setup's chat step on a PC with no chat package installs the catalogue's
// default chat package with the one installer, waits until the runtime
// lists the package's provider, and places the model with the
// general models host command, naming no engine and no program. The package
// the installer places carries a stand-in provider no core code names.
func TestSetupChatStepInstallsAndRegistersAnyChatPackage(t *testing.T) {
	packages := filepath.Join(t.TempDir(), "tools", "engines")
	account := filepath.Join(t.TempDir(), "account-engines")
	rt := &standinRuntime{packages: account}
	var asked []string
	p := &servicePanel{
		enginePackagesDir: func() (string, error) { return packages, nil },
		enginePackageInstaller: func(_ context.Context, pkg setup.CatalogPackage) ([]byte, error) {
			asked = append(asked, pkg.Name)
			root := placeStandinPackage(t, account)
			return json.Marshal(map[string]string{"folder": root, "provider": "acmechat-chat"})
		},
		chatPackageRecordPath: filepath.Join(t.TempDir(), "modelhost-chat", "chat-package.json"),
		modelHostOA:           rt.run,
	}
	if state := p.chatEngineState(t.Context()); state.Staged || !state.Bundled.Available {
		t.Fatalf("a PC with no chat package reads %+v", state)
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	pkg, err := p.ensureChatPackage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := setup.DefaultEnginePackage(setup.ModalityChat)
	if !slices.Equal(asked, []string{def.Name}) || pkg.Provider != "acmechat-chat" || pkg.Name != "acmechat" {
		t.Fatalf("the installer was asked for %v and the step found %+v", asked, pkg)
	}
	if state := p.chatEngineState(t.Context()); !state.Staged || state.Path != pkg.Root {
		t.Fatalf("the installed package reads %+v", state)
	}
	if _, err := p.modelHostOpenAbstractions(t.Context(), modelHostHostArgs("oa-chat-1", "object-1", nil, "coding")...); err != nil {
		t.Fatal(err)
	}
	if len(rt.hosted) != 1 || slices.ContainsFunc(rt.hosted[0], func(a string) bool { return a == "--engine" || a == "--program" }) {
		t.Fatalf("the model was hosted with %v", rt.hosted)
	}
	// Setup records the package and provider names, never the folder.
	record, err := os.ReadFile(p.chatPackageRecordPath)
	if err != nil || string(record) != `{"package":"`+def.Name+`","provider":"acmechat-chat"}` {
		t.Fatalf("the chat package record is %s, %v", record, err)
	}
	// A second step finds the package through its registration and installs
	// nothing.
	if _, err := p.ensureChatPackage(t.Context()); err != nil || len(asked) != 1 {
		t.Fatalf("the second step: %v, installer asked %v", err, asked)
	}
	// The Presenter's start with a hosted model and the package installed
	// changes nothing.
	if err := p.refreshModelHost(t.Context()); err != nil || len(asked) != 1 {
		t.Fatalf("the Presenter start: %v, installer asked %v", err, asked)
	}
}

// Without internet and without a local copy the one installer fails, and
// the step shows the decided sentence with the catalogue's title and size.
func TestSetupChatStepWithoutThePackageSaysWhatChatNeeds(t *testing.T) {
	packages := filepath.Join(t.TempDir(), "tools", "engines")
	p := &servicePanel{
		enginePackagesDir: func() (string, error) { return packages, nil },
		enginePackageInstaller: func(context.Context, setup.CatalogPackage) ([]byte, error) {
			return nil, errors.New("the download service cannot reach the address")
		},
		chatPackageRecordPath: filepath.Join(t.TempDir(), "chat-package.json"),
		modelHostOA:           (&standinRuntime{packages: packages}).run,
	}
	_, err := p.ensureChatPackage(t.Context())
	var missing *setup.EngineMissing
	if !errors.As(err, &missing) || missing.Sentence != "Chat needs OpenAbstractions for llama.cpp (75 MB), and it could not be downloaded." {
		t.Fatalf("the step answered %v", err)
	}
}

// No Go source of the core's Setup names the stand-in, and no Setup source
// runs an engine program's own verbs.
func TestSetupNamesNoEnginePackage(t *testing.T) {
	// --no-index: a published checkout and a copy without a repository search
	// the same files.
	out, err := exec.CommandContext(t.Context(), "git", "grep", "--no-index", "-n", "-I", "-E",
		`\bacmechat\b|modelhostd|"engine", "pin"|--media-package|"--bundle"`, "--", "*.go", ":!*_test.go").CombinedOutput()
	if len(out) > 0 {
		t.Fatalf("core Setup code names an engine program or verb:\n%s", out)
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Skipf("git grep is not available here: %v", err)
	}
}
