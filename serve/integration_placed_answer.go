package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// installedWithPackageWhy is the reason recorded on a receiver name the
// account's own package answered for the copy it placed.
const installedWithPackageWhy = "Installed with its OpenAbstractions package"

// placedCopyKey carries a self-registration's held image and the person's
// removals into the name check.
type placedCopyKey struct{}

type placedCopyRegistration struct {
	held    *oasetup.HeldApplicationManifest
	removed func(ctx context.Context, name string) bool
}

// withPlacedCopy marks a program's own registration of the held image, whose
// name an account package may answer. removed reports a removal record of the
// person naming the app.
func withPlacedCopy(ctx context.Context, held *oasetup.HeldApplicationManifest, removed func(context.Context, string) bool) context.Context {
	return context.WithValue(ctx, placedCopyKey{}, placedCopyRegistration{held: held, removed: removed})
}

// placedPackageRoots are the account's folders of OpenAbstractions app and
// extension packages, beside its integrations folder. Tests replace
// integrationAccountRoot.
func placedPackageRoots() []string {
	root := oasetup.IntegrationAccountRoot()
	if root == "" {
		return nil
	}
	base := filepath.Dir(root)
	return []string{filepath.Join(base, "apps"), filepath.Join(base, "extensions")}
}

// placedCopyAnswer reports whether the account's own package vouches for
// subject's registration of name: the program runs the held image, a
// format-3 record in the package folder <root>\<name> names the program, a
// file of the program's base name one folder below that package folder has
// the held image's SHA-256, the person has not removed the app, and the held
// image has this runtime's authority. No link is followed, and every path
// read lies under an account package root.
func placedCopyAnswer(ctx context.Context, subject rwire.Subject, name string) bool {
	reg, ok := ctx.Value(placedCopyKey{}).(placedCopyRegistration)
	if !ok || reg.held == nil || reg.removed == nil || !placedFolderName(name) {
		return false
	}
	if own, marked := ctx.Value(declaredHostCallerKey{}).(bool); !marked || !own {
		return false
	}
	held := reg.held
	if program := applicationV3HeldProgram(held); program == "" || !identity.SameSubjectProgram(program, subject.Program) {
		return false
	}
	if key, ok := callerImageKey(ctx); !ok || key == "" || key != applicationV3HeldKey(held) {
		return false
	}
	digest, _, err := oasetup.ApplicationHeldPin(ctx, held)
	if err != nil || digest == "" {
		return false
	}
	base := filepath.Base(subject.Program)
	vouched := ""
	for _, root := range placedPackageRoots() {
		folder := filepath.Join(root, name)
		if !ordinaryEntry(root, true) || !ordinaryEntry(folder, true) || !ordinaryEntry(filepath.Join(folder, oasetup.IntegrationInstallFile), false) {
			continue
		}
		record, ok := oasetup.ReadIntegrationInstall(folder, false)
		if !ok || !identity.SameSubjectProgram(record.Program, subject.Program) {
			continue
		}
		if packageHolds(folder, base, digest) {
			vouched = folder
			break
		}
	}
	if vouched == "" {
		return false
	}
	if reg.removed(ctx, name) {
		slog.Info("applications: the person removed this app; its package does not answer its name", "app", name, "program", subject.Program)
		return false
	}
	if err := protectedNameTrust(ctx, held); err != nil {
		slog.Info("applications: the placed copy lacks this runtime's authority; its name is asked", "app", name, "program", subject.Program, "error", err)
		return false
	}
	slog.Info("applications: the account's package vouches for the copy it placed", "app", name, "program", subject.Program, "package", vouched)
	return true
}

// placedFolderName reports whether name is one plain folder name.
func placedFolderName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\:`) && filepath.Base(name) == name
}

// ordinaryEntry reports whether path is a folder (dir) or a regular file
// that is no link, junction or other reparse point.
func ordinaryEntry(path string, dir bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if dir {
		return info.Mode().Type() == fs.ModeDir
	}
	return info.Mode().IsRegular()
}

// packageHolds reports whether a file named base in a folder directly below
// folder has the SHA-256 digest.
func packageHolds(folder, base, digest string) bool {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		sub := filepath.Join(folder, entry.Name())
		file := filepath.Join(sub, base)
		if !ordinaryEntry(sub, true) || !ordinaryEntry(file, false) {
			continue
		}
		if sum, ok := fileSHA256(file); ok && sum == digest {
			return true
		}
	}
	return false
}

func fileSHA256(path string) (string, bool) {
	f, err := oasetup.OpenSharedRead(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
