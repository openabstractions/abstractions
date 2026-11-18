package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

const (
	providerOldProductCode = "{00000000-1000-1000-1000-000000000001}"
	providerNewProductCode = "{00000000-1000-1000-1000-000000000002}"
)

func TestProviderUpgradeInstallerArguments(t *testing.T) {
	root := t.TempDir()
	for _, scope := range []string{"machine", "user"} {
		args := []string{"begin-upgrade", "--" + scope, root, "--related", providerOldProductCode}
		if scope == "machine" {
			args = append(args, "--chain", "")
		}
		args = append(args, "--incoming", providerNewProductCode, "0.9.0")
		request, err := oasetup.ServiceArguments(args)
		if err != nil || request.Scope != scope || request.Folder != root || request.Related != providerOldProductCode ||
			request.Incoming != providerNewProductCode || request.Version != "0.9.0" {
			t.Fatalf("begin %s: %+v, %v", scope, request, err)
		}
		request, err = oasetup.ServiceArguments([]string{"end-upgrade", "--" + scope, "--incoming", providerNewProductCode})
		if err != nil || request.Scope != scope || request.Incoming != providerNewProductCode {
			t.Fatalf("commit %s: %+v, %v", scope, request, err)
		}
	}
	if _, err := oasetup.ServiceArguments([]string{"end-upgrade", "--machine", "--incoming", "not-a-product"}); err == nil {
		t.Fatal("an unbound installer commit was accepted")
	}
}

func TestPublishedProviderFeatureAdmission(t *testing.T) {
	for _, tc := range []struct {
		result uintptr
		state  int32
		want   string
	}{
		{0, 3, oasetup.FeatureInstalled}, {0, 2, oasetup.FeatureAbsent}, {1606, 0, oasetup.FeatureAbsent},
		{1605, 0, ""}, {0, 1, ""}, {0, -6, ""}, {5, 2, ""},
	} {
		got, err := oasetup.ProviderFeatureState(tc.result, tc.state, nil)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("feature status %d/%d: %q, %v, want %q", tc.result, tc.state, got, err, tc.want)
		}
	}
}

func TestProviderPredecessorRejectsNonlocalProductRoot(t *testing.T) {
	product := oasetup.ProviderInstallProduct{Code: providerNewProductCode, Version: "0.9.0", Root: `\\other-machine\share\OpenAbstractions`}
	if product.Valid() {
		t.Fatal("an installation on another machine was accepted")
	}
	product.Root = t.TempDir()
	if !product.Valid() {
		t.Fatal("a local installation root was refused")
	}
}

func TestProviderPredecessorMachineCustodyChecksAncestors(t *testing.T) {
	ancestor := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// This parent permits Users to delete its children. The receipt and its
	// scope folder have independent protected descriptors. Only the test
	// treats its own SID as an allowed machine principal.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;;0x40;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(ancestor, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(ancestor, "upgrade-v1")
	if err := privatedir.Make(root); err != nil {
		t.Fatal(err)
	}
	path := oasetup.ProviderPredecessorPath(filepath.Join(root, "exclusion.json"), providerNewProductCode)
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	owners := trustedpath.MachineOwners()
	owners.Account = true
	if err := oasetup.CheckProviderPredecessorPath(path, root, "user", owners); err != nil {
		t.Fatalf("account-owned scope was refused: %v", err)
	}
	err = oasetup.CheckProviderPredecessorPath(path, root, "machine", owners)
	if !errors.Is(err, trustedpath.ErrUntrusted) || !strings.Contains(err.Error(), "folder "+ancestor+":") {
		t.Fatalf("machine scope did not refuse the replaceable ancestor: %v", err)
	}
}

func TestProviderPredecessorCommitRequiresItsStagedInstaller(t *testing.T) {
	installer := oasetup.ProcessIdentity{PID: 7}
	begun := time.Unix(1, 0).UTC()
	p := oasetup.ProviderInstallPredecessor{ProviderInstallHead: oasetup.ProviderInstallHead{Scope: "machine", Installer: installer, Begun: begun, Incoming: oasetup.ProviderInstallProduct{Code: providerNewProductCode}}}
	if !p.MayCommit("machine", providerNewProductCode, installer, begun) {
		t.Fatal("this installer's staged roster was refused")
	}
	if p.MayCommit("user", providerNewProductCode, installer, begun) || p.MayCommit("machine", providerOldProductCode, installer, begun) ||
		p.MayCommit("machine", providerNewProductCode, oasetup.ProcessIdentity{PID: 8}, begun) ||
		p.MayCommit("machine", providerNewProductCode, installer, begun.Add(time.Minute)) {
		t.Fatal("a different scope, product, installer or transaction could finalize the handoff")
	}
	p.Runtime = oasetup.InstalledRuntimeFile{Key: "installed", Created: 42}
	if p.MayCommit("machine", providerNewProductCode, installer, begun) {
		t.Fatal("an already finalized record was accepted as stage evidence")
	}
}

func TestInstalledPredecessorRosterChecksTheDeclarationDirectory(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "tools", oasetup.InstallationDeclarationsDir)
	p := oasetup.ProviderInstallPredecessor{ProviderInstallHead: oasetup.ProviderInstallHead{Old: oasetup.ProviderInstallProduct{Root: root}}, Features: fixtureFeatures(oasetup.FeatureAbsent, oasetup.FeatureAbsent)}
	if err := p.CheckOldDeclarationRoster(); err != nil {
		t.Fatalf("no optional features or loose declarations: %v", err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(path, oasetup.ReceiptFeatures[0].Provider+".json")
	if err := os.WriteFile(store, []byte("inert fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckOldDeclarationRoster(); !errors.Is(err, oasetup.ErrProviderInstallPredecessor) {
		t.Fatalf("loose declaration under an absent feature: %v", err)
	}
	p.Features[oasetup.ReceiptFeatures[0].Provider] = oasetup.FeatureInstalled
	if err := p.CheckOldDeclarationRoster(); err != nil {
		t.Fatalf("only the installed feature's declaration: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "extra.json"), []byte("inert fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckOldDeclarationRoster(); !errors.Is(err, oasetup.ErrProviderInstallPredecessor) {
		t.Fatalf("unmeasured declaration: %v", err)
	}
}

func TestInstalledPredecessorRosterRequiresOneCommittedProduct(t *testing.T) {
	for _, name := range []string{"machine", "user", "uncommitted", "missing", "wrong scope", "wrong MSI version", "wrong folder", "stale runtime", "old still installed", "mixed install folders", "mixed installed contexts", "unknown feature", "extra field", "over bound"} {
		t.Run(name, func(t *testing.T) {
			scope := "machine"
			if name == "user" {
				scope = name
			}
			oldRoot, err := oasetup.UserInstallFolder(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root, err := oasetup.UserInstallFolder(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			instance := oasetup.InstalledRuntimeFile{Key: "fixture-file-id", Created: 42}
			p := oasetup.ProviderInstallPredecessor{ProviderInstallHead: oasetup.ProviderInstallHead{Schema: 1, Scope: scope, Installer: oasetup.ProcessIdentity{PID: 7}, Begun: time.Unix(1, 0).UTC(),
				Old: oasetup.ProviderInstallProduct{Code: providerOldProductCode, Version: "0.8.1", Root: oldRoot}, Incoming: oasetup.ProviderInstallProduct{Code: providerNewProductCode, Version: "0.9.0", Root: root}},
				Features: fixtureFeatures(oasetup.FeatureInstalled, oasetup.FeatureAbsent), Runtime: instance}
			switch name {
			case "uncommitted":
				p.Runtime = oasetup.InstalledRuntimeFile{}
			case "wrong scope":
				p.Scope = "user"
			case "wrong MSI version":
				p.Incoming.Version = "0.9.1"
			case "wrong folder":
				p.Incoming.Root = oldRoot
			case "stale runtime":
				instance.Created++
			case "unknown feature":
				p.Features[oasetup.ReceiptFeatures[1].Provider] = "unknown"
			}
			data, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if name == "extra field" {
				data = append(data[:len(data)-1], []byte(`,"unknown":true}`)...)
			}
			if name == "over bound" {
				data = make([]byte, oasetup.ProviderPredecessorLimit+1)
			}
			info := func(context uintptr, code, property string) (string, error) {
				if context != oasetup.ProviderInstallScope(scope) && name != "mixed installed contexts" {
					return "", oasetup.ErrorUnknownProduct
				}
				if code == providerOldProductCode && name == "old still installed" && property == "VersionString" {
					return "0.8.1", nil
				}
				if code == providerOldProductCode && name == "mixed install folders" {
					if property == "VersionString" {
						return "0.8.1", nil
					}
					return oldRoot, nil
				}
				if code != providerNewProductCode {
					return "", oasetup.ErrorUnknownProduct
				}
				if property == "VersionString" {
					return "0.9.0", nil
				}
				if property == "InstallLocation" {
					return root, nil
				}
				return "", oasetup.ErrorUnknownProperty
			}
			read := func(capturedScope, code string) ([]byte, error) {
				if capturedScope != scope || code != providerNewProductCode {
					t.Fatalf("handoff selected %s %s", capturedScope, code)
				}
				if name == "missing" {
					return nil, os.ErrNotExist
				}
				return data, nil
			}
			image := func(context.Context, string, string) (oasetup.InstalledRuntimeFile, error) { return instance, nil }
			codes := []string{providerNewProductCode}
			if name == "mixed install folders" {
				codes = append(codes, providerOldProductCode)
			}
			roster, err := readProviderPredecessor(t.Context(), filepath.Join(root, "tools"), codes, info, read, image)
			switch name {
			case "machine", "user":
				if err != nil || roster == nil || !maps.Equal(roster.installed, fixtureRoster(true, false)) || roster.tools != filepath.Join(oldRoot, "tools") {
					t.Fatalf("admitted roster: %+v %v", roster, err)
				}
			case "missing":
				if err != nil || roster != nil {
					t.Fatalf("missing evidence supplied a roster: %+v %v", roster, err)
				}
			default:
				if !errors.Is(err, oasetup.ErrProviderInstallPredecessor) || roster != nil {
					t.Fatalf("uncertain evidence supplied a roster: %+v %v", roster, err)
				}
			}
		})
	}
}
