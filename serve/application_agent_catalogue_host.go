package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// catalogueHostParty is the catalogue integration whose helper registers
// itself; empty when none does.
var catalogueHostParty = selfRegisteringIntegration(integrations.All())
var catalogueAgentApplication = integrations.HelperOf(catalogueHostParty)

func catalogueDeclarationName() string {
	return integrations.NameOf(catalogueAgentApplication)
}

type catalogueBindingHold struct {
	host           catalogueHostRecord
	vendor         *heldApplicationManifest
	adopter        activationImageHold
	snapshot       *panelAdopterSnapshot
	previewRuntime activationImageHold
}

func (p catalogueBindingHold) recheckLocked(ctx context.Context, d *applicationDirectory, name string) error {
	if p.adopter != nil && !d.panelAdopterUnchangedLocked(ctx, name, p.snapshot, p.adopter) {
		return errors.New("applications: catalogue declaration changed")
	}
	if p.previewRuntime != nil {
		if err := p.previewRuntime.Recheck(ctx); err != nil {
			return err
		}
	}
	return p.vendor.Recheck(ctx)
}

func (p catalogueBindingHold) close() error {
	err := p.vendor.Close()
	if p.adopter != nil {
		err = errors.Join(err, p.adopter.Close())
	}
	if p.previewRuntime != nil {
		err = errors.Join(err, p.previewRuntime.Close())
	}
	return err
}

func (d *applicationDirectory) prepareCatalogueHost(ctx context.Context, image applicationAgentImage) (catalogueHostRecord, func() error, func(), error) {
	program, installed, err := catalogueHostProgram(image)
	if err != nil {
		return catalogueHostRecord{}, nil, nil, err
	}
	held, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return catalogueHostRecord{}, nil, nil, err
	}
	fail := func(err error) (catalogueHostRecord, func() error, func(), error) {
		return catalogueHostRecord{}, nil, nil, errors.Join(err, held.Close())
	}
	if image.Key != applicationV3HeldKey(held) {
		return fail(errors.New("applications: connector changed"))
	}
	data, err := layout.AccountData()
	if err != nil {
		return fail(err)
	}
	proof, err := d.holdCatalogueBinding(ctx, catalogueDeclarationName(), image, data, catalogueHostRecord{})
	if err != nil {
		return fail(err)
	}
	// A signed runtime has proven the helper is the kept, OA-signed declaring
	// image of the registered declaration name (RULING-2026-12-05-batch-2
	// 7(e)). The compiled preview pin still needs the core gateway's bytes.
	if proof.adopter == nil && !installed {
		if err := d.checkInstalledConnectorSource(ctx, program, image, held); err != nil {
			return fail(errors.Join(err, proof.close()))
		}
	}
	ref, err := applicationToken()
	if err != nil {
		return fail(errors.Join(err, proof.close()))
	}
	proof.host.Reference = ref
	return proof.host, func() error {
			return errors.Join(held.Recheck(ctx), proof.recheckLocked(ctx, d, catalogueDeclarationName()))
		},
		func() { _ = errors.Join(held.Close(), proof.close()) }, nil
}

// catalogueInstalledTrusted refuses a helper that a principal other than
// SYSTEM, Administrators or TrustedInstaller could change, or whose folders
// let others add files such as a library beside it; tests set it.
var catalogueInstalledTrusted = func(program string) error {
	return trustedpath.CheckExecutable(program, trustedpath.MachineOwners())
}

// catalogueHostProgram is the catalogue helper image may be: on Windows the
// helper its integration MSI installed under the machine integrations root,
// in folders only SYSTEM, Administrators and TrustedInstaller can change
// (installed reports it), and otherwise the per-account copy in the private
// Setup folder. Any other program is refused.
func catalogueHostProgram(image applicationAgentImage) (program string, installed bool, err error) {
	if root := integrationMachineRoot(); runtime.GOOS == "windows" && root != "" {
		program := filepath.Join(root, catalogueAgentApplication, catalogueAgentApplication+".exe")
		if identity.SameSubjectProgram(program, image.Program) {
			if err := catalogueInstalledTrusted(program); err != nil {
				return "", false, fmt.Errorf("applications: the installed connector %s is not admin-owned: %w", program, err)
			}
			return program, true, nil
		}
	}
	config, err := layout.SetupConfig()
	if err != nil {
		return "", false, err
	}
	dir := filepath.Join(config, "agent-integrations")
	program = filepath.Join(dir, catalogueAgentApplication+".exe")
	if !identity.SameSubjectProgram(program, image.Program) || privatedir.CheckDir(dir) != nil {
		return "", false, errors.New("applications: connector is outside the private Setup destination and the machine integrations folder")
	}
	return program, false, nil
}

// Capture the pending reference under the registration lock, then open the
// official image outside it. The answer commit checks the exact row again.
func (d *applicationDirectory) holdAgentAnswerCatalogueHost(ctx context.Context, name, revision, question string, image applicationAgentImage) (*catalogueBindingHold, error) {
	if name != catalogueAgentApplication {
		return nil, nil
	}
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	var host catalogueHostRecord
	err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m := marks[name]
		if m.Agent == nil || m.Agent.State != "pending" || m.RegistrationRevision != revision || m.Question != question {
			return errors.New("agent enrollment: stale answer")
		}
		value, err := loadCatalogueCompanion(ctx, d.dir, name, m)
		if err != nil {
			return err
		}
		if value.samePending(name, m) {
			host = value.Host
		}
		return nil
	})
	d.unlock()
	if err != nil || host.Reference == "" {
		return nil, err
	}
	local, err := layout.AccountData()
	if err != nil {
		return nil, err
	}
	return d.holdCatalogueBinding(ctx, catalogueDeclarationName(), image, local, host)
}

// checkInstalledConnectorSource requires the connector to be a byte copy of
// the installed core gateway, whose release OA proved.
func (d *applicationDirectory) checkInstalledConnectorSource(ctx context.Context, program string, image applicationAgentImage, held *heldApplicationManifest) error {
	source, err := installedApplicationAgentSource(ctx)
	if err != nil || !d.installedAgentRelease(ctx, source).provenFor(source) {
		return errors.Join(errors.New("applications: installed connector source is unproven"), err)
	}
	copy, err := updateImage(ctx, program)
	if err != nil || copy.Key != image.Key || copy.Key != applicationV3HeldKey(held) || copy.Hash != source.Hash || copy.Bytes != source.Bytes {
		return errors.Join(errors.New("applications: connector differs from installed source"), err)
	}
	return nil
}
