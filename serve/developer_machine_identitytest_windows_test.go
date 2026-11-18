//go:build oa_identitytest && windows

package main

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// developerMachineForTest makes this test binary a developer machine's build
// in OpenAbstractions' install folder: Developer Mode on, and the folder
// holding both the test binary and the test's temporary folders counted as
// changeable by machine owners alone, as Program Files is on an
// installation. The Sandbox lane proves the real placement.
func developerMachineForTest(t *testing.T) {
	t.Helper()
	self := testProgram(t)
	install := commonFolder(filepath.Dir(self), t.TempDir())
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
}

// commonFolder is the deepest folder holding both a and b.
func commonFolder(a, b string) string {
	for folder := filepath.Clean(a); ; folder = filepath.Dir(folder) {
		rel, err := filepath.Rel(folder, b)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return folder
		}
		if filepath.Dir(folder) == folder {
			return folder
		}
	}
}

// keepDeclaredOpenCodeFixture keeps OpenCode's declaring image, an unsigned
// developer build beside the test binary, whose box declaration pins
// program at hostProgram under the account's local application data with a
// vendor key; program's bytes count as signed with that key. Its Panel
// carries an agent section, as the shipped OpenCode declaration does.
func keepDeclaredOpenCodeFixture(t *testing.T, options runtimeFlags, applicationHost *applicationsHost, program, hostProgram string) {
	t.Helper()
	signer := "authenticode-dn-sha256:" + strings.Repeat("3c", 32)
	// The stamp sets program's bytes apart from the test binary, which is
	// also the unsigned runtime.
	stampBoxedOpenCodeFixture(t, program)
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	identity.IdentityTestTrust(t, map[string]identity.Code{digest: {Organization: "OpenCode fixture", CommonName: "OpenCode fixture", Country: "LV"}})
	identity.IdentityTestPublisherKeys(t, map[string]string{digest: signer})
	declaring := copyTestBinaryTo(t, t.TempDir(), "oa-opencode-integration")
	app := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "opencode", Title: "OpenCode",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	panel := registration.EncodePanelManifest(&registration.PanelManifest{Name: "opencode", Panel: &registration.PanelDeclaration{
		Sections: []registration.PanelSection{{ID: "assistant", Title: "Assistant", Kind: registration.PanelSectionKindAgent}}}, Box: &registration.BoxDeclaration{
		Widenings: []registration.BoxWidening{
			{Kind: "ancestor-attributes", Reason: "The app reads the attributes of every folder above it"},
			{Kind: "write-attributes", Reason: "The app opens every module it imports with write-attributes access"}},
		Host: &registration.AgentHost{Program: hostProgram, Signer: signer}}})
	if err := plugtest.StampNamedResources(declaring, map[string][]byte{plugtest.ApplicationManifestResource: app, plugtest.PanelManifestResource: panel}); err != nil {
		t.Fatal(err)
	}
	keepStampedOpenCodeFixture(t, options, applicationHost, declaring, program)
}
