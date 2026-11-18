package main

import (
	"strings"
	"testing"
)

// request = "stream" ([DEF-S5]) marks a method and changes no definition hash;
// a value other than stream, a oneway method and a method of two arguments
// refuse.
func TestRequestStreamAnnotation(t *testing.T) {
	const records = "struct In { 1: required string text }(unknown_fields=\"refuse\")\nstruct Out { 1: required string text }(unknown_fields=\"refuse\")\n"
	service := func(method string) string {
		return head + doc + records + "service S {\n " + method + "\n}(wire_name=\"x.y/s@1\")\n"
	}
	plain, err := parse(service(`Out Put(1: In request)(remote="call")`))
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := parse(service(`Out Put(1: In request)(remote="call",request="stream")`))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Services[0].Methods[0].RequestStream || !streamed.Services[0].Methods[0].RequestStream {
		t.Fatal("request = \"stream\" did not mark its method alone")
	}
	if a, b := definitionHashes(plain), definitionHashes(streamed); a[0] != b[0] {
		t.Fatalf("the annotation changed the definition hash: %v and %v", a, b)
	}
	for method, want := range map[string]string{
		`Out Put(1: In request)(request="whole")`:               `request takes "stream"`,
		`Out Put(1: In request, 2: In other)(request="stream")`: "one argument",
		`oneway void Tell(1: In request)(request="stream")`:     "one argument",
	} {
		if _, err := parse(service(method)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want an error containing %q, got %v", method, want, err)
		}
	}
}
