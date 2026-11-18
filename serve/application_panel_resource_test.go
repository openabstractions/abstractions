package main

import (
	"bytes"
	"testing"
)

// The Panel manifest is a second named resource of the same image: present,
// it reads beside the application manifest; absent, it reads nil.
func TestApplicationPanelResourceReadsBesideTheManifest(t *testing.T) {
	app, panel := []byte(`{"app":1}`), []byte(`{"panel":1}`)
	for _, plus := range []bool{false, true} {
		both := namedResourcesPE(plus, []string{applicationManifestResourceName, applicationPanelResourceName}, [][]byte{app, panel})
		got, err := readApplicationManifestResource(bytes.NewReader(both), int64(len(both)))
		if err != nil || !bytes.Equal(got, app) {
			t.Fatalf("manifest beside a Panel manifest: %q %v", got, err)
		}
		got, err = readApplicationPanelResource(bytes.NewReader(both), int64(len(both)))
		if err != nil || !bytes.Equal(got, panel) {
			t.Fatalf("Panel manifest: %q %v", got, err)
		}
		only := namedResourcesPE(plus, []string{applicationManifestResourceName}, [][]byte{app})
		got, err = readApplicationPanelResource(bytes.NewReader(only), int64(len(only)))
		if err != nil || got != nil {
			t.Fatalf("an image without a Panel manifest: %q %v", got, err)
		}
		big := namedResourcesPE(plus, []string{applicationManifestResourceName, applicationPanelResourceName}, [][]byte{app, bytes.Repeat([]byte("x"), 65537)})
		if _, err := readApplicationPanelResource(bytes.NewReader(big), int64(len(big))); err == nil {
			t.Fatal("an oversized Panel manifest was read")
		}
	}
}
