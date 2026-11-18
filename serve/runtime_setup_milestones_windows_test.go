package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

const setupMilestoneEndpoint = "OA_TEST_SETUP_MILESTONE_ENDPOINT"

// The local milestone check normally completes within a fraction of a second.
// This bound gives queued writes and the retained sink room under heavier load.
const setupMilestoneRetentionWait = 10 * time.Second
const setupMilestonePollInterval = 20 * time.Millisecond

func TestSetupMilestonePublisherUsesReadableHeldSignature(t *testing.T) {
	signed, err := exec.LookPath("git.exe")
	if err != nil {
		t.Skip("no local Git Authenticode fixture")
	}
	code, proof, err := identity.VerifyFile(signed, nil)
	if err != nil || proof != identity.ProofBound || !sameShippedPublisher(code, code) {
		t.Skipf("local Git fixture lacks a trusted embedded publisher: %v", err)
	}
	image, err := openPanelImage(t.Context(), fileid.Self, signed, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	if !setupPublisherMatches(t.Context(), fileid.Self, image, signed) {
		t.Fatal("same signed publisher refused through readable native custody")
	}
}

func TestDefaultRetentionKeepsExactPanelSetupMilestones(t *testing.T) {
	program := testProgram(t)
	root := t.TempDir()
	panelPath := filepath.Join(root, oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0])
	source, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	copy, err := os.Create(panelPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(copy, source)
	closeErr := copy.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("copy Panel fixture: %v, %v", err, closeErr)
	}
	panel, err := openPanelImage(t.Context(), fileid.Self, panelPath, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	defer panel.Close()
	panelInfo, err := panel.File().Stat()
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	rights := &runtimeRights{owner: account.Uid, operators: []string{filepath.Join(root, "openabstractions.exe")},
		panels: panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{panelPath}}}
	options, sink, _ := memoryRuntime(t, t.Context(), func(o *host.Options) {
		o.LogKeepInfoMilestone = runtimeSetupMilestones(rights, func(_ context.Context, _ *identity.Peer, image fileid.Handle, _ string) bool {
			info, err := image.File().Stat()
			return err == nil && os.SameFile(info, panelInfo)
		})
	})
	cmd := exec.CommandContext(t.Context(), panelPath, "-test.run=^TestSetupMilestonePanelFixture$")
	cmd.Env = append(os.Environ(), setupMilestoneEndpoint+"="+options.Endpoint)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Panel fixture: %v\n%s", err, out)
	}
	writer, err := client.New(options.Endpoint).ResolveLoggingSink(t.Context(), client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []wire.Record{
		logRecord(wire.LevelInfo, "setup step accepted", map[string]string{"setup_step": "foreign"}),
		logRecord(wire.LevelWarn, "ordinary warning", nil),
	} {
		if err := writer.WithContext(t.Context()).Write(record); err != nil {
			t.Fatal(err)
		}
	}
	self, err := runtimeAttributedLogWriter(sink)
	if err != nil {
		t.Fatal(err)
	}
	if err := self.Write(logstore.Record{Level: logstore.LevelInfo, Time: logstore.At(time.Now()), Msg: "OA updated its model service"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(setupMilestoneRetentionWait)
	if caller := testWaitDeadline(t); caller.Before(deadline) {
		deadline = caller
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	for {
		if err := sink.Flush(); err != nil {
			t.Fatal(err)
		}
		page, err := sink.Read("", 256, 65536)
		if err != nil || page.Outcome != wire.PageOutcomePage || !page.AtEnd {
			t.Fatalf("retained Activity: %s %v", page.Outcome, err)
		}
		var messages, steps []string
		for _, record := range page.Records {
			switch record.Msg {
			case "setup step accepted", "setup step ended":
				if record.Level != wire.LevelInfo || record.Attrs["setup_step"] == "foreign" {
					t.Fatalf("untrusted or changed milestone %+v", record)
				}
				steps = append(steps, record.Attrs["setup_step"])
			case "unrelated panel info":
				t.Fatalf("ordinary INFO persisted %+v", record)
			default:
				messages = append(messages, record.Msg)
			}
		}
		slices.Sort(steps)
		if slices.Equal(steps, []string{"first", "first", "second"}) &&
			slices.Contains(messages, "ordinary warning") && slices.Contains(messages, "OA updated its model service") {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("retained steps %v and messages %v", steps, messages)
		case <-time.After(setupMilestonePollInterval):
		}
	}
}

func TestSetupMilestonePanelFixture(t *testing.T) {
	endpoint := os.Getenv(setupMilestoneEndpoint)
	if endpoint == "" {
		t.Skip("runs as the native Panel fixture")
	}
	writer, err := client.New(endpoint).ResolveLoggingSink(t.Context(), client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []wire.Record{
		logRecord(wire.LevelInfo, "setup step accepted", map[string]string{"setup_step": "first", "action": "install", "component": "panel"}),
		logRecord(wire.LevelInfo, "setup step accepted", map[string]string{"setup_step": "second", "action": "install", "component": "panel"}),
		logRecord(wire.LevelInfo, "setup step ended", map[string]string{"setup_step": "first", "outcome": "succeeded"}),
		logRecord(wire.LevelInfo, "unrelated panel info", nil),
	} {
		if err := writer.WithContext(t.Context()).Write(record); err != nil {
			t.Fatal(err)
		}
	}
}
