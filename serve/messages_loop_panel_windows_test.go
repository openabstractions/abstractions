//go:build windows

package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestMessageLoopPanelReadsActualStop(t *testing.T) {
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	f := messagesObserveFixture(t)
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	f.store.loopLimit = f.store.configuredMessageLoopLimit
	program := testProgram(t)
	panelPath := filepath.Join(t.TempDir(), oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0])
	module, err := filepath.Abs(filepath.Join("..", "monitor"))
	if err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(ctx, "go", "-C", module, "test", "-c", "-o", panelPath, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile Panel fixture: %v\n%s", err, output)
	}
	panel, err := openPanelImage(ctx, fileid.Self, panelPath, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	rights := testRights(t, t.TempDir())
	rights.operators = []string{rights.operators[0], panelPath}
	rights.panels = panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{panelPath}}
	t.Cleanup(rights.close)
	// The agents retain their enrolment fixture. The Panel's authority comes
	// from the runtime's installed operator rules for its exact process image.
	f.run.d.operator = rights.isOperator
	f.run.d.connectPeer = rights.isPanelPeer
	priorDecide := f.run.d.decide
	f.run.d.decide = func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationManage && rights.isOperator(subject.Program) {
			return rights.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
		}
		return priorDecide(ctx, subject, action, resource)
	}
	nonce, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint("loop-panel-apps-" + nonce)
	applications, err := listenApplications(endpoint, f.run.d, rights.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { applications.Close() })
	applications.messages, applications.messageRights = f.store, f.reader.host.messageRights
	f.reader.host, f.other.host = applications, applications
	options, _, _ := memoryRuntime(t, ctx, func(o *host.Options) {
		ownLog, err := runtimeAttributedLogWriter(o.Sink)
		if err != nil {
			t.Fatal(err)
		}
		if err := applications.configureMessageAudit(ownLog); err != nil {
			t.Fatal(err)
		}
		configureApplications(o, applications, endpoint)
		gateByRights(o, rights.decider())
		o.LogApplicationHistoryPolicy.Person = rights.panelLogReads(o.LogHistoryPolicy)
		o.LogApplicationHistoryPolicy.RuntimeTargets = runtimeLogTargets(runtimeLogEmitter, func(err error) { t.Fatal(err) })
		rights.configure(o, runtimeComposedActions(*o))
		if err := rights.install(o.RightsActions, installationRules(*o, nil)); err != nil {
			t.Fatal(err)
		}
	})
	panelEnv := append(os.Environ(), "OA_TEST_LOOP_ACTIVITY_ENDPOINT="+options.Endpoint, "OA_TEST_LOOP_ACTIVITY_PROGRAM="+program)
	runPanel := func(extra ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, panelPath, "-test.run=^TestMessageLoopPanelNativeReaderFixture$")
		cmd.Env = append(panelEnv, extra...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native Panel reply loop controls: %v\n%s", err, output)
		}
	}
	runPanel("OA_TEST_LOOP_PANEL_PHASE=settings")
	const left, right = "loop-panel-source", "loop-panel-receiver"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	initial, err := first.Send(a, left, msg.SendRequest{
		To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: "private first note",
		IdempotencyKey: "loop-panel-activity", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(),
	})
	if err != nil || initial.Outcome != msg.OutcomeSent {
		t.Fatal(initial, err)
	}
	parent := initial
	for i := range 6 {
		sender, instance, source := second, b, right
		if i%2 != 0 {
			sender, instance, source = first, a, left
		}
		reply, err := sender.Reply(instance, source, parent.MessageID, fmt.Sprintf("private loop reply %d", i))
		if i == 5 {
			if err != nil || reply.Reason != "loop" {
				t.Fatal(reply, err)
			}
			break
		}
		if err != nil || reply.Outcome != msg.OutcomeSent {
			t.Fatal(reply, err)
		}
		parent = reply
	}
	stops, err := f.store.messageLoopStops(ctx)
	if err != nil || len(stops) != 1 {
		t.Fatalf("native stop: %+v %v", stops, err)
	}
	if err := applications.flushMessageLoopActivity(ctx); err != nil {
		t.Fatal(err)
	}
	stop := stops[0]
	runPanel("OA_TEST_LOOP_PANEL_PHASE=continue",
		"OA_TEST_LOOP_ACTIVITY_ID=loop-"+stop.StopID,
		"OA_TEST_LOOP_STOP_ID="+stop.StopID, "OA_TEST_LOOP_STOP_CONVERSATION="+stop.Conversation,
		"OA_TEST_LOOP_ACTIVITY_THREAD="+initial.ContextID,
		"OA_TEST_LOOP_ACTIVITY_STOPPED="+strconv.FormatInt(stop.StoppedAt, 10),
		"OA_TEST_LOOP_ACTIVITY_FROM="+stop.FirstContext,
		"OA_TEST_LOOP_ACTIVITY_TO="+stop.SecondContext,
	)
	if reply, err := first.Reply(a, left, parent.MessageID, "private loop reply 5"); err != nil || reply.Outcome != msg.OutcomeSent {
		t.Fatalf("Panel Continue did not allow the original reply: %+v %v", reply, err)
	}
}
