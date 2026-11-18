package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
)

// An app's Panel manifest is the second signed document beside its
// application manifest (ruling 2026-11-27 panel-declarations, ruling 0): the
// settings it owns and the Panel sections it declares. Registration reads it
// from the same held image, refuses a malformed one, and keeps its bytes in
// the app's manifest file, so Keep covers both documents and a change to
// either is a manifest change. A kept document that a later runtime cannot
// read is treated as none, with one log line.

// parseApplicationPanel checks raw against the application manifest's name
// and against the commands appManifest, that manifest's bytes, offers. An
// image without the document declares nothing.
func parseApplicationPanel(raw []byte, application string, appManifest []byte) (*registrationwire.PanelManifest, error) {
	if raw == nil {
		return nil, nil
	}
	return manifest.ParsePanelManifest(raw, application, applicationOffers(appManifest))
}

// applicationOffers is the commands an application manifest's offers
// declare, read as keptClassDeclaredRaw reads a stored manifest. A manifest
// that does not decode offers none, so a section input naming a command
// refuses.
func applicationOffers(raw []byte) []appmodel.DeclaredCommand {
	current, _ := applicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return nil
	}
	return m.Offers.Commands
}

// panelManifestDigest is sha256:<hex> over the document's canonical encoding.
func panelManifestDigest(v *registrationwire.PanelManifest) string {
	sum := sha256.Sum256(registrationwire.EncodePanelManifest(v))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// panelParsed caches parsed kept Panel manifests by the SHA-256 of the app's
// name, its application manifest and the Panel manifest's bytes, so a config
// lookup does not decode either document again.
var panelParsed = struct {
	sync.Mutex
	byDigest map[[32]byte]*registrationwire.PanelManifest
}{byDigest: map[[32]byte]*registrationwire.PanelManifest{}}

// panelParsedCap bounds the cache; a full cache starts over.
const panelParsedCap = 256

func parseKeptPanel(raw []byte, name string, appManifest []byte) (*registrationwire.PanelManifest, error) {
	appSum := sha256.Sum256(appManifest)
	sum := sha256.Sum256(append(append([]byte(name+"\x00"), appSum[:]...), raw...))
	panelParsed.Lock()
	v, ok := panelParsed.byDigest[sum]
	panelParsed.Unlock()
	if ok {
		return v, nil
	}
	// A commands section whose inputs or command list the kept offers no longer admit is
	// hidden, and the rest of the document, its settings included, stays.
	v, dropped, err := manifest.ParseKeptPanelManifest(bytes.Clone(raw), name, applicationOffers(appManifest))
	if err != nil {
		return nil, err
	}
	for _, id := range dropped {
		log.Printf("applications: the kept Panel section %s of %s names inputs or commands its kept manifest no longer offers, so it is hidden", id, name)
	}
	panelParsed.Lock()
	if len(panelParsed.byDigest) >= panelParsedCap {
		panelParsed.byDigest = map[[32]byte]*registrationwire.PanelManifest{}
	}
	panelParsed.byDigest[sum] = v
	panelParsed.Unlock()
	return v, nil
}

// keptPanel is the kept Panel manifest of the enabled app name, nil when it
// declares none or its kept document no longer reads. The caller holds the
// directory lock.
func (d *applicationDirectory) keptPanelLocked(name string) (*registrationwire.PanelManifest, bool) {
	if d.v3 == nil {
		return nil, false
	}
	entry, ok := d.v3.entries[name]
	if !ok {
		return nil, false
	}
	f := d.v3.files[name]
	if entry.State != "enabled" || !entry.servesApplication(name) || f.Panel == nil {
		return nil, true
	}
	v, err := parseKeptPanel(f.Panel, name, f.Raw)
	if err != nil {
		log.Printf("applications: the kept Panel manifest of %s does not read, so it declares nothing: %v", name, err)
		return nil, true
	}
	return v, true
}

// readPanel answers ReadPanel: page with the kept document of an enabled
// app, page with none for an app that declares none or waits for the
// person's Keep, and unknown for a name with no registration.
func (d *applicationDirectory) readPanel(ctx context.Context, name string) wire.PanelReading {
	if !manifest.ValidName(name) {
		return wire.PanelReading{Outcome: wire.OutcomeInvalid, Reason: "application"}
	}
	if !d.lockRead(ctx) {
		return wire.PanelReading{Outcome: wire.OutcomeUnavailable, Reason: "busy"}
	}
	v, registered := d.keptPanelLocked(name)
	var snapshot *panelAdopterSnapshot
	if v != nil && (v.AgentHost != nil || v.Box != nil) {
		snapshot = d.panelAdopterSnapshotLocked(ctx, name)
	}
	d.mu.RUnlock()
	if !registered {
		return wire.PanelReading{Outcome: wire.OutcomeUnknown, Application: name}
	}
	out := wire.PanelReading{Outcome: wire.OutcomePage, Application: name}
	if v != nil {
		v = d.panelAdopterView(ctx, name, v, snapshot)
		out.Manifest, out.Digest = v, panelManifestDigest(v)
	}
	return out
}

type panelAdopterSnapshot struct {
	dir           string
	index, record []byte
	file          applicationV3ManifestFile
}

// panelAdopterSnapshotLocked captures the known published index and exact
// selected file under the directory's read lock, through bounded reads.
func (d *applicationDirectory) panelAdopterSnapshotLocked(ctx context.Context, name string) *panelAdopterSnapshot {
	s := d.v3
	if s == nil {
		return nil
	}
	entry, ok := s.entries[name]
	if !ok || entry.State != "enabled" || !entry.servesApplication(name) || !registryRevisionName(entry.Revision) || !registryRevisionName(entry.FileRevision) {
		return nil
	}
	indexPath := filepath.Join(s.dir, "index.json")
	index, err := cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || len(index) == 0 || !bytes.Equal(index, s.indexRaw) {
		return nil
	}
	file, ok := s.files[name]
	if !ok || len(file.Panel) == 0 {
		return nil
	}
	record, err := cas.ReadLimitContext(ctx, s.filePath(entry.FileRevision), applicationV3ManifestFileLimit)
	var stored applicationV3ManifestFile
	if err != nil || applicationV3Hash(record) != entry.FileHash || applicationV3Strict(record, &stored) != nil || !stored.valid() ||
		stored.Source != file.Source || !bytes.Equal(stored.Raw, file.Raw) || !bytes.Equal(stored.Panel, file.Panel) {
		return nil
	}
	after, err := cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || !bytes.Equal(index, after) {
		return nil
	}
	return &panelAdopterSnapshot{dir: s.dir, index: index, record: record, file: stored}
}

func (d *applicationDirectory) panelAdopterView(ctx context.Context, name string, v *registrationwire.PanelManifest, snapshot *panelAdopterSnapshot) *registrationwire.PanelManifest {
	if v.AgentHost == nil && v.Box == nil {
		return v
	}
	out := *v // The parsed manifest is shared by the read cache.
	if !d.currentPanelAdopterProof(ctx, name, snapshot) {
		log.Printf("applications: the kept adopter declarations of %s have no current OA release proof", name)
		out.AgentHost, out.Box = nil, nil
	} else if out.AgentHost != nil && !panelHasAgentSection(v) {
		log.Printf("applications: the kept host declaration of %s has no agent section", name)
		out.AgentHost = nil
	}
	return &out
}

func panelHasAgentSection(v *registrationwire.PanelManifest) bool {
	return v.Panel != nil && slices.ContainsFunc(v.Panel.Sections, func(s registrationwire.PanelSection) bool {
		return s.Kind == registrationwire.PanelSectionKindAgent
	})
}

func (d *applicationDirectory) currentPanelAdopterProof(ctx context.Context, name string, before *panelAdopterSnapshot) bool {
	if d.panelProof != nil {
		return d.panelProof(ctx, name)
	}
	if before == nil {
		return false
	}
	proof, err := holdPanelAdopterImages(ctx, before.file)
	if err != nil {
		log.Printf("applications: %s's Panel declarations are not proven: %v", name, err)
		return false
	}
	defer proof.Close()
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	return d.panelAdopterUnchangedLocked(ctx, name, before, proof)
}

func (d *applicationDirectory) panelAdopterUnchangedLocked(ctx context.Context, name string, before *panelAdopterSnapshot, proof activationImageHold) bool {
	after := d.panelAdopterSnapshotLocked(ctx, name)
	return after != nil && after.dir == before.dir && bytes.Equal(after.index, before.index) &&
		bytes.Equal(after.record, before.record) && proof.Recheck(ctx) == nil
}

func (r *applicationsOperatorReceiver) ReadPanel(application string) (wire.PanelReading, error) {
	if !r.personBoxCaller() {
		return wire.PanelReading{Outcome: wire.OutcomeForbidden, Reason: "caller"}, nil
	}
	return r.host.directory.readPanel(r.ctx, application), nil
}

// appSettingDescriptor is the config descriptor of an app's own setting key,
// spelled <application>.<setting>, when the enabled registration of that app
// declares it in its kept Panel manifest (ruling 1). The config owner serves
// such a key by name beside its constant catalogue. A busy directory answers
// that the key is unknown for this read.
func (d *applicationDirectory) appSettingDescriptor(ctx context.Context, key string) (configwire.KeyDescriptor, bool) {
	application, _, dotted := strings.Cut(key, ".")
	if d == nil || !dotted || !manifest.ValidName(application) || !d.lock(ctx) {
		return configwire.KeyDescriptor{}, false
	}
	defer d.unlock()
	v, _ := d.keptPanelLocked(application)
	if v == nil {
		return configwire.KeyDescriptor{}, false
	}
	for _, s := range v.Settings {
		if s.Key == key {
			return manifest.SettingDescriptor(application, s), true
		}
	}
	return configwire.KeyDescriptor{}, false
}

// pathAgentHost reports a declared host named by a path under the account's
// local application data. A package host is held from its installed package
// folder, and the path readers report package and bundle hosts absent.
func pathAgentHost(h *registrationwire.AgentHost) bool {
	return h != nil && h.PackageFamily == "" && h.BundleID == ""
}

// declaresAgentSection reports whether the kept Panel manifest of name has
// an agent section.
func (d *applicationDirectory) declaresAgentSection(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	return d.declaresAgentSectionLocked(name)
}

// declaresAgentSectionLocked is declaresAgentSection for a caller that holds
// the directory lock.
func (d *applicationDirectory) declaresAgentSectionLocked(name string) bool {
	v, _ := d.keptPanelLocked(name)
	if v == nil || v.Panel == nil {
		return false
	}
	for _, s := range v.Panel.Sections {
		if s.Kind == registrationwire.PanelSectionKindAgent {
			return true
		}
	}
	return false
}
