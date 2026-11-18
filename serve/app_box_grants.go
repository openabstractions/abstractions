package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// An app's boxes and the folders the person gave each, for the Panel's
// folders section (ruling 2026-11-27 panel-declarations item 3). The person's
// door reads them and adds one folder the person picked, as
// `openabstractions box grant` does. Removal stays with that command.

// Bounds of one BoxGrants answer: it fits one frame.
const (
	boxGrantsWorkspaces = 8
	boxGrantsPerBox     = 32
	boxGrantsPath       = 1024
)

func boxGrantsRefusal(outcome wire.Outcome, reason string) wire.BoxGrants {
	return wire.BoxGrants{Outcome: outcome, Workspaces: []wire.BoxWorkspace{}, Reason: reason}
}

// boxGrantsRoot is the boxes folder beside the applications directory.
func (d *applicationDirectory) boxGrantsRoot() (string, error) {
	return boxRoot(filepath.Dir(d.dir))
}

// boxGrants reads app's boxes into one bounded answer of outcome.
func boxGrantsRead(root, app string, outcome wire.Outcome) (wire.BoxGrants, error) {
	boxes, skipped, err := box.AppBoxes(root, app)
	if err != nil {
		return wire.BoxGrants{}, err
	}
	out := wire.BoxGrants{Outcome: outcome, Application: app, Workspaces: []wire.BoxWorkspace{}, Omitted: int64(skipped)}
	for _, b := range boxes {
		if len(out.Workspaces) == boxGrantsWorkspaces || !boxGrantsPathFits(b.Workspace) {
			out.Omitted += int64(1 + len(b.Grants))
			continue
		}
		ws := wire.BoxWorkspace{Workspace: b.Workspace, Grants: []wire.BoxGrant{}}
		for _, g := range b.Grants {
			if len(ws.Grants) == boxGrantsPerBox || !boxGrantsPathFits(g.Path) {
				out.Omitted++
				continue
			}
			ws.Grants = append(ws.Grants, wire.BoxGrant{Folder: g.Path, Read: g.Read, Picked: g.Picked})
		}
		out.Workspaces = append(out.Workspaces, ws)
	}
	return out, nil
}

func boxGrantsPathFits(path string) bool {
	return path != "" && len(path) <= boxGrantsPath && !strings.ContainsFunc(path, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f })
}

// readBoxGrants answers ReadBoxGrants. Records that cannot be read answer
// unavailable with one log line.
func (d *applicationDirectory) readBoxGrants(app string) wire.BoxGrants {
	if !identity.ValidBoxApp(app) {
		return boxGrantsRefusal(wire.OutcomeInvalid, "application")
	}
	root, err := d.boxGrantsRoot()
	if err == nil {
		var answer wire.BoxGrants
		if answer, err = boxGrantsRead(root, app, wire.OutcomePage); err == nil {
			return answer
		}
	}
	d.reportBox(fmt.Errorf("box grants of %s: %w", app, err))
	return boxGrantsRefusal(wire.OutcomeUnavailable, "state")
}

// grantBoxFolder gives app's box in workspace the folder the person picked,
// with the protected folders `openabstractions box grant` uses. A folder the
// box kit refuses is invalid with its reason.
func (d *applicationDirectory) grantBoxFolder(ctx context.Context, app, workspace, folder string, read bool) wire.BoxGrants {
	if !identity.ValidBoxApp(app) {
		return boxGrantsRefusal(wire.OutcomeInvalid, "application")
	}
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(folder) {
		return boxGrantsRefusal(wire.OutcomeInvalid, "folder")
	}
	if err := ctx.Err(); err != nil {
		return boxGrantsRefusal(wire.OutcomeUnavailable, "cancelled")
	}
	root, err := d.boxGrantsRoot()
	if err != nil {
		d.reportBox(fmt.Errorf("box grants of %s: %w", app, err))
		return boxGrantsRefusal(wire.OutcomeUnavailable, "state")
	}
	access := sandbox.Modify
	if read {
		access = sandbox.ReadExecute
	}
	if err := box.GrantFolder(root, app, filepath.Clean(workspace), filepath.Clean(folder), access, boxProtected(root)); err != nil {
		if errors.Is(err, sandbox.ErrUnsupported) {
			return boxGrantsRefusal(wire.OutcomeUnavailable, "unsupported")
		}
		return boxGrantsRefusal(wire.OutcomeInvalid, boxGrantsReason(err))
	}
	answer, err := boxGrantsRead(root, app, wire.OutcomeApplied)
	if err != nil {
		d.reportBox(fmt.Errorf("box grants of %s: %w", app, err))
		return boxGrantsRefusal(wire.OutcomeApplied, "")
	}
	return answer
}

// boxGrantsReason is the box kit's refusal as at most 256 bytes of one line.
func boxGrantsReason(err error) string {
	reason := strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r <= 0x9f {
			return ' '
		}
		return r
	}, err.Error())
	for len(reason) > 256 {
		_, size := lastRune(reason)
		reason = reason[:len(reason)-size]
	}
	return reason
}

func lastRune(s string) (rune, int) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i]&0xC0 != 0x80 {
			return rune(s[i]), len(s) - i
		}
	}
	return 0, 1
}

func (r *applicationsOperatorReceiver) ReadBoxGrants(application string) (wire.BoxGrants, error) {
	if !r.personBoxCaller() {
		return boxGrantsRefusal(wire.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.readBoxGrants(application), nil
}

func (r *applicationsOperatorReceiver) GrantBoxFolder(application, workspace, folder string, read bool) (wire.BoxGrants, error) {
	if !r.personBoxCaller() {
		return boxGrantsRefusal(wire.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.grantBoxFolder(r.ctx, application, workspace, folder, read), nil
}
