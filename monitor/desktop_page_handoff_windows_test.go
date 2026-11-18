//go:build windows

package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestPanelPageHandoffOpensKnownPagesOnly(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)
	run := &panelRun{key: "key1"}
	open := run.pageHandoff(panelResourceOriginWindows)
	target, ok := open("questions")
	if !ok || target != panelResourceOriginWindows+"/rights?k=key1" {
		t.Fatalf("questions: %q %v", target, ok)
	}
	if target, ok := open("../../evil"); ok || target != "" {
		t.Fatalf("unknown page accepted: %q", target)
	}
	text := logged.String()
	if !strings.Contains(text, `handed page" page=questions`) || !strings.Contains(text, "handed page ignored") {
		t.Fatal(text)
	}
}
