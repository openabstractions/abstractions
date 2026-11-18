package nativecli

import (
	"bytes"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// legacyAgentApplications is the hard-coded list the catalogue replaced. The functions below are the old
// bodies, kept to show the catalogue-driven answers equal them.
var legacyAgentApplications = []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"}

func legacyTitle(party string) string {
	return map[string]string{"claude": "Claude", "codex": "Codex", "opencode": "OpenCode"}[party]
}

func legacyBase(application, platform string) string {
	for _, base := range legacyAgentApplications {
		if application == base {
			return base
		}
		if versionedAgentImages(platform) && strings.HasPrefix(application, base+"-") && validAgentDigest(strings.TrimPrefix(application, base+"-"), 16) {
			return base
		}
	}
	return ""
}

func legacyName(leaf, platform string) string {
	for _, base := range legacyAgentApplications {
		if (platform == "windows" && identity.SamePathName(leaf, base+".exe")) || (versionedAgentImages(platform) && leaf == base) {
			return base
		}
		if versionedAgentImages(platform) && strings.HasPrefix(leaf, base+"-") {
			digest := strings.TrimPrefix(leaf, base+"-")
			if validAgentDigest(digest, 32) {
				return base + "-" + digest[:32]
			}
		}
	}
	return ""
}

func legacyDeclaration(base string) string {
	for _, app := range legacyAgentApplications {
		if app == base {
			return strings.TrimSuffix(strings.TrimPrefix(app, "oa-"), "-integration")
		}
	}
	return ""
}

func legacyReceiver(label string) string {
	switch strings.TrimSpace(label) {
	case "Claude", "claude", "Claude Code", "claude code":
		return "oa-claude-integration"
	case "Codex", "codex":
		return "oa-codex-integration"
	case "OpenCode", "opencode":
		return "oa-opencode-integration"
	}
	return label
}

// TestCatalogueAgentsEqualLegacyTable checks the three catalogue names and a
// name outside the catalogue answer every roster question as before, so no
// app gains or loses the ability to message.
func TestCatalogueAgentsEqualLegacyTable(t *testing.T) {
	if got := integrations.Helpers(); strings.Join(got, ",") != strings.Join(legacyAgentApplications, ",") {
		t.Fatalf("bases = %v, want %v", got, legacyAgentApplications)
	}
	hex16, hex32 := strings.Repeat("ab", 16), strings.Repeat("cd", 32)
	names := []string{"oa-example-integration", "example", "", "oa-claude", "OA-CLAUDE-INTEGRATION"}
	for _, b := range legacyAgentApplications {
		names = append(names, b, b+".exe", strings.ToUpper(b)+".EXE", b+"-"+hex16, b+"-"+hex32, b+"-x", legacyDeclaration(b))
	}
	for _, platform := range []string{"windows", "darwin", "linux"} {
		for _, n := range names {
			if got, want := agentApplicationBase(n, platform), legacyBase(n, platform); got != want {
				t.Errorf("%s base(%q) = %q, want %q", platform, n, got, want)
			}
			if got, want := agentApplicationName(n, platform), legacyName(n, platform); got != want {
				t.Errorf("%s name(%q) = %q, want %q", platform, n, got, want)
			}
		}
	}
	for _, n := range names {
		if got, want := integrations.NameOf(n), legacyDeclaration(n); got != want {
			t.Errorf("declaration(%q) = %q, want %q", n, got, want)
		}
		title, ok := integrations.TitleOf(n)
		party := legacyDeclaration(n)
		if want := legacyTitle(party); title != want || ok != (party != "") {
			t.Errorf("title(%q) = %q %v, want %q", n, title, ok, want)
		}
		if got, want := integrations.HelperOf(n), legacyBase("oa-"+n+"-integration", runtime.GOOS); got != want {
			t.Errorf("party(%q) = %q, want %q", n, got, want)
		}
	}
	for _, label := range []string{"Claude", "claude", "Claude Code", "claude code", " Codex ", "codex", "OpenCode", "opencode", "CLAUDE", "Example", "oa-claude-integration", ""} {
		if got, want := integrations.ReceiverOf(label), legacyReceiver(label); got != want {
			t.Errorf("receiver(%q) = %q, want %q", label, got, want)
		}
	}
	for _, program := range []string{
		`C:\x\agent-integrations\oa-codex-integration.exe.0a1b.tmp.previous`,
		`C:\x\agent-integrations\OA-CLAUDE-INTEGRATION.EXE.ff.tmp.previous.previous`,
		`C:\x\agent-integrations\oa-example-integration.exe.0a.tmp.previous`,
	} {
		title, moved := MovedAgentImage(program)
		want := ""
		for _, b := range legacyAgentApplications {
			if strings.Contains(strings.ToLower(program), b+".exe.") {
				want = legacyTitle(legacyDeclaration(b))
			}
		}
		if title != want || moved != (want != "") {
			t.Errorf("moved(%q) = %q %v, want %q", program, title, moved, want)
		}
	}
}

// TestCatalogueCopyMatchesInstaller keeps the compiled catalogue equal to the
// shipped source in installer/integrations/.
func TestCatalogueCopyMatchesInstaller(t *testing.T) {
	shipped, err := os.ReadFile(privateInput(t, "..", "..", "..", "installer", "integrations", "integrations.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := os.ReadFile(filepath.Join("..", "integrations", "integrations.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shipped, compiled) {
		t.Fatal("mcp-gateway/gateway/integrations/integrations.json differs from installer/integrations/integrations.json")
	}
}
