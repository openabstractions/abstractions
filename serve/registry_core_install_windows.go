package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"golang.org/x/sys/windows"
)

var observeMachineCoreImage = machineCoreImageProof

func validateRetainedMachineCoreImage(ctx context.Context, program *heldApplicationManifest, digest string) error {
	runtime, err := openRunningImage(ctx, currentImageName)
	if err != nil {
		return err
	}
	defer runtime.Close()
	folder, err := fileid.Open(ctx, fileid.Self, filepath.Dir(runtime.program), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer folder.Close()
	name, err := registryHeldImageToolsRelativeTo(ctx, program, folder)
	if err != nil {
		return err
	}
	roster, err := parseShippedProviderImages(shippedProviderImages)
	if err != nil {
		return err
	}
	if digest == "" || roster[name] != digest {
		return errors.New("core install: image no longer belongs to the runtime roster")
	}
	current, err := registryHeldImageSHA256(ctx, program)
	if err != nil {
		return err
	}
	if current != digest {
		return fmt.Errorf("%w: core install image bytes changed", errKeptProgramImageChanged)
	}
	return confirmMachineCoreImage(ctx, runtime, program)
}

func confirmMachineCoreImage(ctx context.Context, runtime *runningImageHold, program *heldApplicationManifest) error {
	if err := observeMachineCoreImage(ctx, runtime.heldApplicationManifest, program); err != nil {
		return err
	}
	return runtime.Recheck(ctx)
}

// machineCoreImageProof checks installation custody for images already held
// and matched to their embedded program roster entry. It also verifies the
// handles themselves because a path's current owner cannot vouch for another
// file previously opened through that path.
func machineCoreImageProof(ctx context.Context, self, program *heldApplicationManifest) error {
	for _, image := range []*heldApplicationManifest{self, program} {
		if err := machineOwnedImage(ctx, image); err != nil {
			return err
		}
		if err := trustedpath.CheckExecutable(image.program, trustedpath.MachineOwners()); err != nil {
			return err
		}
	}
	installed, err := product.MachineInstallOwnsPrograms(ctx, self.program, program.program)
	if err != nil {
		return err
	}
	if !installed {
		return errors.New("core install: current machine component records unavailable")
	}
	return errors.Join(self.Recheck(ctx), program.Recheck(ctx))
}

// machineOwnedImage is the owner check on one held image: it has one link,
// and only the machine's owners can change the file its handle names.
func machineOwnedImage(ctx context.Context, image *heldApplicationManifest) error {
	if image == nil || image.file == nil || image.stamp.NumberOfLinks != 1 {
		return errors.New("core install: ambiguous image")
	}
	if err := image.Recheck(ctx); err != nil {
		return err
	}
	return trustedpath.CheckHandle(windows.Handle(image.file.Fd()), false, trustedpath.MachineOwners())
}
