//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-asks/go/catalogue"
	store "github.com/openabstractions/abstraction-cas/go/api"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

func boxedOpenCodeFixtureRuntime(t *testing.T) (runtimeFlags, *applicationsHost) {
	t.Helper()
	var state string
	ready := make(chan *applicationsHost, 1)
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(dir string, h *applicationsHost) {
		if dir == state {
			ready <- h
		}
		previous(dir, h)
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		state = o.stateDir
		o.logKeep = "info"
	})
	return options, <-ready
}

func keepBoxedOpenCodeFixture(t *testing.T, options runtimeFlags, applicationHost *applicationsHost, program string) {
	t.Helper()
	stampBoxedOpenCodeFixture(t, program)
	keepStampedOpenCodeFixture(t, options, applicationHost, program, program)
}

func keepStampedOpenCodeFixture(t *testing.T, options runtimeFlags, applicationHost *applicationsHost, declaring, program string) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	operator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	seedBoxedOpenCodeFixtureDeclaration(t, ctx, applicationHost.directory, declaring)
	service, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		t.Fatal(err)
	}
	keep := applications.NewApplicationsClient(service.Transport().WithContext(ctx))
	if got, err := keep.AskConfirmation("opencode"); err != nil || got.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("ask to Keep fixture: %+v %v", got, err)
	}
	var seen []string
	var lastHold error
	for ctx.Err() == nil {
		page, err := operator.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		seen = seen[:0]
		for _, r := range page.Records {
			if r.Option == "" {
				seen = append(seen, r.Key)
			}
			if catalogue.IsSelfRegistered(r.Key) && r.Option == "" {
				if _, err := operator.AnswerQuestionContext(ctx, r.ID, "keep"); err != nil {
					t.Fatal(err)
				}
			}
		}
		held, _, err := holdKeptBox(ctx, options.stateDir, openCodeBoxApplication, program)
		if err == nil {
			held.Close()
			return
		}
		lastHold = err
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the fixture OpenCode image was not visibly kept: %v; open questions: %q", lastHold, seen)
}

// These launch fixtures use an unsigned executable they own. Seed its exact
// prior declaration directly in disposable state so the real launch and Keep
// tests do not depend on bypassing current connector registration policy.
func seedBoxedOpenCodeFixtureDeclaration(t *testing.T, ctx context.Context, d *applicationDirectory, program string) {
	t.Helper()
	held, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	program = identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))
	_, digest, err := d.v3.decode(held.Bytes, program, held)
	if err != nil {
		t.Fatal(err)
	}
	file := applicationV3ManifestFile{Raw: slices.Clone(held.Bytes), Panel: slices.Clone(held.Panel), Digest: digest,
		Source: applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof},
		Image:  held.ImageSHA256, ImageSize: held.ImageSize}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	// A self registration's publish writes the operators' read and activate
	// on its entry (registeredSelf, APPLICATIONS.md); the seed stands in for
	// that publish and writes them too. Deferred first, it runs after the
	// unlock, as in publishApplicationV3Candidate.
	defer func() {
		if d.registeredSelf != nil {
			d.registeredSelf(openCodeBoxApplication)
		}
	}()
	d.mu.Lock()
	defer d.unlock()
	if err := d.withRegistrationStorageLocked(ctx, func(legacyEntries map[string]legacy.ApplicationDescriptor) error {
		next := maps.Clone(d.v3.entries)
		next[openCodeBoxApplication] = applicationV3Registration{
			Revision: revision, FileRevision: revision, FileHash: applicationV3Hash(raw), State: "pending", Source: "self",
		}
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, d.v3.filePath(revision), store.Value{}, raw); err != nil {
			return err
		}
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		d.v3.files[openCodeBoxApplication] = file
		return d.projectApplicationV3Locked(legacyEntries)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnsignedGatewayNamedImageIsAnOrdinaryApp(t *testing.T) {
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "openabstractions-mcp.exe")
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: openCodeBoxApplication, Title: "OpenCode fixture",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	if err := os.WriteFile(program, manifestPE(raw, false), 0o600); err != nil {
		t.Fatal(err)
	}
	program = identity.NormalizeSubjectProgram(program)
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) {
		t.Fatal("an image OA did not sign reached the installed gateway lookup")
		return false, nil
	}
	self := rights.Subject{Account: run.f.answerer.Account, Program: program}
	if got := run.d.registerApplicationV3(run.ctx, self, fileid.Self, program, ""); got.Reason == "shared_gateway" || got.Reason == "signed_source" {
		t.Fatal("an unsigned image was judged by its file name", got)
	}
}

func stampBoxedOpenCodeFixture(t *testing.T, program string) {
	t.Helper()
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "opencode", Title: "OpenCode",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	stampApplicationManifestFixture(t, program, raw)
}

func stampApplicationManifestFixture(t *testing.T, program string, raw []byte) {
	t.Helper()
	if err := plugtest.StampNamedResources(program, map[string][]byte{plugtest.ApplicationManifestResource: raw}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeCoreRequiresExactCurrentKeep(t *testing.T) {
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	state := filepath.Dir(run.d.dir)
	program := filepath.Join(t.TempDir(), "opencode.exe")
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "opencode", Title: "OpenCode fixture",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	image := manifestPE(raw, false)
	if err := os.WriteFile(program, image, 0o600); err != nil {
		t.Fatal(err)
	}
	seedBoxedOpenCodeFixtureDeclaration(t, run.ctx, run.d, program)
	if _, _, err := holdKeptBox(run.ctx, state, openCodeBoxApplication, program); !errors.Is(err, errKeptBoxImage) {
		t.Fatalf("pending registration admitted: %v", err)
	}
	alias := filepath.Join(t.TempDir(), filepath.Base(program))
	if err := os.Link(program, alias); err != nil {
		t.Fatal(err)
	}
	q := selfRegisteredQuestion(t, run.f, run.d, "opencode")
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		return run.d.v3.entries["opencode"].State == "enabled"
	})
	if !identity.SameSubjectProgram(program, alias) {
		t.Fatal("the fixture hardlink must share the exact executable identity")
	}
	if aliasHeld, _, err := holdKeptBox(run.ctx, state, openCodeBoxApplication, alias); aliasHeld != nil || !errors.Is(err, errKeptBoxImage) {
		aliasHeld.Close()
		t.Fatalf("another directory's hardlink was accepted as the kept launch path: %v", err)
	}
	held, proof, err := holdKeptBox(run.ctx, state, openCodeBoxApplication, program)
	if err != nil {
		t.Fatalf("person's exact kept registration refused: %v", err)
	}
	defer held.Close()
	if proof.fileKey != applicationV3HeldKey(held) || len(proof.digest) != 64 {
		t.Fatal("native proof did not hold both the file key and its SHA-256")
	}
	launch := box.JobRoot{Program: program, Keep: proof.record, Revision: proof.revision}
	if err := proof.checkJobRoot(run.ctx, state, held, launch); err != nil {
		t.Fatalf("the actual launch Keep did not authorize its image: %v", err)
	}
	changedRevision, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []box.JobRoot{
		{Program: program},
		{Program: program, Keep: proof.record, Revision: changedRevision},
		{Program: program, Keep: applicationV3Hash([]byte("older registration")), Revision: proof.revision},
	} {
		if err := proof.checkJobRoot(run.ctx, state, held, stale); !errors.Is(err, errKeptBoxImage) {
			t.Fatalf("the current Keep admitted a different or absent launch occurrence: %v", err)
		}
	}
	// The unsigned test runtime trusts no declaration: the box opens as the
	// person chose it, with no widening from the kept image.
	declared, err := proof.holdBoxDeclaration(run.ctx, held)
	if err != nil || declared.app != openCodeBoxApplication || len(declared.widenings) != 0 {
		t.Fatalf("an unsigned runtime's box: %+v %v", declared, err)
	}
	if err := declared.close(); err != nil {
		t.Fatal(err)
	}
	choice, err := appBoxSelection(run.ctx, state, openCodeBoxApplication)
	if err != nil {
		t.Fatal(err)
	}
	effects := 0
	commit := func() error { effects++; return nil }
	if err := proof.withCurrent(run.ctx, state, held, alias, nil, &choice, commit); !errors.Is(err, errKeptBoxImage) || effects != 0 {
		t.Fatalf("alias crossed the box effect boundary: effects %d, error %v", effects, err)
	}
	if err := proof.withCurrent(run.ctx, state, held, program, nil, &choice, commit); err != nil || effects != 1 {
		t.Fatalf("original publication failed the final readback: effects %d, error %v", effects, err)
	}
	if got := run.d.setBox(run.ctx, openCodeBoxApplication, true); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("record the person's own box: %+v", got)
	}
	if err := proof.withCurrent(run.ctx, state, held, program, nil, &choice, commit); err == nil || effects != 1 {
		t.Fatalf("a newer explicit choice allowed the earlier launch: effects %d, error %v", effects, err)
	}
	choice, err = appBoxSelection(run.ctx, state, openCodeBoxApplication)
	if err != nil || choice.source != applications.BoxSourcePerson || !choice.boxed {
		t.Fatalf("the explicit box choice did not read back: %+v %v", choice, err)
	}
	if err := proof.withCurrent(run.ctx, state, held, program, nil, &choice, commit); err != nil || effects != 2 {
		t.Fatalf("the current person box failed the inert commit: effects %d, error %v", effects, err)
	}
	// A box effect runs with the kept program held against renaming, even
	// after the hold shared deletion for an update.
	held.ShareDeletion()
	moveAside := func() error {
		if err := os.Rename(program, program+".aside"); err == nil {
			return errors.New("the kept program moved during the box effect")
		}
		return nil
	}
	if err := proof.withCurrent(run.ctx, state, held, program, nil, &choice, moveAside); err != nil {
		t.Fatalf("the box effect ran without the strict hold: %v", err)
	}
	run.d.mu.RLock()
	recordPath := run.d.v3.filePath(run.d.v3.entries[openCodeBoxApplication].FileRevision)
	run.d.mu.RUnlock()
	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, append(slices.Clone(record), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proof.withCurrent(run.ctx, state, held, program, nil, &choice, commit); !errors.Is(err, errKeptBoxImage) || effects != 2 {
		t.Fatalf("changed publication crossed the commit check: effects %d, error %v", effects, err)
	}
	if err := os.WriteFile(recordPath, record, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(program, filepath.Join(filepath.Dir(program), "first.exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, image, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := holdKeptBox(run.ctx, state, openCodeBoxApplication, program); !errors.Is(err, errKeptBoxImage) {
		t.Fatalf("same path and digest with a different file key admitted: %v", err)
	}
}

func TestOpenCodeRuntimeRejectsOtherBoxOccurrenceAndStaleHelper(t *testing.T) {
	ctx := context.Background()
	caller := boxChatCaller{entry: box.Entry{Subject: "box:opencode/0123456789abcdef"},
		account: "account", session: "windows:7", proc: identity.Process{PID: 81, StartTime: time.Unix(1600, 0)}}
	broker := &boxChatsBroker{boxes: map[string]*boxChatsBox{caller.entry.Subject: {caller: caller}}}
	for _, other := range []boxChatCaller{
		{entry: box.Entry{Subject: "box:opencode/fedcba9876543210"}, account: caller.account, session: caller.session, proc: caller.proc},
		{entry: caller.entry, account: caller.account, session: caller.session, proc: identity.Process{PID: caller.proc.PID, StartTime: caller.proc.StartTime.Add(time.Second)}},
	} {
		call := boxChatsHandler{broker: broker, caller: other, ctx: ctx}
		reply, err := call.CallTool(msg.BoxChatCall{ChatID: "ses_exact", Tool: "oa_messages_wait", Arguments: "{}"})
		if err != nil || reply.Outcome != msg.BoxChatOutcomeForbidden || reply.Message != "box_session" {
			t.Fatalf("wrong box or occurrence entered the session: %+v %v", reply, err)
		}
	}
	m := newBoxChatHelpers(ctx, nil, nil, nil)
	m.app, _ = genericBoxChats(openCodeBoxApplication)
	defer m.Close()
	request := msg.BoxChatCall{ChatID: "ses_exact", Tool: "oa_messages_wait", Arguments: "{}"}
	if got := m.call(ctx, request); got.Message != "helper_ended" || m.started != 0 {
		t.Fatalf("Call without Open: %+v, %d starts", got, m.started)
	}
	h := &boxChatHelper{id: request.ChatID, adapterKey: strings.Repeat("a", 32), ready: make(chan struct{}), done: make(chan struct{})}
	close(h.ready)
	m.chats[request.ChatID] = h
	for _, key := range []string{"", strings.Repeat("b", 32)} {
		request.Helper = key
		if got := m.call(ctx, request); got.Outcome != msg.BoxChatOutcomeForbidden || got.Message != "helper_occurrence" {
			t.Fatalf("missing or stale helper key reached its tool: %+v", got)
		}
	}
	if !h.admitsAdapter(h.adapterKey) {
		t.Fatal("the live helper refused its exact adapter key")
	}
	m.checkOpen = func(context.Context, *boxChatHelper) error { return errMessageChatRetired }
	request.Helper = h.adapterKey
	if got := m.call(ctx, request); got.Message != "retained_chat" || got.Outcome != msg.BoxChatOutcomeForbidden {
		t.Fatalf("the archived chat's still-running helper kept authority: %+v", got)
	}
	if h.admitsAdapter(h.adapterKey) {
		t.Fatal("a withdrawn helper retained its adapter key")
	}
}

func TestOpenCodeSuspendedHelperRejectsRevokedEnrollment(t *testing.T) {
	savedGateway := installedAgentGatewayKey
	installedAgentGatewayKey = func(context.Context) (string, bool, error) { return "", false, nil }
	t.Cleanup(func() { installedAgentGatewayKey = savedGateway })
	options, host := boxedOpenCodeFixtureRuntime(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	program := testProgram(t)
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	agent := keepBoxMessagingAgent(t, ctx, machine, buildBoxMessagingGateway(t), t.TempDir(), openCodeMessagingApplication, "OpenCode")
	openCodeChats, _ := genericBoxChats(openCodeBoxApplication)
	image, state := boxChatEnrollment(ctx, host.directory, openCodeChats)
	if state.Outcome != msg.BoxChatOutcomeAnswered || image.Program == "" {
		t.Fatalf("fixed agent enrollment unavailable: %+v", state)
	}
	service, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		t.Fatal(err)
	}
	apps := applications.NewApplicationsClient(service.Transport().WithContext(ctx))
	cwd := t.TempDir()
	opts := supervision.Options{Executable: program, Dir: cwd, ForceTimeout: 5 * time.Second,
		Args: []string{"-test.run=^TestBoxChatHelperOutputChild$"},
		Env:  append(os.Environ(), "OA_TEST_BOX_CHAT_HELPER_OUTPUT=1")}
	called := false
	record := func(*boxChatHelperJob) (func(), error) {
		called = true
		read, err := apps.ReadAgentEnrollment(agent.name)
		if err != nil || read.Enrollment == nil {
			return nil, fmt.Errorf("read enrollment before revoking: %+v %v", read, err)
		}
		change, err := apps.SetAgentEnrollment(applications.AgentEnrollmentRequest{
			Application: agent.name, ExpectedRevision: read.Enrollment.Revision, Enabled: false,
		})
		if err != nil || change.Outcome != applications.OutcomeApplied {
			return nil, fmt.Errorf("revoke the exact fixture enrollment: %+v %v", change, err)
		}
		return nil, host.directory.checkBoxChatHelperEnrollment(ctx, openCodeMessagingApplication, image)
	}
	h := &boxChatHelper{id: "ses_refused"}
	err = h.launch(ctx, opts, nil, record, func() error {
		return host.directory.checkBoxChatHelperEnrollment(ctx, openCodeMessagingApplication, image)
	})
	if !called || !errors.Is(err, errPresenceCallerRefused) {
		t.Fatalf("the now-revoked suspended helper went past its receipt gate: called=%v err=%v", called, err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "helper-entered")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the revoked helper ran: %v", err)
	}
}

func TestOpenCodeBoxRevocationEndsOwnedWaitAndLeavesReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	program := testProgram(t)
	workspace := t.TempDir()
	h := &boxChatHelper{id: "ses_waiting", ready: make(chan struct{})}
	// The child's own words show why it ended early. launch closes the Stderr
	// it is handed once the child holds its copy, so the child writes to a
	// pipe that is copied here, and this process's standard error stays open.
	childErr, childErrWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { childErr.Close() })
	go io.Copy(os.Stderr, childErr)
	opts := supervision.Options{Executable: program, Dir: workspace, ForceTimeout: 5 * time.Second,
		Args:   []string{"-test.run=^TestOpenCodeRevocationHelperChild$"},
		Env:    append(os.Environ(), "OA_TEST_OPENCODE_REVOKED_WAIT=1"),
		Stderr: childErrWrite}
	if err := h.launch(ctx, opts, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	close(h.ready)
	defer h.close()

	scope := "box:opencode/0123456789abcdef"
	caller := boxChatCaller{entry: box.Entry{Subject: scope}}
	old := &boxChatsBox{caller: caller, messaging: newBoxChatHelpers(ctx, nil, nil, nil)}
	old.messaging.chats[h.id], old.messaging.live = h, 1
	replacement := &boxChatsBox{caller: caller, messaging: newBoxChatHelpers(ctx, nil, nil, nil)}
	defer replacement.close()
	broker := &boxChatsBroker{ctx: ctx, boxes: map[string]*boxChatsBox{scope: old}}

	waiting := make(chan error, 1)
	go func() {
		_, err := h.request(ctx, "tools/call", map[string]any{"name": "oa_messages_wait"})
		waiting <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(workspace, "waiting")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("the owned helper did not receive its wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	broker.checkBoxes(func(candidate *boxChatsBox) bool { return candidate == old })
	if h.ended() || broker.session(caller) != old {
		t.Fatal("the current kept box lost its helper")
	}
	broker.checkBoxes(func(candidate *boxChatsBox) bool {
		// Model replacement of the registry entry after this sweep took its
		// snapshot. The old proof says it was revoked.
		broker.mu.Lock()
		broker.boxes[scope] = replacement
		broker.mu.Unlock()
		return false
	})
	select {
	case err := <-waiting:
		if !errors.Is(err, errBoxChatHelperEnded) {
			t.Fatalf("the revoked helper's wait: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the owned wait survived revocation")
	}
	if !h.ended() || broker.session(caller) != replacement || replacement.messaging.ctx.Err() != nil {
		t.Fatal("the stale sweep affected the replacement occurrence")
	}
}

func TestOpenCodeRevocationHelperChild(t *testing.T) {
	if os.Getenv("OA_TEST_OPENCODE_REVOKED_WAIT") != "1" {
		return
	}
	input := bufio.NewScanner(os.Stdin)
	if !input.Scan() {
		t.Fatal("the helper did not receive initialize")
	}
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","serverInfo":{},"capabilities":{}}}`)
	for input.Scan() {
		if strings.Contains(input.Text(), "oa_messages_wait") {
			if err := os.WriteFile("waiting", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestBoxedOpenCodeHelperAcceptsOneValuePerEnvironmentName(t *testing.T) {
	saved := boxChatHelperFixture
	boxChatHelperFixture = []string{"USERPROFILE=fixture", "localappdata=isolated", "oa_opencode_host_chat_id=unexpected", "OA_OPENCODE_ADAPTER_KEY=unexpected"}
	t.Cleanup(func() { boxChatHelperFixture = saved })

	base := []string{"UserProfile=outside", "LOCALAPPDATA=outside", "OA_OPENCODE_HOST_CHAT_ID=outside", "Path=system", "OTHER=ignored"}
	got := boxChatHelperEnvironment(base, []string{"OA_OPENCODE_HOST_CHAT_ID=verified", "OA_OPENCODE_ADAPTER_KEY=private"})
	want := []string{"OA_OPENCODE_HOST_CHAT_ID=verified", "OA_OPENCODE_ADAPTER_KEY=private", "USERPROFILE=fixture", "localappdata=isolated", "Path=system"}
	if !slices.Equal(got, want) {
		t.Fatalf("helper environment = %q, want %q", got, want)
	}
}

func TestBoxedOpenCodeFirstSendUsesOnlyStructuredPermissionRefusal(t *testing.T) {
	access := []byte(`{"structuredContent":{"outcome":"forbidden","reason":"access:oa-claude-integration"}}`)
	first := boxChatSendAccess(access, "ses_first")
	again := boxChatSendAccess(access, "ses_first")
	other := boxChatSendAccess(access, "ses_other")
	if first == nil || again == nil || other == nil || first.Receiver != "app:oa-claude-integration" ||
		first.IdempotencyKey == "" || first.IdempotencyKey != again.IdempotencyKey || first.IdempotencyKey == other.IdempotencyKey {
		t.Fatalf("first Send permission keys: %+v %+v %+v", first, again, other)
	}
	for _, refusal := range []string{
		`{"content":[{"text":"access:oa-claude-integration"}]}`,
		`{"structuredContent":{"outcome":"forbidden","reason":"reply_only_thread"}}`,
		`{"structuredContent":{"outcome":"unknown","reason":"access:oa-claude-integration"}}`,
		`{"structuredContent":{"outcome":"forbidden","reason":"access:app:other"}}`,
		`{"isError":true,"structuredContent":{"outcome":"forbidden","reason":"access:oa-claude-integration"}}`,
	} {
		if got := boxChatSendAccess([]byte(refusal), "ses_first"); got != nil {
			t.Fatalf("unrelated refusal requested access: %+v", got)
		}
	}
}

// One old ticker period plus 250 ms. The timer-channel witness also tests the
// actual scheduling mechanism, independent of host scheduling delay.
const openCodeEmptyQuietWindow = time.Second + 250*time.Millisecond

func TestOpenCodeBrokerParksUntilLifecycleWork(t *testing.T) {
	fixture, finish := runtimeTestContext(t, t.Context())
	defer finish()
	ctx, cancel := context.WithCancel(fixture)
	broker := &boxChatsBroker{ctx: ctx, boxes: make(map[string]*boxChatsBox),
		receipts: make(map[boxChatOccurrence]*boxChatHelperReceipt), changed: make(chan struct{}, 1)}
	type wait struct {
		due   time.Time
		timer <-chan time.Time
	}
	observed := make(chan wait, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		broker.watch(func(due time.Time, timer <-chan time.Time) {
			select {
			case observed <- wait{due, timer}:
			case <-ctx.Done():
			}
		})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-fixture.Done():
		}
	}()
	next := func() wait {
		t.Helper()
		select {
		case value := <-observed:
			return value
		case <-ctx.Done():
			t.Fatal("the broker did not reach its next wait", ctx.Err())
			return wait{}
		}
	}
	parked := func() {
		t.Helper()
		if value := next(); !value.due.IsZero() || value.timer != nil {
			t.Fatal("an idle broker armed a timer", value.due)
		}
	}
	parked()
	quiet := time.NewTimer(openCodeEmptyQuietWindow)
	defer quiet.Stop()
	select {
	case unexpected := <-observed:
		t.Fatalf("an idle broker re-entered its wait: %+v", unexpected)
	case <-quiet.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// End an otherwise live receipt at a recorded time. The real callback
	// wakes the parked broker and supplies the receipt's existing deadline.
	key := boxChatOccurrence{pid: 81, started: 1}
	receipt := &boxChatHelperReceipt{}
	broker.mu.Lock()
	broker.receipts[key] = receipt
	broker.mu.Unlock()
	due := time.Now().Add(openCodeEmptyQuietWindow)
	broker.endReceipt(key, receipt, due.Add(-boxChatCallBound))
	if value := next(); !value.due.Equal(due) || value.timer == nil {
		t.Fatalf("receipt end did not arm its exact deadline: got=%v want=%v", value.due, due)
	}
	broker.mu.Lock()
	retained := broker.receipts[key] == receipt
	broker.mu.Unlock()
	if !retained {
		t.Fatal("the ended receipt was removed before its denial window elapsed")
	}
	parked()
	broker.mu.Lock()
	removed := broker.receipts[key] == nil
	broker.mu.Unlock()
	if !removed {
		t.Fatal("the elapsed receipt was not retired")
	}

	entry := &boxChatsBox{caller: boxChatCaller{entry: box.Entry{Subject: "fixture"}},
		messaging: newBoxChatHelpers(ctx, nil, nil, nil)}
	if !broker.keepBox(entry) {
		t.Fatal("the broker refused its fixture box")
	}
	if value := next(); value.due.IsZero() || value.timer == nil {
		t.Fatal("box arrival did not wake the broker and schedule its live proof check")
	}
	cancel()
	select {
	case <-done:
	case <-fixture.Done():
		t.Fatal("the broker survived cancellation")
	}
	if broker.session(entry.caller) != nil || !entry.closed {
		t.Fatal("the broker did not close its box on shutdown")
	}
}

// boxCheckFixture is one live box session under a broker whose periodic
// check runs prove and retain.
func boxCheckFixture(t *testing.T, provedAgo time.Duration,
	prove func(context.Context) error, retain func() legacy.ApplicationOutcome) (*boxChatsBroker, boxChatCaller, *boxChatsBox) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	caller := boxChatCaller{entry: box.Entry{Subject: "box:opencode/0123456789abcdef"}}
	entry := &boxChatsBox{caller: caller, messaging: newBoxChatHelpers(ctx, nil, nil, nil)}
	entry.provedAt.Store(time.Now().Add(-provedAgo).UnixNano())
	t.Cleanup(entry.close)
	broker := &boxChatsBroker{ctx: ctx, boxes: map[string]*boxChatsBox{caller.entry.Subject: entry}}
	savedProve, savedRetain := boxCheckProve, boxCheckRetain
	t.Cleanup(func() { boxCheckProve, boxCheckRetain = savedProve, savedRetain })
	boxCheckProve = func(_ *boxChatsBroker, ctx context.Context, _ boxChatCaller, _ *boxChatsBox) (*oasetup.HeldApplicationManifest, keptBox, error) {
		return nil, keptBox{}, prove(ctx)
	}
	boxCheckRetain = func(*boxChatsBroker, context.Context, *boxChatsBox) legacy.ApplicationOutcome { return retain() }
	return broker, caller, entry
}

func waitOut(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

func allowed() legacy.ApplicationOutcome { return legacy.ApplicationOutcomeApplied }

// A periodic box check that runs out of its budget, as on a loaded machine,
// keeps the session; a check that answers the box is no longer kept ends it.
func TestBoxCheckOutOfTimeKeepsTheSession(t *testing.T) {
	refuse := false
	broker, caller, entry := boxCheckFixture(t, 0, func(ctx context.Context) error {
		if refuse {
			return errKeptBoxImage
		}
		return waitOut(ctx)
	}, allowed)
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != entry || entry.messaging.ctx.Err() != nil {
		t.Fatal("a check that ran out of time ended the box session")
	}
	refuse = true
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != nil {
		t.Fatal("a box no longer kept kept its session")
	}
}

// A refusal that arrives after the budget ends the session, and so do checks
// that keep running out of time once no proof has succeeded for
// boxCheckKeepLimit.
func TestBoxCheckLateRefusalAndLongStallEndTheSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ago    time.Duration
		answer error
	}{
		{"late refusal", 0, errKeptBoxImage},
		{"long stall", boxCheckKeepLimit + time.Second, context.DeadlineExceeded},
	} {
		broker, caller, _ := boxCheckFixture(t, tc.ago, func(ctx context.Context) error { <-ctx.Done(); return tc.answer }, allowed)
		broker.checkBoxes(broker.currentBox)
		if broker.session(caller) != nil {
			t.Fatalf("%s: the box session stayed", tc.name)
		}
	}
}

// RIGHTS-R23: the right to keep chats, taken away while a box session is
// live, ends it at the next check; an unavailable decision keeps it; allowed
// again, a new session is kept.
func TestBoxCheckEndsASessionWhoseRetainRightWasRemoved(t *testing.T) {
	outcome := legacy.ApplicationOutcomeApplied
	retain := func() legacy.ApplicationOutcome { return outcome }
	broker, caller, entry := boxCheckFixture(t, 0, func(context.Context) error { return nil }, retain)
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != entry {
		t.Fatal("an allowed box lost its session")
	}
	outcome = legacy.ApplicationOutcomeUnavailable
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != entry {
		t.Fatal("an unavailable decision ended the session")
	}
	// An unavailable decision never counts toward the cap: the box itself
	// was proved, so a session last proved before the cap stays.
	entry.provedAt.Store(time.Now().Add(-boxCheckKeepLimit - time.Second).UnixNano())
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != entry {
		t.Fatal("an unavailable decision counted toward the cap")
	}
	outcome = legacy.ApplicationOutcomeForbidden
	broker.checkBoxes(broker.currentBox)
	if broker.session(caller) != nil || entry.messaging.ctx.Err() == nil {
		t.Fatal("a removed retain right left the session live")
	}
	outcome = legacy.ApplicationOutcomeApplied
	again, againCaller, next := boxCheckFixture(t, 0, func(context.Context) error { return nil }, retain)
	again.checkBoxes(again.currentBox)
	if again.session(againCaller) != next {
		t.Fatal("allowed again, the new session was not kept")
	}
}
