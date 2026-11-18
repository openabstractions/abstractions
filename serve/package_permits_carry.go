package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	identity "github.com/openabstractions/abstraction-identity"
)

// heldPackageProgram is a program file held inside an installed package.
type heldPackageProgram interface {
	Program() string
	File() *os.File
	Close() error
}

// openPackageProgram holds the file at relative inside the package the OS
// installed for family; tests replace it.
var openPackageProgram = func(ctx context.Context, family, relative string) (heldPackageProgram, error) {
	image, err := packaged.OpenInstalledImage(ctx, family, relative)
	if err != nil {
		return nil, err
	}
	return image, nil
}

// installedPackageAddress is the full name of the package installed now for
// family, "" when none is, and the address of the file at relative inside
// it, read through the held file.
func installedPackageAddress(ctx context.Context, family, relative string) (current, address string, ok bool) {
	held, err := openPackageProgram(ctx, family, relative)
	if errors.Is(err, packaged.ErrNotRegistered) {
		return "", "", false
	}
	if err != nil {
		// A package is installed for family; its full name is not read.
		return family, "", false
	}
	defer held.Close()
	f := held.File()
	program := held.Program()
	if f == nil || !filepath.IsAbs(program) {
		return "", "", false
	}
	full, _, ok, err := identity.PackagePathParts(program)
	if !ok || err != nil {
		return "", "", false
	}
	// A file whose signature cannot be read is judged without one: its
	// package vouches for it, and it earns no publisher.
	code, proof, err := identity.VerifyHeldFile(f, nil)
	if err != nil {
		code, proof = identity.Code{}, identity.ProofNone
	}
	address, ok = identity.ProgramAddress(identity.FactsOfHeldFile(f, program, code, proof))
	return full, address, ok
}

// carryPackagePermits moves the permits saved under a former version path of
// an installed package to the package's address. A rights file that cannot
// be read or written stays as it is, with a log line.
func (r *runtimeRights) carryPackagePermits(ctx context.Context) {
	if r == nil || r.policy == nil || r.policyOutage {
		return
	}
	if _, err := r.policy.CarryPackageRules(ctx, r.self(), installedPackageAddress); err != nil {
		slog.Warn("rights: permits saved for a former version of a package app were left as they are", "error", err)
	}
}
