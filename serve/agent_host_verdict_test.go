package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// A verdict is kept with the proof of the image it was read for: the same
// file identity holding other bytes is read afresh, and an image of the app
// that no entry holds any more is forgotten.
func TestAgentHostVerdictFollowsTheImageBytes(t *testing.T) {
	panel := []byte(`{"name":"drafts","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},` +
		`"agent_host":{"program":"Programs/Drafts/Drafts.exe","signer":"` + draftsHostSigner() + `"}}`)
	reads := 0
	honour := true
	saved := agentHostHonoured
	agentHostHonoured = func(string, applicationV3Source) bool { reads++; return honour }
	t.Cleanup(func() { agentHostHonoured = saved })
	d := &applicationDirectory{v3: &applicationV3Registrations{files: map[string]applicationV3ManifestFile{}}}
	first := applicationV3ManifestFile{Panel: panel, Digest: "manifest1", Source: applicationV3Source{FileKey: "volume:file1"}, Image: "aaaa"}
	d.v3.files["drafts"] = first
	d.readAgentHostVerdict("drafts", first)
	d.readAgentHostVerdict("drafts", first)
	if reads != 1 || !d.agentHostVerdictLocked("drafts", "volume:file1", agentHostProof(first)) {
		t.Fatalf("the first image: %d reads", reads)
	}

	// The same file identity with other bytes.
	other := first
	other.Image = "bbbb"
	if d.agentHostVerdictLocked("drafts", "volume:file1", agentHostProof(other)) {
		t.Fatal("other bytes at the same file identity took the earlier verdict")
	}
	honour = false
	d.readAgentHostVerdict("drafts", other)
	if reads != 2 || d.agentHostVerdictLocked("drafts", "volume:file1", agentHostProof(other)) {
		t.Fatalf("other bytes at the same file identity: %d reads", reads)
	}

	// A newer image at another file identity, kept: the earlier one goes.
	d.v3.files["drafts"] = other
	newer := applicationV3ManifestFile{Panel: panel, Digest: "manifest2", Source: applicationV3Source{FileKey: "volume:file2"}, Image: "cccc"}
	d.readAgentHostVerdict("drafts", newer)
	d.v3.files["drafts"] = newer
	third := applicationV3ManifestFile{Panel: panel, Digest: "manifest3", Source: applicationV3Source{FileKey: "volume:file3"}, Image: "dddd"}
	d.readAgentHostVerdict("drafts", third)
	if _, held := d.hostVerdicts.verdicts[agentHostVerdictKey{name: "drafts", key: "volume:file1"}]; held || len(d.hostVerdicts.verdicts) != 2 {
		t.Fatalf("verdicts of images no entry holds stayed: %v", d.hostVerdicts.verdicts)
	}
}

// A newly published state reads its verdict again before it is used, even
// when a verdict for the same image bytes is kept.
func TestPublishingReadsTheHostVerdictAgain(t *testing.T) {
	panel := []byte(`{"name":"drafts","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},` +
		`"agent_host":{"program":"Programs/Drafts/Drafts.exe","signer":"` + draftsHostSigner() + `"}}`)
	reads := 0
	honour := true
	saved := agentHostHonoured
	agentHostHonoured = func(string, applicationV3Source) bool { reads++; return honour }
	t.Cleanup(func() { agentHostHonoured = saved })
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "Drafts.exe"))
	f := applicationV3ManifestFile{Panel: panel, Raw: []byte(`{}`), Digest: strings.Repeat("a", 64),
		Source: applicationV3Source{Program: program, FileKey: "volume:file1", Code: identity.Code{Trusted: true}, Proof: identity.ProofBound}}
	v := legacy.ApplicationDescriptor{Name: "drafts", Program: program, Title: "Drafts"}
	d := &applicationDirectory{v3: &applicationV3Registrations{files: map[string]applicationV3ManifestFile{},
		decode: func([]byte, string, *oasetup.HeldApplicationManifest) (legacy.ApplicationDescriptor, string, error) {
			return v, f.Digest, nil
		}}}
	d.readAgentHostVerdict("drafts", f)
	if reads != 1 || !d.agentHostVerdictLocked("drafts", f.Source.FileKey, agentHostProof(f)) {
		t.Fatalf("the first read: %d reads", reads)
	}
	honour = false
	// A stopped caller ends the publication at the directory lock, after the
	// verdict is read.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d.publishApplicationV3Candidate(ctx, v, f, "operator", "", false, nil)
	if reads != 2 || d.agentHostVerdictLocked("drafts", f.Source.FileKey, agentHostProof(f)) {
		t.Fatalf("after publishing: %d reads", reads)
	}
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
