package oasetup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// MachineRootWideningApps reads the box declarations of the integration
// images under the machine integrations root, as this runtime trusts them:
// proven lists each declared app whose box carries the ancestor-attributes
// widening, unreadable each integration folder's app whose declaration did
// not read, and notes one cause line for each image that did not read. A
// runtime that trusts no declaration proves none.
func MachineRootWideningApps(ctx context.Context) (proven, unreadable, notes []string) {
	runtime, authority, err := HoldRuntimeAuthority(ctx)
	if err != nil {
		notes = append(notes, fmt.Sprintf("host sandbox-roots: the runtime's authority did not read, so every installed app keeps its entry: %v", err))
		for _, found := range InstalledIntegrations() {
			if found.Machine {
				unreadable = append(unreadable, folderApp(found.Folder))
			}
		}
		return nil, unreadable, notes
	}
	defer func() { _ = runtime.Close() }()
	for _, found := range InstalledIntegrations() {
		if !found.Machine {
			continue
		}
		base := filepath.Base(found.Folder)
		app, read := "", false
		for _, program := range found.Programs {
			name, declares, err := rootWideningDeclared(ctx, authority, program)
			if err != nil {
				notes = append(notes, fmt.Sprintf("host sandbox-roots: the declaration of %s did not read, so its app keeps the entry it has: %v", program, err))
				continue
			}
			if name != base && name != integrations.NameOf(base) {
				notes = append(notes, fmt.Sprintf("host sandbox-roots: %s declares %q, which is not its folder's app", program, name))
				continue
			}
			read = true
			if declares {
				app = name
			}
		}
		switch {
		case app != "":
			proven = append(proven, app)
		case !read:
			unreadable = append(unreadable, folderApp(found.Folder))
		}
	}
	slices.Sort(proven)
	return slices.Compact(proven), unreadable, notes
}

// folderApp is the declaration name an integration folder's app registers
// under: its catalogue name when the folder is a catalogue helper's.
func folderApp(folder string) string {
	base := filepath.Base(folder)
	if name := integrations.NameOf(base); name != "" {
		return name
	}
	return base
}

// rootWideningDeclared reads program's box declaration under the runtime's
// authority: the declaration's name, and whether its box carries the
// ancestor-attributes widening.
func rootWideningDeclared(ctx context.Context, authority RuntimeAuthority, program string) (name string, declares bool, err error) {
	if !authority.TrustsDeclarations() {
		return "", false, fmt.Errorf("this runtime trusts no app's declaration")
	}
	held, err := OpenSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = held.Close() }()
	if err := authority.Trusts(ctx, held); err != nil {
		return "", false, err
	}
	raw, _ := ApplicationV3RetainedManifest(held.Bytes)
	doc, err := registration.DecodeManifest(raw)
	if err != nil {
		return "", false, fmt.Errorf("read the application manifest: %w", err)
	}
	if doc.Name == "" {
		return "", false, errors.New("the application manifest names no app")
	}
	panel, err := ParseApplicationPanel(held.Panel, doc.Name, held.Bytes)
	if err != nil {
		return "", false, err
	}
	if panel == nil || panel.Box == nil {
		return doc.Name, false, nil
	}
	for _, w := range panel.Box.Widenings {
		if w.Kind == box.AncestorAttributes {
			return doc.Name, true, nil
		}
	}
	return doc.Name, false, nil
}
