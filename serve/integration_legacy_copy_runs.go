package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// legacyCopyExits reports the processes that run a per-account copy of an
// earlier core; tests replace it.
var legacyCopyExits = releases.CopyExits

// legacyCopyCauses holds, by app name, the last reason its legacy entry
// stayed, so each reason is written once.
var legacyCopyCauses sync.Map

// legacyCopyRuns reports whether a process runs program, the per-account
// copy the legacy entry of name holds, or whether that cannot be read. When
// processes run it, discovery is asked for another pass once they have all
// ended. When the process list cannot be read, the next try comes with the
// next discovery pass: a change of an integrations folder, a Connect, or the
// next start of the runtime.
func (d *applicationDirectory) legacyCopyRuns(ctx context.Context, name, program string) bool {
	exited, running, err := legacyCopyExits(ctx, program)
	cause := ""
	switch {
	case err != nil:
		cause = "the processes that run it cannot be read: " + err.Error()
	case running && exited == nil:
		cause = "a process may run it"
	case running:
		cause = "a process runs it"
	}
	if cause == "" {
		legacyCopyCauses.Delete(name)
		return false
	}
	if prior, ok := legacyCopyCauses.Swap(name, cause); !ok || prior != cause {
		slog.Info("applications: the legacy entry stays while its copy runs", "app", name, "program", program, "cause", cause)
	}
	if exited != nil {
		go func() {
			select {
			case <-exited:
			case <-ctx.Done():
				return
			}
			if recheck := d.integrationRecheck; recheck != nil {
				recheck()
			}
		}()
	}
	return true
}
