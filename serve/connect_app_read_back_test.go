package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// readBackRunsOut applies the repair and then answers no read until two
// reads have run out, as a check whose budget ends after its repair.
type readBackRunsOut struct {
	*standInIntegration
	mu     sync.Mutex
	silent int
}

func (s *readBackRunsOut) command(ctx context.Context, name, tool string) (appmodel.CommandResult, error) {
	result, err := s.standInIntegration.command(ctx, name, tool)
	if err == nil && tool == integrationConnectionUpdate {
		s.mu.Lock()
		s.silent = 2
		s.mu.Unlock()
	}
	return result, err
}

func (s *readBackRunsOut) host(ctx context.Context, name string) (hostFacts, error) {
	s.mu.Lock()
	silent := s.silent > 0
	if silent {
		s.silent--
	}
	s.mu.Unlock()
	if silent {
		return hostFacts{}, context.DeadlineExceeded
	}
	return s.standInIntegration.host(ctx, name)
}

// A repair whose read-back ran out of the check's budget asks for the next
// check at once, and that check's answer is what the row says.
func TestARepairWhoseReadBackRanOutIsCheckedAgainAtOnce(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Program Files\Codex\resources\mcp.exe`)
	host.integrationCalls = &readBackRunsOut{standInIntegration: stand}
	var passes atomic.Int32
	run.d.integrationRecheck = func() { passes.Add(1) }
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 1 {
		t.Fatalf("the check ran %d repairs", stand.updates)
	}
	if n := passes.Load(); n != 1 {
		t.Fatalf("a repair without a read-back asked for %d passes at once", n)
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected || stand.updates != 1 {
		t.Fatalf("after the next check: %d repairs, row %+v", stand.updates, row)
	}
}
