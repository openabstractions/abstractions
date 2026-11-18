//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

const boxGapCursor = "OA_BOX_GAP_CURSOR"

func init() {
	if os.Getenv(boxProbeMode) == "read-complete-gap" {
		os.Exit(boxReadCompleteGap())
	}
}

type boxCompleteGapReceipt struct {
	Own, Continued, OtherBox, ImagePath wire.CompleteLogPage
}

func boxReadCompleteGap() int {
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	machine := client.New(os.Getenv(boxProbeEndpoint))
	reader, err := machine.ResolveLoggingReaderV2(ctx, local)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	image, err := testProgramPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var receipt boxCompleteGapReceipt
	for _, query := range []struct {
		program, cursor string
		page            *wire.CompleteLogPage
	}{
		{os.Getenv(boxProbeSelf), "", &receipt.Own},
		{os.Getenv(boxProbeSelf), os.Getenv(boxGapCursor), &receipt.Continued},
		{os.Getenv(boxProbePeer), "", &receipt.OtherBox},
		{image, "", &receipt.ImagePath},
	} {
		target := wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionOneApp, Program: query.program}
		*query.page, err = reader.WithContext(ctx).ReadComplete(target, query.cursor, 64, 65536)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	data, err := json.Marshal(receipt)
	if err == nil {
		err = os.WriteFile(os.Getenv(boxProbeOut), data, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

func TestBoxReadCompleteReportsOneKnownGapAfterRights(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this test transport")
	}
	const app = "box-log-gap-probe"
	options, _ := isolatedRuntime(t)
	damage := seedReadCompleteArchive(t, options.out)
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("isolated boxed logging runtime startup: %v", err)
	case <-time.After(runtimeWait):
		cancel()
		t.Fatal("isolated boxed logging runtime did not start")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "isolated boxed logging runtime"); err != nil {
			t.Error(err)
		}
	})
	workspace := t.TempDir()
	program := copyTestBinaryTo(t, t.TempDir(), app)
	root := filepath.Join(options.stateDir, "boxes")
	locate := func(name, workspace string) box.Box {
		t.Helper()
		b, err := box.Locate(root, name, workspace)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	self := locate(app, workspace)
	other := locate(app, t.TempDir())
	if self.Subject == other.Subject {
		t.Fatal("fixture workspaces resolve to the same box")
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(self.Profile); err != nil {
			t.Error(err)
		}
	})
	run := func(name, cursor string) boxCompleteGapReceipt {
		t.Helper()
		out := filepath.Join(workspace, name+".json")
		args := []string{app, workspace, "--program", program, "--state-dir", options.stateDir}
		for key, value := range map[string]string{
			boxProbeMode: "read-complete-gap", boxProbeEndpoint: options.endpoint, boxProbeOut: out,
			boxProbeSelf: self.Subject, boxProbePeer: other.Subject, boxGapCursor: cursor,
		} {
			t.Setenv(key, value)
			args = append(args, "--env", key)
		}
		var stdout, diagnostics bytes.Buffer
		if err := runCommand(args, &stdout, &diagnostics); err != nil {
			t.Fatalf("box %s: %v\n%s\n%s", name, err, &stdout, &diagnostics)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("box %s receipt: %v\n%s\n%s", name, err, &stdout, &diagnostics)
		}
		var receipt boxCompleteGapReceipt
		if err := json.Unmarshal(data, &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	requireRefusal := func(page wire.CompleteLogPage, cursor string, want wire.CompleteLogOutcome) {
		t.Helper()
		if page.Outcome != want || len(page.Records) != 0 || page.Next != cursor || page.AtEnd {
			t.Fatalf("boxed ReadComplete: outcome %s, rows %d, cursor unchanged %t, end %t; want %s", page.Outcome, len(page.Records), page.Next == cursor, page.AtEnd, want)
		}
	}
	clean := run("clean", "")
	if clean.Own.Outcome != wire.CompleteLogOutcomePage || len(clean.Own.Records) != 0 || !clean.Own.AtEnd || clean.Own.Next == "" {
		t.Fatalf("box did not have access to its own clean history: %s, end %t", clean.Own.Outcome, clean.Own.AtEnd)
	}
	requireRefusal(clean.OtherBox, "", wire.CompleteLogOutcomeNotPermitted)
	requireRefusal(clean.ImagePath, "", wire.CompleteLogOutcomeForbidden)
	damage()
	observed := run("gap", clean.Own.Next)
	requireRefusal(observed.Own, "", wire.CompleteLogOutcomeGap)
	requireRefusal(observed.Continued, clean.Own.Next, wire.CompleteLogOutcomeGap)
	requireRefusal(observed.OtherBox, "", wire.CompleteLogOutcomeNotPermitted)
	requireRefusal(observed.ImagePath, "", wire.CompleteLogOutcomeForbidden)
}
