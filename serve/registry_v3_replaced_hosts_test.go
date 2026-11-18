package main

import (
	"strings"
	"testing"
)

// A recorded replaced binding whose declaration has another binding is
// dropped when the record is read.
func TestReplacedHostBindingNeedsItsDeclarationsBinding(t *testing.T) {
	file := providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: modelHostName, Program: `C:\tools\engines\llamacpp\llamacpp-provider.exe`}}
	other := file
	other.Declaration.Arguments = []string{"other"}
	kept := validReplacedHostBindings(map[string][]replacedHostBinding{modelHostName: {
		{Binding: other.bindingID(), File: file},
		{Binding: file.bindingID(), File: file},
	}})
	if got := kept[modelHostName]; len(got) != 1 || got[0].Binding != file.bindingID() {
		t.Fatalf("kept %+v", got)
	}
}

// A program record keeps within its size: the oldest replaced bindings go
// first and the newest stays.
func TestReplacedHostBindingsKeepTheRecordWithinItsSize(t *testing.T) {
	entry := func(i int) replacedHostBinding {
		file := providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: modelHostName, Program: `C:\p.exe`,
			Arguments: []string{strings.Repeat(string(rune('a'+i)), registrationRecordFileLimit/3)}}}
		return replacedHostBinding{Binding: file.bindingID(), File: file}
	}
	list := []replacedHostBinding{entry(0), entry(1), entry(2), entry(3)}
	newest := list[3].Binding
	payload := registrationProgramPayload{HostBindingsReplaced: map[string][]replacedHostBinding{modelHostName: list}}
	encoded, err := encodeProgramPayloadWithin(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > registrationRecordFileLimit {
		t.Fatalf("the record holds %d bytes", len(encoded))
	}
	left := payload.HostBindingsReplaced[modelHostName]
	if len(left) == 0 || left[len(left)-1].Binding != newest {
		t.Fatalf("left %d bindings, newest kept %t", len(left), len(left) != 0 && left[len(left)-1].Binding == newest)
	}
}

// A program that changes twice before a runtime carries: A to B passes the
// check and B to C is refused. A's binding is refused too, so A's permits
// never reach C.
func TestReplacedHostRefusalCoversEarlierBindings(t *testing.T) {
	file := func(arg string) providerFile {
		return providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: modelHostName, Program: `C:\p.exe`, Arguments: []string{arg}}}
	}
	a, b := file("a"), file("b")
	kept := appendReplacedHost(nil, replacedHostBinding{Binding: a.bindingID(), File: a})
	kept = appendReplacedHost(kept, replacedHostBinding{Binding: b.bindingID(), File: b, Refused: true})
	for _, r := range kept {
		if !r.Refused {
			t.Fatalf("binding %s carries past the refused step", r.Binding)
		}
	}
}
