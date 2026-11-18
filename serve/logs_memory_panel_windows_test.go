package main

import (
	"context"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"os"
	"os/user"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Only the person's Panel reads every application's records in memory
// (LOG-P11): the runtime's panelLogReads requires an admitted Panel image and
// its whole-history rule. The same program with the same rule, absent from the
// Panel roster as the CLI is, is refused; so is the Panel without the rule.
func TestOnlyThePanelReadsEveryApplicationsMemory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	panel, err := openPanelImage(ctx, fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	asPanel := &runtimeRights{panels: panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{program}}}
	t.Cleanup(asPanel.close)
	asCLI := &runtimeRights{}
	var current atomic.Pointer[runtimeRights]
	current.Store(asPanel)
	options, _, policy := memoryRuntime(t, ctx, func(o *host.Options) {
		history := o.LogHistoryPolicy
		o.LogApplicationHistoryPolicy.Person = func(ctx context.Context, peer *identity.Peer) error {
			return current.Load().panelLogReads(history)(ctx, peer)
		}
	})
	machine := client.New(options.Endpoint)
	log, err := machine.ResolveLoggingSink(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "info in memory", nil)); err != nil {
		t.Fatal(err)
	}
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	all := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionAllApps}
	read := func() logwire.HistoryPageOutcome {
		t.Helper()
		page, err := reader.WithContext(ctx).ReadMemory(all, "", 64, 65536, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		return page.Outcome
	}
	if outcome := read(); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("Panel without the whole-history rule: %s", outcome)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(program)}
	if err := policy.Set(subject, host.LogHistoryAction, host.LogHistoryResource, true); err != nil {
		t.Fatal(err)
	}
	current.Store(asCLI)
	if outcome := read(); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("an operator outside the Panel roster read every application's memory: %s", outcome)
	}
	current.Store(asPanel)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		page, err := reader.WithContext(ctx).ReadMemory(all, "", 64, 65536, false, 0)
		if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
			t.Fatalf("the Panel's memory read: %+v %v", page.Outcome, err)
		}
		if len(page.Records) > 0 && page.Records[len(page.Records)-1].Msg == "info in memory" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Panel never saw the INFO record: %+v", page)
		}
	}
}
