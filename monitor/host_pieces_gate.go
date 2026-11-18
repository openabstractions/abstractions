package main

import (
	"context"
	"errors"
	"io"
	"log"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// errHostPiecesOwned reports that the app's installed integration, or the
// removal of it, decides the app's OpenAbstractions settings.
var errHostPiecesOwned = errors.New("the app's integration keeps its OpenAbstractions settings")

// holdInstalledHelper holds party's installed integration helper; tests
// replace it.
var holdInstalledHelper = func(ctx context.Context, party setup.AgentParty) (io.Closer, error) {
	image, err := setup.HoldInstalledAgentImage(ctx, party)
	if err != nil {
		return nil, err
	}
	return image, nil
}

// hostPiecesGate decides whether the core may write party's app's MCP
// entry, Mod or allow rule now. An installed integration helper, or a
// removal that names the integration, means the core writes nothing. Any
// other failure stops this write, logs one line, and the next pass reads
// again.
func (p *servicePanel) hostPiecesGate(ctx context.Context, party setup.AgentParty) error {
	image, err := holdInstalledHelper(ctx, party)
	if err == nil {
		_ = image.Close()
		return errHostPiecesOwned
	}
	if !errors.Is(err, setup.ErrNoInstalledAgentImage) {
		log.Printf("panel: %s settings left unwritten: installed integration unreadable: %v", party, err)
		return err
	}
	removed, err := p.removalNames(ctx, integrations.HelperOf(string(party)))
	if err != nil {
		log.Printf("panel: %s settings left unwritten: removals unread: %v", party, err)
		return err
	}
	if removed {
		return errHostPiecesOwned
	}
	return nil
}

// removalNames reports whether a removal of the person's names app.
func (p *servicePanel) removalNames(ctx context.Context, app string) (bool, error) {
	operator, err := appRemovedOperator(p, ctx)
	if err != nil {
		return false, err
	}
	cursor := ""
	for {
		page, err := operator.RemovalsForPerson(ctx, cursor)
		if err != nil {
			return false, err
		}
		if page.Outcome != applications.OutcomePage {
			return false, errors.New("removals read " + page.Outcome.String())
		}
		for _, r := range page.Removals {
			if r.Application == app {
				return true, nil
			}
		}
		if page.Cursor == "" || page.Cursor == cursor {
			return false, nil
		}
		cursor = page.Cursor
	}
}

// mayWriteHostPieces asks gate before a write into an app's settings, Mod
// folder or allow rule; a nil gate writes.
func mayWriteHostPieces(ctx context.Context, gate func(context.Context) error) error {
	if gate == nil {
		return nil
	}
	return gate(ctx)
}
