package main

import (
	"testing"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
	rwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// A local kind the code never names, added as host-kinds data, is accepted
// by AddHost's checks; a kind no data holds is refused there.
func TestAddHostTakesLocalKindsFromTheCatalogue(t *testing.T) {
	const kind = "example-data-kind"
	router.AddHostKinds(rwire.HostKind{Kind: kind, Title: "Example", Wire: router.WireOpenAICompatible})
	entry := iwire.HostEntry{Name: kind, Kind: kind, Base: "http://127.0.0.1:9"}
	if field := validEntry(entry); field != "" || !localKindRouted(kind) {
		t.Fatalf("a catalogue kind was refused: %q routed=%t", field, localKindRouted(kind))
	}
	if localKindRouted("example-missing-kind") {
		t.Fatal("a kind no catalogue holds is routed")
	}
}
