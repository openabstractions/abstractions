package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/manifest"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// accountPackageDeclaration reads the declaration of app name's host from
// the account's own package, <apps root>\<name>: the Panel manifest of a
// regular program directly in one folder below the package folder, held
// open while it is read and checked. The program must have this runtime's
// authority and its Panel manifest must name name. No link is followed. A
// package that declares nothing this way writes one log line. unreadable
// reports a package folder that exists and could not be read, or a program
// in it whose file could not be read: what it declares is unknown. Tests
// replace it.
var accountPackageDeclaration = realAccountPackageDeclaration

func realAccountPackageDeclaration(ctx context.Context, name string) (_ integrationDeclaration, ok, unreadable bool) {
	root := integrationAppsRoot()
	if root == "" || !placedFolderName(name) {
		return integrationDeclaration{}, false, false
	}
	folder := filepath.Join(root, name)
	if !ordinaryEntry(root, true) || !ordinaryEntry(folder, true) {
		if _, err := os.Lstat(folder); err == nil {
			slog.Info("applications: the account's app package is no plain folder; it declares nothing", "app", name, "package", folder)
		}
		return integrationDeclaration{}, false, false
	}
	subs, err := os.ReadDir(folder)
	if err != nil {
		slog.Warn("applications: the account's app package could not be read; the names it granted stay", "app", name, "package", folder, "error", err)
		return integrationDeclaration{}, false, true
	}
	var causes []error
	for _, sub := range subs {
		dir := filepath.Join(folder, sub.Name())
		if !ordinaryEntry(dir, true) {
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			causes = append(causes, errors.Join(errPackageUnreadable, err))
			continue
		}
		for _, file := range files {
			program := filepath.Join(dir, file.Name())
			if !strings.EqualFold(filepath.Ext(program), ".exe") || !ordinaryEntry(program, false) {
				continue
			}
			d, err := packageProgramDeclaration(ctx, program, name)
			if err == nil {
				d.Integration = folder
				return d, true, false
			}
			if !errors.Is(err, errPackageDeclaresNoPanel) {
				causes = append(causes, err)
			}
		}
	}
	cause := errors.Join(causes...)
	if errors.Is(cause, errPackageUnreadable) {
		slog.Warn("applications: the account's app package could not be read; the names it granted stay", "app", name, "package", folder, "error", cause)
		return integrationDeclaration{}, false, true
	}
	slog.Info("applications: the account's app package declares no host for its app; the app asks once", "app", name, "package", folder, "error", cause)
	return integrationDeclaration{}, false, false
}

var errPackageDeclaresNoPanel = errors.New("the program carries no Panel manifest")

// trustUnknownUnreadable marks a check that cannot answer now, as an unread
// catalog or an offline revocation source, as a package not read.
func trustUnknownUnreadable(err error) error {
	if readingOf(err) == trustNotKnown {
		return errors.Join(errPackageUnreadable, err)
	}
	return err
}

// errPackageUnreadable marks a package file that could not be read, as
// while an installer replaces it.
var errPackageUnreadable = errors.New("a file of the package could not be read")

// packageProgramDeclaration holds program, reads its Panel manifest, checks
// that the held image has this runtime's authority and that the manifest
// names name and declares a path agent_host with its signer, and reads the
// manifest again before the hold ends.
func packageProgramDeclaration(ctx context.Context, program, name string) (_ integrationDeclaration, err error) {
	h, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return integrationDeclaration{}, errors.Join(errPackageUnreadable, err)
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	size := int64(uint64(h.Stamp.FileSizeHigh)<<32 | uint64(h.Stamp.FileSizeLow))
	if size <= 0 {
		return integrationDeclaration{}, errPackageDeclaresNoPanel
	}
	panel, err := oasetup.ReadApplicationPanelResource(h.File, size)
	if err != nil {
		return integrationDeclaration{}, errors.Join(errPackageUnreadable, err)
	}
	if panel == nil {
		return integrationDeclaration{}, errPackageDeclaresNoPanel
	}
	h.Code, h.Proof, h.PublisherKey, err = oasetup.ApplicationImagePublisher(h.File, h.Program)
	if err != nil {
		return integrationDeclaration{}, trustUnknownUnreadable(err)
	}
	h.Code, h.Proof = oasetup.PublisherVerdict(h.Code, h.Proof)
	h.Signed = oasetup.HeldSigned(h)
	if !h.Signed {
		if h.ImageSHA256, err = oasetup.RegistryHeldImageSHA256(ctx, h); err != nil {
			return integrationDeclaration{}, trustUnknownUnreadable(err)
		}
		h.ImageSize = size
	}
	if err := protectedNameTrust(ctx, h); err != nil {
		return integrationDeclaration{}, trustUnknownUnreadable(err)
	}
	parsed, err := manifest.ParsePanelManifest(panel, name, nil)
	if err != nil {
		return integrationDeclaration{}, err
	}
	if !pathAgentHost(parsed.AgentHost) || parsed.AgentHost.Program == "" || parsed.AgentHost.Signer == "" {
		return integrationDeclaration{}, errors.New("the Panel manifest declares no host program and signer")
	}
	host, ok := declaredHostPath(parsed.AgentHost.Program)
	if !ok {
		return integrationDeclaration{}, errors.New("the declared host has no place under the account's local application data")
	}
	if err := h.Recheck(ctx); err != nil {
		return integrationDeclaration{}, err
	}
	again, err := oasetup.ReadApplicationPanelResource(h.File, size)
	if err != nil || !bytes.Equal(panel, again) {
		return integrationDeclaration{}, errors.Join(errPackageUnreadable, err, errors.New("the Panel manifest changed while it was read"))
	}
	return integrationDeclaration{Program: host, Signer: parsed.AgentHost.Signer}, nil
}
