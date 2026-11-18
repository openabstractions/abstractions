package main

import (
	"bytes"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// A record's attributes print after its message as sorted key=value pairs.
func TestLogsViewTextKeepsAttributes(t *testing.T) {
	row := wire.ViewRow{Source: "oa", Record: wire.Record{Time: "2026-12-17T16:48:10Z", Level: 0, Msg: "asks: messaging facts preparation",
		Attrs: map[string]string{"total_ms": "31", "path": `C:\a b\index.json`, "failed": "false"}}}
	var out bytes.Buffer
	if err := printViewRow(row, &out, false); err != nil {
		t.Fatal(err)
	}
	want := `asks: messaging facts preparation failed=false path="C:\\a b\\index.json" total_ms=31`
	if !strings.Contains(out.String(), want) {
		t.Fatalf("line %q, want it to contain %q", out.String(), want)
	}
}
