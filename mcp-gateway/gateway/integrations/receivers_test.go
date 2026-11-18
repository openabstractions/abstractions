package integrations

import (
	"reflect"
	"testing"
)

// A catalogue label translates a person's word into its own entry's helper
// only. A label shaped as another app's name, or a word another entry
// already claims, would take messages addressed elsewhere and is dropped.
func TestReceiverWordsNameOnlyTheirOwnEntry(t *testing.T) {
	entries, words := parse([]byte(`{"integrations":[
		{"name":"claude","title":"Claude","signer":"openabstractions-release","helper_images":{"windows":"oa-claude-integration.exe"},
		 "labels":["claude","Claude Code"]},
		{"name":"codex","title":"Codex","signer":"openabstractions-release","helper_images":{"windows":"oa-codex-integration.exe"},
		 "labels":["codex","notes","oa-claude-integration","claude","Claude Code","Codex CLI"]}]}`))
	if len(entries) != 2 {
		t.Fatalf("entries = %v", entries)
	}
	want := map[string]int{"Claude": 0, "claude": 0, "Claude Code": 0, "Codex": 1, "codex": 1, "Codex CLI": 1}
	if !reflect.DeepEqual(words, want) {
		t.Fatalf("receiver words = %v, want %v", words, want)
	}
	if got := entries[1].Labels; !reflect.DeepEqual(got, []string{"codex", "Codex CLI"}) {
		t.Fatalf("codex labels = %v", got)
	}
	shipped, _ := parse(document)
	for _, e := range shipped {
		original := map[string][]string{"claude": {"claude", "Claude Code", "claude code"}, "codex": {"codex"}, "opencode": {"opencode"}}[e.Name]
		if !reflect.DeepEqual(e.Labels, original) {
			t.Fatalf("shipped %s labels = %v, want %v", e.Name, e.Labels, original)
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
