//go:build windows

package main

// The live native-inbox fixture: a child process of this test binary as
// the chat's program, its signed pin, a presence lease and an open inbox.

import (
	"context"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestMessagesNativeChild(t *testing.T) {
	endpoint := os.Getenv("OA_MESSAGES1608_CHILD")
	if endpoint == "" {
		return
	}
	c, err := listen.Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = listen.WriteFrameTo(c, []byte("{}"), 4096); err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
}

func messages1608Call(t *testing.T) (*listen.FramedCall, func()) {
	return messages1608CallImage(t, "")
}

func messages1608CallImage(t *testing.T, selected string) (*listen.FramedCall, func()) {
	t.Helper()
	call, stop, _ := nativeChild(t, selected)
	return call, stop
}

// nativeChild starts this test binary, or selected, as a native chat's
// program with env added, and returns its framed call, its stop and its
// standard input.
func nativeChild(t *testing.T, selected string, env ...string) (*listen.FramedCall, func(), io.Writer) {
	t.Helper()
	id, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mustProviderEndpoint(t, "oa-test-messages1608-"+id[:16])
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	// The retained call is reused by bounded native/race controls after setup.
	// Its fixture deadline must cover that work; cleanup still joins by EOF.
	ctx, cancel := runtimeTestContext(t, t.Context())
	t.Cleanup(cancel)
	accepted := make(chan *listen.FramedCall, 1)
	failed := make(chan error, 1)
	go func() {
		c, e := l.Accept()
		if e != nil {
			failed <- e
			return
		}
		k, e := listen.ReceiveFramed(ctx, c, listen.Program, 4096)
		if e != nil {
			c.Close()
			failed <- e
			return
		}
		accepted <- k
	}()
	exe := testProgram(t)
	if selected != "" {
		exe = selected
	}
	cmd := exec.Command(exe, "-test.run=^TestMessagesNativeChild$", "-test.count=1")
	cmd.Env = append(append(os.Environ(), "OA_MESSAGES1608_CHILD="+endpoint), env...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			in.Close()
			if e := cmd.Wait(); e != nil {
				t.Error(e)
			}
		}
	}
	t.Cleanup(stop)
	select {
	case call := <-accepted:
		t.Cleanup(func() { call.Close() })
		return call, stop, in
	case err := <-failed:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return nil, nil, nil
}

func messages1608Presence(t *testing.T, run *selfRegisteredRun, call *listen.FramedCall, instance, contextName string) string {
	t.Helper()
	return nativeChatPresence(t, run, call, "native-agent", instance, contextName)
}

// nativeChatPresence announces application's chat contextName for the
// process behind call, through its signed pin.
func nativeChatPresence(t *testing.T, run *selfRegisteredRun, call *listen.FramedCall, application, instance, contextName string) string {
	t.Helper()
	p, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	pin, err := call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	_, s, session, _, err := nativeInboxPeer(pin, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Program == "" || p == nil {
		t.Fatal("native caller missing")
	}
	r := run.d.announceInSession(run.ctx, s, session, wire.ApplicationPresence{Application: application, Instance: instance, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: contextName}}})
	if r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	return r.Instance
}

func messages1608Fixture(t *testing.T) (*selfRegisteredRun, string) {
	t.Helper()
	exe := testProgram(t)
	return messages1608FixtureImage(t, exe)
}

// messages1608FixtureImage enrolls program, which the child must run from.
func messages1608FixtureImage(t *testing.T, program string) (*selfRegisteredRun, string) {
	t.Helper()
	run := agent1478Fixture(t)
	original := run.d.decide
	run.d.decide = func(ctx context.Context, s rights.Subject, a, r string) (bool, error) {
		if a == ActionApplicationAnnounce {
			return true, nil
		}
		return original(ctx, s, a, r)
	}
	revision := enrollNativeAgent(t, run, "native-agent", program)
	t.Cleanup(run.d.closeNativeInboxes)
	return run, revision
}

// enrollNativeAgent registers application for program and enrolls it the
// way the person does, answering its question with keep.
func enrollNativeAgent(t *testing.T, run *selfRegisteredRun, application, program string) string {
	t.Helper()
	agent1478Register(t, run, application, identity.NormalizeSubjectProgram(program))
	run.d.agentImage = nil
	pending := agent1478Set(t, run, application, "", true)
	q := agent1478Question(t, run, application)
	answer(t, run.f, q.ID, "keep")
	agent1478Wait(t, run, application, "enrolled")
	return pending.Revision
}

// openLiveChat opens application's chat contextName for a new child
// process, run from image when one is given: a signed pin, a presence lease
// and an open native inbox.
func openLiveChat(t *testing.T, run *selfRegisteredRun, application, contextName string, image ...string) *listen.FramedCall {
	t.Helper()
	call, _ := messages1608CallImage(t, append(image, "")[0])
	instance := nativeChatPresence(t, run, call, application, "", contextName)
	if got := run.d.openNativeInbox(run.ctx, call, instance, contextName, "ready"); got.outcome != "opened" {
		t.Fatal("chat did not open", application, contextName, got.outcome)
	}
	return call
}

func messages1608Row(t *testing.T, d *applicationDirectory) *nativeInbox {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.nativeInboxes == nil {
		return nil
	}
	return d.nativeInboxes.rows["native-agent\x00ctx"]
}

