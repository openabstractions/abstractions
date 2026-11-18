package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestApplicationRolesRefreshLogsOncePerChange(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	r := &runtimeRights{}
	for range 3 {
		if err := r.refreshApplicationRoles(t.Context()); err == nil {
			t.Fatal("a refresh without an applications directory succeeded")
		}
	}
	if n := strings.Count(out.String(), "roles refresh failed"); n != 1 {
		t.Fatalf("failed refresh logged %d times: %s", n, out.String())
	}
}
