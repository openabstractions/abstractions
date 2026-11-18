package main

import (
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// A box app the catalogue lists is served by its catalogue connector, whose
// file name family the helper image must match; any other box app is served
// by its own image. Each box reaches the box tools and its earlier spelling
// of the session start tool.
func TestBoxChatsHelperIsTheCatalogueConnector(t *testing.T) {
	var listed integrations.Integration
	for _, e := range integrations.All() {
		if integrations.HelperBase(e, runtime.GOOS) != "" {
			listed = e
			break
		}
	}
	if listed.Name == "" {
		t.Skip("the catalogue lists no connector on this platform")
	}
	helper := integrations.HelperOf(listed.Name)
	chats, ok := genericBoxChats(listed.Name)
	if !ok || chats.box != listed.Name || chats.helper != helper || chats.helperName == nil {
		t.Fatalf("box %s: helper %q, want %q", listed.Name, chats.helper, helper)
	}
	for platform, names := range map[string]map[string]bool{
		"windows": {helper + ".exe": true, helper + "-" + string(make64('a')) + ".exe": true, helper: false,
			"other.exe": false, helper + "-short.exe": false, listed.Name + "x.exe": false},
		"linux":  {helper: true, helper + "-" + string(make64('a')[:32]): true, helper + ".exe": false, helper + "-" + string(make64('a')): false},
		"darwin": {helper: true, "other": false},
	} {
		base := integrations.HelperBase(listed, platform)
		if base == "" {
			continue
		}
		match := helperImageName(base, platform)
		for name, want := range names {
			if base != helper {
				break
			}
			if got := match(name); got != want {
				t.Fatalf("%s: helper file %q admitted %v, want %v", platform, name, got, want)
			}
		}
	}
	if !chats.tools["oa_"+listed.Name+"_session_start"] || !chats.tools["oa_messages_send"] {
		t.Fatalf("box tools of %s: %v", listed.Name, chats.tools)
	}
	own, ok := genericBoxChats("example-box-app")
	// Another developer's box app is served by its own image, whatever its
	// program file is called.
	if !ok || own.helper != "example-box-app" || own.helperName != nil || own.tools["oa_"+listed.Name+"_session_start"] {
		t.Fatalf("unlisted box app: %+v", own)
	}
}

func make64(c byte) []byte {
	b := make([]byte, 64)
	for i := range b {
		b[i] = c
	}
	return b
}
