package integrations

import (
	"reflect"
	"strings"
	"testing"
)

// A catalogue entry translates its own title and name into its helper only.
// An entry carries no signer, labels are read by no runtime, and a word
// another entry already claims is dropped. An earlier release's further words
// keep reaching their entry.
func TestReceiverWordsNameOnlyTheirOwnEntry(t *testing.T) {
	entries, words := parse([]byte(`{"integrations":[
		{"name":"claude","title":"Claude","application":"oa-claude-integration",
		 "labels":["Claude Code"]},
		{"name":"codex","title":"claude","application":"oa-codex-integration"}]}`))
	if len(entries) != 2 {
		t.Fatalf("entries = %v", entries)
	}
	want := map[string]int{"Claude": 0, "claude": 0, "codex": 1, "Claude Code": 0, "claude code": 0}
	if !reflect.DeepEqual(words, want) {
		t.Fatalf("receiver words = %v, want %v", words, want)
	}
	shipped, _ := parse(document)
	for _, e := range shipped {
		if e.Signer != "" || len(e.Labels) != 0 {
			t.Fatalf("shipped %s carries signer %q and labels %v", e.Name, e.Signer, e.Labels)
		}
	}
}

// The compiled catalogue decodes at build time, and a document that does not
// decode is reported unreadable.
func TestCompiledCatalogueDecodes(t *testing.T) {
	if !Readable() || len(All()) == 0 {
		t.Fatal("the compiled integration catalogue does not decode")
	}
	if _, words := parse([]byte(`{"integrations":[{"name":"x"}]}`)); words != nil {
		t.Fatal("an undecodable catalogue reads as readable")
	}
}

// Each entry's registered name is its own: an entry whose application another
// entry already lists is skipped, and the shipped catalogue lists each once.
func TestCatalogueApplicationNamesAreUnique(t *testing.T) {
	entries, _ := parse([]byte(`{"integrations":[
		{"name":"one","title":"One","application":"oa-one-integration"},
		{"name":"two","title":"Two","application":"oa-one-integration"}]}`))
	if len(entries) != 1 || entries[0].Name != "one" {
		t.Fatalf("entries = %v, want only one", entries)
	}
	shipped, _ := parse(document)
	seen := map[string]bool{}
	for _, e := range shipped {
		if e.Application == "" || seen[e.Application] {
			t.Fatalf("shipped %s lists application %q twice or not at all", e.Name, e.Application)
		}
		seen[e.Application] = true
		// Every shipped entry is OpenAbstractions' own, so the runtime's
		// signer check holds its name. Another maker's entry brings its
		// publisher, checked by product.SameSigner, before it ships.
		if !strings.HasPrefix(e.Application, "oa-") || !strings.HasSuffix(e.Application, "-integration") {
			t.Fatalf("shipped %s registers %q, a name of another maker, with no publisher to check", e.Name, e.Application)
		}
	}
}
