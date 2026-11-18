package main

import (
	"context"
	"log/slog"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// heldResolver resolves through the fixture runtime once release closes.
type heldResolver struct{ release <-chan struct{} }

func (h heldResolver) ResolveService(ctx context.Context, contract string, need resolution.Requirements) (resolution.Binding, error) {
	select {
	case <-h.release:
		return panelMachine().ResolveService(ctx, contract, need)
	case <-ctx.Done():
		return resolution.Binding{}, ctx.Err()
	}
}

// A record written while the runtime is still answering the first binding
// stays queued and reaches the history.
func TestPanelRecordWaitsForASlowFirstBinding(t *testing.T) {
	own(t)
	panelLoggingRuntime(t, nil)
	p := newTestPanel(t)
	release := make(chan struct{})
	p.log.machine = heldResolver{release: release}
	ctx, cancel := context.WithTimeout(t.Context(), testWait(t))
	defer cancel()
	if err := p.log.record(ctx, slog.LevelInfo, "slow first binding", nil); err != nil {
		t.Fatalf("the record was not queued: %v", err)
	}
	close(release)
	p.log.close(ctx)
	reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.WithContext(ctx).Read("", 256, 65536)
	if err != nil || page.Outcome != wire.PageOutcomePage || !page.AtEnd {
		t.Fatalf("history page %s %v", page.Outcome, err)
	}
	if len(page.Records) != 1 || page.Records[0].Msg != "slow first binding" {
		t.Fatalf("history holds %+v", page.Records)
	}
}
