package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

const connectUpgradeFile = "connect-upgrade-0.9.0.json"
const connectUpgradeLimit = 1 << 20

type priorConnectRegistration struct {
	Receipt string                  `json:"receipt"`
	Native  *applicationLegacyPin   `json:"native,omitempty"`
	Legacy  *applicationLegacyPin   `json:"legacy,omitempty"`
	Host    *registration.AgentHost `json:"host,omitempty"`
}

// connectUpgradeSnapshot freezes the prior registration set once, before
// serving new applications@3 registrations. Later package updates may supply
// requests for an entry in this set. New registrations supply no upgrade proof.
func (d *applicationDirectory) connectUpgradeSnapshot(ctx context.Context) (map[string]priorConnectRegistration, error) {
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	defer d.unlock()
	var previous map[string]priorConnectRegistration
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]fwire.ApplicationDescriptor) error {
		return cas.ChangeLimitContext(ctx, filepath.Join(d.dir, connectUpgradeFile), connectUpgradeLimit, func(raw []byte) ([]byte, error) {
			previous = map[string]priorConnectRegistration{}
			if raw != nil {
				if err := json.Unmarshal(raw, &previous); err != nil || previous == nil {
					return nil, errors.New("applications: unreadable upgrade registrations")
				}
				return raw, nil
			}
			for name, row := range legacy {
				if pin, ok := d.pins[name]; ok && pin.valid() && identity.SameSubjectProgram(pin.Program, row.Program) {
					previous[name] = priorConnectRegistration{Legacy: &pin}
				}
			}
			for name, entry := range d.v3.entries {
				file, ok := d.v3.files[name]
				if !ok || entry.State != "enabled" || !entry.servesApplication(name) {
					continue
				}
				pin := applicationLegacyPin{Program: file.Source.Program, Code: file.Source.Code, Proof: file.Source.Proof, Image: file.Image, ImageSize: file.ImageSize}
				if !pin.valid() {
					continue
				}
				record := previous[name]
				record.Native = &pin
				panel, err := oasetup.ParseApplicationPanel(file.Panel, name, file.Raw)
				if err == nil && panel != nil && file.Source.signed() && panelHasAgentSection(panel) {
					record.Host = panel.AgentHost
				}
				previous[name] = record
			}
			for name, record := range previous {
				id, err := applicationToken()
				if err != nil {
					return nil, err
				}
				record.Receipt = id
				previous[name] = record
			}
			return json.Marshal(previous)
		})
	})
	if err != nil {
		return nil, err
	}
	for name, record := range previous {
		if !providerName.MatchString(name) || !oasetup.AgentHex(record.Receipt, 24) ||
			record.Native == nil && record.Legacy == nil || record.Native != nil && !record.Native.valid() || record.Legacy != nil && !record.Legacy.valid() {
			return nil, errors.New("applications: invalid upgrade registration")
		}
	}
	return previous, nil
}

func (prior priorConnectRegistration) sameProgram(program appConnectProgram, declaredHost *registration.AgentHost) bool {
	if program.host && prior.Host != nil && declaredHost != nil {
		if prior.Host.Program == declaredHost.Program && prior.Host.Signer == declaredHost.Signer {
			return true
		}
	}
	current := applicationLegacyPin{Program: program.src.Program, Code: program.src.Code, Proof: program.src.Proof, Image: program.pin.SHA256, ImageSize: program.pin.Size}
	for _, old := range []*applicationLegacyPin{prior.Native, prior.Legacy} {
		if old != nil && identity.SameSubjectProgram(old.Program, current.Program) && sameApplicationLegacyContinuity(*old, current) {
			return true
		}
	}
	return false
}

// A remove ends that entry's upgrade authority before its name can be reused.
// The directory lock serializes this with the registration check in Connect.
func (g *applicationV3Gateway) forgetConnectUpgrade(ctx context.Context, name string) error {
	if _, ok := g.connectUpgrade[name]; !ok {
		return nil
	}
	err := cas.ChangeLimitContext(ctx, filepath.Join(g.directory.dir, connectUpgradeFile), connectUpgradeLimit, func(raw []byte) ([]byte, error) {
		var previous map[string]priorConnectRegistration
		if err := json.Unmarshal(raw, &previous); err != nil || previous == nil {
			return nil, errors.New("applications: unreadable upgrade registrations")
		}
		if _, ok := previous[name]; !ok {
			return raw, nil
		}
		delete(previous, name)
		return json.Marshal(previous)
	})
	if err == nil {
		g.connectUpgraded.Store(name, true)
	}
	return err
}

func (g *applicationV3Gateway) migrateConnectDefaults(ctx context.Context) {
	for name, previous := range g.connectUpgrade {
		if _, done := g.connectUpgraded.Load(name); done {
			continue
		}
		view, found, err := g.directory.applicationV3Declaration(ctx, name)
		if err != nil || !found {
			continue
		}
		result := g.applyManifestConnect(ctx, applications.ChangeRequest{Application: name, ExpectedRevision: view.Revision}, ctx.Err, &previous)
		if result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged && result.Reason == "" {
			g.connectUpgraded.Store(name, true)
		}
	}
}
