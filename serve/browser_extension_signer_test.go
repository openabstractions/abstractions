package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// A program is a browser for the extension display when its file name is a
// known browser's and its verified signer is that browser's publisher: the
// Authenticode signer name, or a macOS Developer ID Application certificate
// of that organization. An unverified signature, another signer, a signer
// whose name only starts like the browser's, and Chromium, which has no
// publisher, are not.
func TestBrowserSignedNeedsTheBrowsersVerifiedSigner(t *testing.T) {
	chrome := browserOf(`C:\Program Files\Google\Chrome\Application\chrome.exe`)
	firefox := browserOf(`C:\Program Files\Mozilla Firefox\firefox.exe`)
	chromium := browserOf("/usr/bin/chromium")
	for _, c := range []struct {
		name      string
		b         browser
		publisher asks.Publisher
		want      bool
	}{
		{"Chrome's Authenticode signer", chrome, asks.Publisher{Subject: "Google LLC", Trusted: true}, true},
		{"Chrome's Developer ID", chrome, asks.Publisher{Subject: "Developer ID Application: Google LLC (EQHXZ8M8AV)", Trusted: true}, true},
		{"Firefox's signer", firefox, asks.Publisher{Subject: "Mozilla Corporation", Trusted: true}, true},
		{"an unverified Google LLC", chrome, asks.Publisher{Subject: "Google LLC"}, false},
		{"another signer", chrome, asks.Publisher{Subject: "Example Software Ltd", Trusted: true}, false},
		{"a longer signer name", chrome, asks.Publisher{Subject: "Google LLC Tools", Trusted: true}, false},
		{"a Developer ID of a longer name", chrome, asks.Publisher{Subject: "Developer ID Application: Google LLC Tools (AAAAAAAAAA)", Trusted: true}, false},
		{"Firefox's signer on Chrome", chrome, asks.Publisher{Subject: "Mozilla Corporation", Trusted: true}, false},
		{"no signature", chrome, asks.Publisher{}, false},
		{"Chromium", chromium, asks.Publisher{Subject: "Google LLC", Trusted: true}, false},
	} {
		if got := browserSigned(c.b, c.publisher); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	var r runtimeRights
	if _, ok := r.extensionDisplay(`C:\Users\me\Downloads\chrome.exe`, "chrome-extension://"+"abcdefghijklmnopabcdefghijklmnop", asks.Publisher{}); ok {
		t.Error("an unsigned chrome.exe was given an extension display")
	}
	if _, ok := r.extensionDisplay(`C:\Windows\System32\curl.exe`, "chrome-extension://"+"abcdefghijklmnopabcdefghijklmnop", asks.Publisher{Subject: "Microsoft Corporation", Trusted: true}); ok {
		t.Error("curl.exe was given an extension display")
	}
}
