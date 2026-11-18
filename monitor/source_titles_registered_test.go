package main

import (
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// ComfyUI's image provider, declared by its connector, reads "ComfyUI" in
// a question and in the Models page's engine names.
func TestComfyUIProviderReadsByItsRegisteredApp(t *testing.T) {
	connector := platformProgram(`C:\Apps\ComfyUI\oa-comfyui-connector.exe`)
	provider := platformProgram(`C:\Apps\ComfyUI\oa-comfyui-image-provider.exe`)
	titler := newProgramTitler(nil)
	titler.registered = []fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "comfyui", Program: connector, Title: "ComfyUI"}}}
	titler.providers = []providerState{{DeclarationState: fwire.DeclarationState{DeclaredBy: connector, Declaration: fwire.Declaration{Name: "comfyui-image", Program: provider}}}}
	if got := titler.sourceTitle("comfyui-image"); got != "the app ComfyUI" {
		t.Errorf("question names the source %q", got)
	}
	if got := titler.sourceTitles()["comfyui-image"]; got != "ComfyUI" {
		t.Errorf("Models page names the engine %q", got)
	}
	if words := strings.ToLower(titler.sourceTitle("comfyui-image")); strings.Contains(words, "comfyui-image") {
		t.Errorf("question shows the raw name: %q", words)
	}
}

// ComfyUI's model store, store:comfyui (the store the local-stores
// inventory names for a ComfyUI folder), reads "ComfyUI models" on the
// Models page by the registered app's title.
func TestComfyUIModelStoreReadsByItsRegisteredApp(t *testing.T) {
	connector := platformProgram(`C:\Apps\ComfyUI\oa-comfyui-connector.exe`)
	provider := platformProgram(`C:\Apps\ComfyUI\oa-comfyui-image-provider.exe`)
	titler := newProgramTitler(nil)
	titler.registered = []fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "comfyui", Program: connector, Title: "ComfyUI"}}}
	titler.providers = []providerState{{DeclarationState: fwire.DeclarationState{DeclaredBy: connector, Declaration: fwire.Declaration{Name: "comfyui-image", Program: provider}}}}
	if got := titler.sourceTitles()["comfyui"]; got != "ComfyUI" {
		t.Errorf("Models page names ComfyUI's model store %q", got)
	}
}
