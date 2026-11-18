package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An integration's installer names its helper; the catalogue gives the app.
func TestPrepareIntegrationTakesAnyCatalogueHelper(t *testing.T) {
	for helper, want := range map[string]setup.AgentParty{"oa-claude-integration": "claude", "oa-codex-integration": "codex", "oa-opencode-integration": "opencode"} {
		if got, ok := integrationPartyOfHelper(helper); !ok || got != want {
			t.Fatalf("%s prepared %q (%v), want %q", helper, got, ok, want)
		}
	}
	if got, ok := integrationPartyOfHelper("oa-unknown-integration"); ok {
		t.Fatalf("an unknown helper prepared %q", got)
	}
}

// The host registered while installing is the program the integration's
// administrator-only Panel manifest declares, read from the app manifest its
// installer placed; nothing in it names an app. A user-writable manifest, a
// manifest declaring another program, and an absent host register nothing.
func TestInstalledHostComesFromTheIntegrationDeclaration(t *testing.T) {
	root := t.TempDir()
	local := filepath.Join(root, "Local")
	integrations := filepath.Join(root, "integrations", "oa-drafts-integration")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	helper := filepath.Join(integrations, "oa-drafts-integration.exe")
	write(helper, "MZ")
	host := filepath.Join(local, "Programs", "Drafts", "Drafts.exe")
	write(host, "MZ")
	declare := func(program string) {
		write(filepath.Join(integrations, "oa-drafts-integration.panel-manifest.json"), `{"name":"drafts","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},`+
			`"agent_host":{"program":"`+program+`","signer":"`+draftsHostSigner()+`"}}`)
	}
	write(filepath.Join(local, "Programs", "OpenAbstractions", "apps", "drafts", "openabstractions-application.json"),
		`{"name":"drafts","program":`+quoteJSON(host)+`,"title":"Drafts","start_guidance":"Open Drafts as usual."}`)

	savedHelper, savedCheck, savedFolders := installedIntegrationHelper, integrationManifestCheck, manifestAccountFolders
	savedCatalog, savedSigner := declaredHostOf, officialSigner
	t.Cleanup(func() {
		installedIntegrationHelper, integrationManifestCheck, manifestAccountFolders = savedHelper, savedCheck, savedFolders
		declaredHostOf, officialSigner = savedCatalog, savedSigner
	})
	// The app manifest reader admits a program outside the app's folder
	// through the host the runtime kept from the app's OA-signed Panel
	// manifest; the fixture app has one.
	declaredHostOf = func(_ context.Context, app setup.AppID) (setup.OfficialProgram, bool) {
		return setup.OfficialProgram{LocalAppData: "Programs/Drafts/Drafts.exe", Signer: "Drafts Inc"}, app == "drafts"
	}
	officialSigner = func(string) (string, bool) { return "Drafts Inc", true }
	installedIntegrationHelper = func(party setup.AgentParty) (string, bool) { return helper, party == "drafts" }
	manifestAccountFolders = func() (string, string, error) { return local, filepath.Join(root, "Pictures"), nil }

	// The real check: a manifest this account can write declares nothing.
	declare("Programs/Drafts/Drafts.exe")
	if _, _, err := installedHostDescriptor(t.Context(), "drafts"); err == nil {
		t.Fatal("a user-writable Panel manifest registered a host")
	}

	integrationManifestCheck = func(string) error { return nil }
	got, release, err := installedHostDescriptor(t.Context(), "drafts")
	if err != nil || got.Name != "drafts" || got.Program != host {
		t.Fatalf("the declared host was not registered: %+v, %v", got, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	declare("Programs/Other/Other.exe")
	if _, _, err := installedHostDescriptor(t.Context(), "drafts"); err == nil {
		t.Fatal("an app manifest naming another program than the declaration was registered")
	}
	declare("Programs/Drafts/Drafts.exe")
	if err := os.Remove(host); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installedHostDescriptor(t.Context(), "drafts"); err == nil {
		t.Fatal("an absent host was registered")
	}
}

func quoteJSON(s string) string {
	out, _ := json.Marshal(s)
	return string(out)
}

// draftsHostSigner is a signer of the Drafts fixture's host in a form this
// system checks: the Mac drops a host whose authenticode signer only Windows
// checks.
func draftsHostSigner() string {
	if runtime.GOOS == "darwin" {
		return "publisher:ABCDE12345/com.example.drafts"
	}
	return "authenticode-dn-sha256:3274e033ec485fa437c2dd32dece1ff2e0239de186821285781ddc0f748ba7c8"
}
