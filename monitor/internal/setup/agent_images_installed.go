//go:build windows || darwin || linux

package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// ErrNoInstalledAgentImage reports that no integration installer placed
// party's helper in the per-machine integrations folder.
var ErrNoInstalledAgentImage = errors.New("no installed integration helper")

// installedIntegrationsFolder and installedUserIntegrationsFolder are the
// per-machine and per-user integrations folders; tests replace them.
var (
	installedIntegrationsFolder     = product.IntegrationsFolder
	installedUserIntegrationsFolder = product.UserIntegrationsFolder
)

// installedImageVersion reads a helper file's own version; tests replace it.
var installedImageVersion = func(path string) (identity.FileVersion, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return identity.FileVersion{}, false, err
	}
	defer func() { _ = f.Close() }()
	return identity.HeldFileVersion(f)
}

// InstalledAgentImagePath is where party's integration installer places its
// helper: <root>\integrations\<helper name>\<helper>. When both the
// per-machine and the per-user folder hold it, the path is the copy that
// holds the app's name (product.AccountCopyHoldsName) when it carries the
// machine copy's trusted publisher; a version or publisher not read now
// leaves the machine copy, and one log line says why. A lone account copy is
// taken when it carries this program's trusted publisher, or when this
// program is an unsigned build. With no helper taken the path is the
// per-machine one.
func InstalledAgentImagePath(party AgentParty) (string, bool) {
	base := integrations.HelperOf(string(party))
	if base == "" || invalidAgentImageParty(party) {
		return "", false
	}
	file := integrations.HelperProgramHere(base)
	first := ""
	present := make([]string, 2)
	for i, root := range []string{installedIntegrationsFolder(), installedUserIntegrationsFolder()} {
		if root == "" {
			continue
		}
		path := filepath.Join(root, base, file)
		if first == "" {
			first = path
		}
		if _, err := os.Lstat(path); err == nil {
			present[i] = path
		}
	}
	machine, account := present[0], present[1]
	switch {
	case machine != "" && account != "":
		machineVersion, machineKnown, machineErr := installedImageVersion(machine)
		accountVersion, accountKnown, accountErr := installedImageVersion(account)
		if err := errors.Join(machineErr, accountErr); err != nil {
			slog.Warn("setup: the versions of a helper's two copies could not be read now; the copy installed for everyone is used", "party", party, "error", err)
			return machine, true
		}
		if !product.AccountCopyHoldsName(machineVersion, machineKnown, accountVersion, accountKnown) {
			return machine, true
		}
		machineSigner, machineSigned := installedCopySigner(machine)
		accountSigner, accountSigned := installedCopySigner(account)
		if !machineSigned || !accountSigned || machineSigner != accountSigner {
			slog.Warn("setup: a newer account copy of a helper does not carry the trusted publisher of the copy installed for everyone, which is used", "party", party, "account", account)
			return machine, true
		}
		return account, true
	case machine != "":
		return machine, true
	case account != "":
		// A lone account copy is taken when it carries this program's
		// trusted publisher, or when this program is an unsigned build.
		if self, signed := runningSigner(); signed {
			if got, ok := installedCopySigner(account); !ok || got != self {
				slog.Warn("setup: the account copy of a helper does not carry OpenAbstractions' trusted publisher; it is not used", "party", party, "account", account)
				if first == account {
					return "", false
				}
				return first, true
			}
		}
		return account, true
	}
	return first, first != ""
}

// HoldInstalledAgentImage holds party's helper in the integrations folder,
// where its installer placed it. It copies nothing. When no installer placed
// the helper its error wraps ErrNoInstalledAgentImage. Every error names the
// path it looked at, or says this system has no per-machine integrations
// folder.
func HoldInstalledAgentImage(ctx context.Context, party AgentParty) (*AgentImage, error) {
	path, ok := InstalledAgentImagePath(party)
	if !ok {
		return nil, fmt.Errorf("%w: this system has no per-machine integrations folder for the %s helper", ErrNoInstalledAgentImage, party)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w at %s; install the %s integration", ErrNoInstalledAgentImage, path, party)
	}
	fail := func(err error) (*AgentImage, error) {
		return nil, fmt.Errorf("the installed helper %s is unavailable: %w", path, err)
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(path))
	if err != nil {
		return fail(err)
	}
	input, key, err := openAgentImage(ctx, path)
	if err != nil {
		return fail(errors.Join(err, directory.Release()))
	}
	if err := heldAccountCopyChecked(party, path, input); err != nil {
		_ = input.Close()
		return fail(errors.Join(err, directory.Release()))
	}
	result := newAgentImage(input, directory, path, key)
	if err := result.Check(ctx); err != nil {
		return fail(errors.Join(err, result.Close()))
	}
	return result, nil
}

// heldAccountCopyChecked verifies, through the held file, that an account
// copy chosen by its path still carries the publisher it was chosen for:
// the machine copy's when one is in place, else this program's. An unsigned
// build with no machine copy checks nothing, as the choice did.
func heldAccountCopyChecked(party AgentParty, path string, held *os.File) error {
	root := installedUserIntegrationsFolder()
	if root == "" {
		return nil
	}
	rel, inside, err := fileid.InsideRel(path, root)
	// A non-local account folder holds no account copy of this path: the
	// path counts as outside it. HoldDirectory has already refused a
	// non-local folder for the path itself.
	if err != nil {
		if errors.Is(err, fileid.ErrNotLocalPath) {
			return nil
		}
		return fmt.Errorf("whether the %s helper is an account copy could not be read: %w", party, err)
	}
	if !inside {
		return nil
	}
	want, ok := runningSigner()
	if machine := installedIntegrationsFolder(); machine != "" {
		other := filepath.Join(machine, rel)
		if _, err := os.Lstat(other); err == nil {
			want, ok = installedCopySigner(other)
			if !ok {
				return fmt.Errorf("the publisher of the copy of the %s helper installed for everyone could not be read", party)
			}
		}
	}
	if !ok {
		return nil
	}
	if got, signed := heldCopySigner(held); !signed || got != want {
		return fmt.Errorf("the account copy of the %s helper changed after it was chosen; it does not carry the expected trusted publisher", party)
	}
	return nil
}
