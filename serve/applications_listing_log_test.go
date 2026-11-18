package main

import (
	"context"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A listing filtered by the caller's read rights writes no line per hidden
// app; a refused call still writes its one line.
func TestListingLogsNoLinePerHiddenApp(t *testing.T) {
	run, request := agentUpdateFixture(t)
	var listed int
	logged := captureStandardLog(t, func() {
		page, _, _ := run.d.snapshot(run.ctx, run.f.cli)
		for _, app := range page.Applications {
			for _, m := range request.Members {
				if app.Descriptor.Name == m.Application {
					listed++
				}
			}
		}
	})
	if listed != 0 {
		t.Fatalf("a caller without read rights listed %d connections", listed)
	}
	if strings.Contains(logged, "applications: refused") {
		t.Fatalf("the listing logged its filter:\n%s", logged)
	}
	d := registration1459Directory(t, t.TempDir())
	registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { return false, nil }
	reader := rights.Subject{Account: "account", Program: "reader"}
	v3 := captureStandardLog(t, func() {
		if views, _, _, out := d.applicationV3Snapshot(run.ctx, reader, ""); out != wire.ApplicationOutcomePage || len(views) != 0 {
			t.Fatalf("a caller without read rights listed %+v (%v)", views, out)
		}
	})
	if strings.Contains(v3, "applications: refused") {
		t.Fatalf("the registration listing logged its filter:\n%s", v3)
	}
	one := captureStandardLog(t, func() {
		d.applicationV3Snapshot(run.ctx, reader, "native")
	})
	if strings.Count(one, "applications: refused") != 1 {
		t.Fatalf("a refused read of one app logged:\n%s", one)
	}
	refused := captureStandardLog(t, func() {
		run.d.authorized(run.ctx, run.f.cli, ActionApplicationRead, "app:"+request.Members[0].Application)
	})
	if strings.Count(refused, "applications: refused") != 1 {
		t.Fatalf("a refused call logged:\n%s", refused)
	}
}
