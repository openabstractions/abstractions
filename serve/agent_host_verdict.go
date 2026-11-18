package main

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	identity "github.com/openabstractions/abstraction-identity"
)

// agentHostVerdicts holds, per app name and held image, whether that image's
// agent_host declaration is honoured, with the proof of the image it was
// read for. Verdicts live in memory only; each image is read once, outside
// the directory lock, at its Keep and at registry load. A verdict whose
// proof differs from the image asked about counts as not read.
type agentHostVerdicts struct {
	mu       sync.Mutex
	verdicts map[agentHostVerdictKey]agentHostVerdict
	unread   map[agentHostVerdictKey]bool
}

type agentHostVerdictKey struct{ name, key string }

type agentHostVerdict struct {
	proof    string
	honoured bool
}

// agentHostProof names the bytes of f's image and manifest: the kept
// manifest digest, the image digest the registration pinned and its code
// proof.
func agentHostProof(f applicationV3ManifestFile) string {
	return fmt.Sprintf("%s|%s|%s|%+v|%v", f.Digest, f.Image, f.Source.ImageSHA256, f.Source.Code, f.Source.Proof)
}

// agentHostHonoured reports whether the image f names may declare its app's
// agent_host: an image directly in the administrator-only integrations folder
// of its name, or one OpenAbstractions' own publisher signed.
var agentHostHonoured = func(name string, src applicationV3Source) bool {
	if machineIntegrationAnswers(src.Program, name) {
		return true
	}
	return ownpublisher.Signed(identity.ImageEvidence{Program: src.Program, FileKey: src.FileKey, Code: src.Code, Proof: src.Proof})
}

// readAgentHostVerdict reads the verdict for name's image in f when f
// declares an agent_host and the verdict is not yet known. The caller holds
// no directory lock.
func (d *applicationDirectory) readAgentHostVerdict(name string, f applicationV3ManifestFile) {
	d.readAgentHostVerdictOf(name, f, false)
}

// readAgentHostVerdictAgain reads the verdict for name's image in f whatever
// is kept for it, as a newly published state needs.
func (d *applicationDirectory) readAgentHostVerdictAgain(name string, f applicationV3ManifestFile) {
	d.readAgentHostVerdictOf(name, f, true)
}

// readAgentHostVerdictOf reads the verdict for name's image in f; again reads
// it even when a verdict with the same proof is kept.
func (d *applicationDirectory) readAgentHostVerdictOf(name string, f applicationV3ManifestFile, again bool) {
	if f.Panel == nil || f.Source.FileKey == "" {
		return
	}
	panel, err := parseKeptPanel(f.Panel, name, f.Raw)
	if err != nil || panel == nil || panel.AgentHost == nil {
		return
	}
	k := agentHostVerdictKey{name: name, key: f.Source.FileKey}
	proof := agentHostProof(f)
	v := &d.hostVerdicts
	v.mu.Lock()
	known, ok := v.verdicts[k]
	v.mu.Unlock()
	if ok && known.proof == proof && !again {
		return
	}

	honoured := agentHostHonoured(name, f.Source)
	kept := ""
	d.mu.RLock()
	if d.v3 != nil {
		kept = d.v3.files[name].Source.FileKey
	}
	d.mu.RUnlock()
	v.mu.Lock()
	if v.verdicts == nil {
		v.verdicts = map[agentHostVerdictKey]agentHostVerdict{}
	}
	v.verdicts[k] = agentHostVerdict{proof: proof, honoured: honoured}
	delete(v.unread, k)
	// Images of name no entry holds any more are forgotten: only this image
	// and the one kept now stay.
	for other := range v.verdicts {
		if other.name == name && other.key != k.key && other.key != kept {
			delete(v.verdicts, other)
			delete(v.unread, other)
		}
	}
	v.mu.Unlock()
}

// readAgentHostVerdicts reads the verdict of every kept image that declares
// an agent_host, as at registry load.
func (d *applicationDirectory) readAgentHostVerdicts(ctx context.Context) {
	if !d.lockRead(ctx) {
		return
	}
	files := map[string]applicationV3ManifestFile{}
	if d.v3 != nil {
		for name, f := range d.v3.files {
			if f.Panel != nil {
				files[name] = f
			}
		}
	}
	d.mu.RUnlock()
	v := &d.hostVerdicts
	v.mu.Lock()
	for k := range v.verdicts {
		if f, ok := files[k.name]; !ok || f.Source.FileKey != k.key {
			delete(v.verdicts, k)
			delete(v.unread, k)
		}
	}
	v.mu.Unlock()
	for name, f := range files {
		d.readAgentHostVerdict(name, f)
	}
}

// agentHostVerdictLocked reports whether name's image key, with proof, has
// an honoured agent_host. A verdict not yet read, or read for other bytes
// at key, counts as not honoured, with one log line per image.
func (d *applicationDirectory) agentHostVerdictLocked(name, key, proof string) bool {
	k := agentHostVerdictKey{name: name, key: key}
	v := &d.hostVerdicts
	v.mu.Lock()
	defer v.mu.Unlock()
	verdict, known := v.verdicts[k]
	if known && verdict.proof == proof {
		return verdict.honoured
	}
	if !v.unread[k] {
		if v.unread == nil {
			v.unread = map[agentHostVerdictKey]bool{}
		}
		v.unread[k] = true
		log.Printf("applications: whether %s's agent_host is honoured is not read yet; it shows its own title", name)
	}
	return false
}

// agentHostVerdictStateLocked reports whether name's image key, with proof,
// has an honoured agent_host, and whether its verdict is not read yet. A
// verdict read for other bytes counts as not read yet: the new bytes are
// pending until their verdict is read.
func (d *applicationDirectory) agentHostVerdictStateLocked(name, key, proof string) (honoured, pending bool) {
	v := &d.hostVerdicts
	v.mu.Lock()
	verdict, known := v.verdicts[agentHostVerdictKey{name: name, key: key}]
	v.mu.Unlock()
	if !known || verdict.proof != proof {
		return false, true
	}
	return verdict.honoured, false
}
