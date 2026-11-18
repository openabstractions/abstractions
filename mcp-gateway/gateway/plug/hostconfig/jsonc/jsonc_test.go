package jsonc

import (
	"bytes"
	"strings"
	"testing"
)

// Nesting is bounded by the document alone: a document nested a million
// levels deep parses, decodes and writes back without exhausting the stack.
func TestDeepNestingNeedsNoStack(t *testing.T) {
	const depth = 1_000_000
	for _, pair := range [][2]string{{"[", "]"}, {`{"a":`, "}"}} {
		text := []byte(strings.Repeat(pair[0], depth) + "1" + strings.Repeat(pair[1], depth))
		root, err := Parse(text)
		if err != nil {
			t.Fatalf("%s: %v", pair[0], err)
		}
		if root.Length != len(text) {
			t.Fatalf("%s: root spans %d of %d bytes", pair[0], root.Length, len(text))
		}
		if out := Stringify(Decode(root)); !bytes.Equal(out, text) {
			t.Fatalf("%s: written back differs", pair[0])
		}
	}
	// Indented text grows with the square of the depth; ten thousand levels
	// still pass through the same explicit stack.
	deep := strings.Repeat("[", 10_000) + strings.Repeat("]", 10_000)
	root, err := Parse([]byte(deep))
	if err != nil {
		t.Fatal(err)
	}
	out := Indent(Decode(root), " ")
	inner := "\n" + strings.Repeat(" ", 9_999) + "[]\n" + strings.Repeat(" ", 9_998) + "]"
	if !bytes.Contains(out, []byte(inner)) || !bytes.HasSuffix(out, []byte("\n ]\n]")) || bytes.Count(out, []byte("\n")) != 2*9_999 {
		t.Fatalf("indented tail %q", out[len(out)-20:])
	}
	if _, err := Parse([]byte(strings.Repeat("[", depth))); err == nil {
		t.Fatal("an unclosed deep document parsed")
	}
}

// The explicit-stack parser keeps the shapes, ranges and errors of a
// nested document with comments and trailing commas.
func TestNestedDocumentShapes(t *testing.T) {
	text := []byte("// c\n{\"a\": [1, {\"b\": [], \"c\": {}},], /* x */ \"d\": {\"e\": \"f\",},}\n")
	root, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(Stringify(Decode(root))); got != `{"a":[1,{"b":[],"c":{}}],"d":{"e":"f"}}` {
		t.Fatalf("decoded %s", got)
	}
	if got := string(Indent(Decode(root), "  ")); got != "{\n  \"a\": [\n    1,\n    {\n      \"b\": [],\n      \"c\": {}\n    }\n  ],\n  \"d\": {\n    \"e\": \"f\"\n  }\n}" {
		t.Fatalf("indented %q", got)
	}
	e := root.Find("d", "e")
	if e == nil || string(text[e.Offset:e.End()]) != `"f"` || e.Parent.Kind != propertyNode || e.Parent.Parent != root.Find("d") {
		t.Fatalf("d.e node %+v", e)
	}
	property := root.Find("a").Parent
	if string(text[property.Offset:property.End()]) != `"a": [1, {"b": [], "c": {}},]` {
		t.Fatalf("property range %q", text[property.Offset:property.End()])
	}
	for document, reason := range map[string]string{
		`{"a" 1}`: "colon expected", `[1 2]`: "comma expected", `{1:2}`: "property name expected",
		`[1,,]`: "value expected", `{"a":[}`: "value expected", `[1] x`: "content after the document",
	} {
		_, err := Parse([]byte(document))
		if parsed, ok := err.(*syntaxError); !ok || parsed.Reason != reason {
			t.Errorf("%s: %v, want %s", document, err, reason)
		}
	}
}
