//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// openCodeMessageOrders is what the stand-in sends and expects back.
type openCodeMessageOrders struct {
	ChatID, Body, Answer, QueuedBody string
	AllowFirstSendFile, DenyOpenFile string
}

const (
	boxRetainedChatTitle   = "Closed build A"
	boxRetainedRosterReady = "oc-standin-roster-ready"
	boxRetainedMessageSent = "oc-standin-queued-message-sent"
	// boxAnswerTaken marks that the box's wait loop has ended, with or
	// without Claude's answer; the person's retention rule comes after it.
	boxAnswerTaken = "oc-standin-answer-taken"
)

// boxMessagingSent matches a Send result whose outcome is sent.
var boxMessagingSent = regexp.MustCompile(`"outcome":\s*"sent"`)

// openCodeMessagesSeen is what the stand-in saw on the box-chats@1 leaf.
type openCodeMessagesSeen struct {
	Connect, Bound, Opened, FirstSend, Sent, Answer, DeniedOpen string
	QueuedMessageID                                             string
	// Refused holds the outcome of each helper tool the launcher must not
	// carry for a box.
	Refused map[string]string
}

// openCodeStandInMessages is the plugin's messaging path inside the box: the
// generated BoxChats client over the runtime's pipe, checking the
// runtime's identity. It binds its chat, sends Claude a message and waits
// for Claude's answer.

// boxSessionStartPause spaces the boxed session start attempts. The test's
// ctx ends the attempts.
const boxSessionStartPause = 500 * time.Millisecond

func openCodeStandInMessages(ctx context.Context, seen *openCodeSeen, orders openCodeMessageOrders) {
	fail := func(what string, err error) { seen.Errors = append(seen.Errors, "messages "+what+": "+err.Error()) }
	server := &listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: os.Getenv("OA_OPENCODE_RUNTIME_ACCOUNT")},
		Program: os.Getenv("OA_OPENCODE_RUNTIME_PROGRAM")}
	leaf := msg.NewBoxChatsClient(listen.FrameClient{Endpoint: os.Getenv("OA_BOX_CHATS_ENDPOINT"), Timeout: time.Minute, Server: server})
	opened, err := leaf.Open(orders.ChatID)
	if err != nil || opened.Outcome != msg.BoxChatOutcomeAnswered {
		fail("open", fmt.Errorf("%s %s: %v", opened.Outcome, opened.Message, err))
		return
	}
	chats := []msg.BoxChat{
		{ChatID: orders.ChatID, Title: "Boxed build"},
		{ChatID: orders.ChatID + "-closed-a", Title: boxRetainedChatTitle},
		{ChatID: orders.ChatID + "-closed-b", Title: "Closed build B"},
	}
	if retained, err := leaf.RetainChats(chats, true); err != nil || retained.Outcome != msg.BoxChatsOutcomePage || retained.Retained != 3 || retained.Retired != 0 {
		fail("complete roster", fmt.Errorf("%+v: %v", retained, err))
		return
	}
	if orders.QueuedBody != "" {
		id, err := openCodeRetainedFirstWait(ctx, leaf, chats[1], orders.QueuedBody)
		if err != nil {
			fail("retained first Wait", err)
			return
		}
		seen.Messages.QueuedMessageID = id
	}
	if retained, err := leaf.RetainChats(chats[:1], true); err != nil || retained.Outcome != msg.BoxChatsOutcomePage || retained.Retained != 1 || retained.Retired != 2 {
		fail("retire from roster", fmt.Errorf("%+v: %v", retained, err))
		return
	}
	if opened.Helper == "" {
		fail("open", errors.New("no helper named"))
		return
	}
	call := func(tool string, args any) (msg.BoxChatReply, string) {
		raw, _ := json.Marshal(args)
		reply, err := leaf.CallTool(msg.BoxChatCall{ChatID: orders.ChatID, Helper: opened.Helper, Tool: tool, Arguments: string(raw)})
		if err != nil {
			fail(tool, err)
			return reply, ""
		}
		var result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		//unchecked: a reply that is no tool result carries no text
		json.Unmarshal([]byte(reply.Result), &result)
		var text []string
		for _, part := range result.Content {
			text = append(text, part.Text)
		}
		return reply, strings.Join(text, "\n")
	}
	for i := 0; i < 40 && ctx.Err() == nil; i++ {
		_, text := call("oa_opencode_session_start", map[string]any{"chat_title": "Boxed build"})
		seen.Messages.Bound = text
		if strings.Contains(text, `"observed"`) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	_, seen.Messages.Opened = call("oa_messages_inbox_open", map[string]any{})
	seen.Messages.Refused = map[string]string{}
	for tool, args := range map[string]any{
		"oa_asks_answer":          map[string]any{"id": "any", "option": "allow"},
		"oa_asks_list_answerable": map[string]any{},
		"oa_api_read":             map[string]any{"contract": "abstraction.facade/applications@3", "method": "ReadBox", "arguments": map[string]any{}},
		"oa_applications_open":    map[string]any{"application": "notepad", "verb": "open"},
		"oa_inference_complete":   map[string]any{"prompt": "read this", "image_path": `C:\Windows\win.ini`},
	} {
		reply, _ := call(tool, args)
		seen.Messages.Refused[tool] = reply.Outcome.String()
	}
	send := map[string]any{"receiver": "Claude", "body": orders.Body}
	if orders.AllowFirstSendFile != "" {
		reply, text := call("oa_messages_send", send)
		seen.Messages.FirstSend = reply.Outcome.String() + " " + text
		if reply.Outcome != msg.BoxChatOutcomeAnswered || !strings.Contains(text, `"forbidden"`) {
			fail("first Send", fmt.Errorf("unexpected refusal: %s", seen.Messages.FirstSend))
			return
		}
		if !waitBoxFixtureFile(ctx, orders.AllowFirstSendFile) {
			fail("second Send", fmt.Errorf("no person turn marker arrived"))
			return
		}
		// The person changed the next start to unboxed before releasing this
		// marker. This live box still authorizes retention from its own proof.
		kept, err := leaf.RetainChats(chats[:1], true)
		if err != nil || kept.Outcome != msg.BoxChatsOutcomePage || kept.Retained != 1 || kept.Retired != 0 {
			fail("retention after next-start box change", fmt.Errorf("%+v: %v", kept, err))
			return
		}
	}
	reply, text := call("oa_messages_send", send)
	// A send naming only the program lists its chats; the stand-in names the
	// listed Claude chat, as an agent does.
	if strings.Contains(text, `"chat_required"`) {
		var listed struct {
			StructuredContent struct {
				Choices []struct {
					Context string `json:"context"`
				} `json:"choices"`
			} `json:"structuredContent"`
		}
		//unchecked: a listing without choices leaves the send unnamed and fails below
		json.Unmarshal([]byte(reply.Result), &listed)
		if len(listed.StructuredContent.Choices) == 1 {
			send["context"] = listed.StructuredContent.Choices[0].Context
			reply, text = call("oa_messages_send", send)
		}
	}
	seen.Messages.Sent = reply.Outcome.String() + " " + reply.Message + " " + text
	if !boxMessagingSent.MatchString(text) {
		fail("Send", fmt.Errorf("unexpected result: %s", seen.Messages.Sent))
		return
	}
	for ctx.Err() == nil {
		reply, text := call("oa_messages_wait", map[string]any{"wait_ms": 10000})
		if reply.Outcome != msg.BoxChatOutcomeAnswered {
			seen.Messages.Answer = reply.Outcome.String() + " " + reply.Message
			break
		}
		if strings.Contains(text, orders.Answer) {
			seen.Messages.Answer = orders.Answer
			break
		}
	}
	if err := os.WriteFile(boxAnswerTaken, nil, 0o600); err != nil {
		fail("answer marker", err)
	}
	if _, err := leaf.Close(orders.ChatID); err != nil {
		fail("end", err)
	}
	if orders.DenyOpenFile == "" || seen.Messages.Answer != orders.Answer {
		return
	}
	if !waitBoxFixtureFile(ctx, orders.DenyOpenFile) {
		fail("deny check", fmt.Errorf("no person rule marker arrived"))
		return
	}
	check, err := leaf.Open(orders.ChatID + "-denied")
	if err != nil {
		fail("deny check", err)
		return
	}
	seen.Messages.DeniedOpen = check.Outcome.String() + " " + check.Message
}

func openCodeRetainedFirstWait(ctx context.Context, leaf *msg.BoxChatsClient, chat msg.BoxChat, body string) (string, error) {
	if err := os.WriteFile(boxRetainedRosterReady, nil, 0o600); err != nil {
		return "", err
	}
	if !waitBoxFixtureFile(ctx, boxRetainedMessageSent) {
		return "", fmt.Errorf("no closed-chat send arrived: %w", ctx.Err())
	}
	opened, err := leaf.Open(chat.ChatID)
	if err != nil || opened.Outcome != msg.BoxChatOutcomeAnswered {
		return "", fmt.Errorf("Open: %+v, %v", opened, err)
	}
	if opened.Helper == "" {
		return "", errors.New("Open named no helper")
	}
	call := func(tool string, arguments string) (json.RawMessage, error) {
		reply, err := leaf.CallTool(msg.BoxChatCall{ChatID: chat.ChatID, Helper: opened.Helper, Tool: tool, Arguments: arguments})
		if err != nil || reply.Outcome != msg.BoxChatOutcomeAnswered {
			return nil, fmt.Errorf("%s: %s %s, %v", tool, reply.Outcome, reply.Message, err)
		}
		var result struct {
			IsError bool            `json:"isError"`
			Value   json.RawMessage `json:"structuredContent"`
		}
		if err := json.Unmarshal([]byte(reply.Result), &result); err != nil || result.IsError {
			return nil, fmt.Errorf("%s: %s, %v", tool, reply.Result, err)
		}
		return result.Value, nil
	}
	title, err := json.Marshal(map[string]string{"chat_title": chat.Title})
	if err != nil {
		return "", err
	}
	for i := 0; ; i++ {
		if _, err := call("oa_opencode_session_start", string(title)); err == nil {
			break
		} else if i == 39 || ctx.Err() != nil {
			return "", err
		}
		time.Sleep(boxSessionStartPause)
	}
	inbox, err := call("oa_messages_inbox_open", `{}`)
	if err != nil {
		return "", err
	}
	change, err := msg.DecodeInboxChange(inbox)
	if err != nil || change.Outcome != msg.OutcomeOpened {
		return "", fmt.Errorf("retained inbox Open: %s, %v", inbox, err)
	}
	raw, err := call("oa_messages_wait", `{"wait_ms":0}`)
	if err != nil {
		return "", err
	}
	page, err := msg.DecodePage(raw)
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 1 || page.Messages[0].Body != body {
		return "", fmt.Errorf("first Wait did not deliver the queued body: %s, %v", raw, err)
	}
	ended, err := leaf.Close(chat.ChatID)
	if err != nil || ended.Outcome != msg.BoxChatOutcomeAnswered {
		return "", fmt.Errorf("End: %+v, %v", ended, err)
	}
	return page.Messages[0].Header.MessageID, nil
}

func waitBoxFixtureFile(ctx context.Context, name string) bool {
	for ctx.Err() == nil {
		if _, err := os.Stat(name); err == nil {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// boxMessagingAgent is one agent helper image kept in the test runtime.
type boxMessagingAgent struct{ name, program string }

// keepBoxMessagingAgent registers a helper image under name and keeps it as
// that application's agent, the way the Panel's Connect does: the operator
// registers it and requests Keep, and the person answers Keep.
func keepBoxMessagingAgent(t *testing.T, ctx context.Context, machine *client.Machine, built, dir, name, title string) boxMessagingAgent {
	t.Helper()
	program := filepath.Join(dir, name+".exe")
	raw, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := machine.ResolveApplicationsV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := wire.ApplicationDescriptor{Name: name, Program: identity.CanonicalProgramPath(program), Title: title}
	if change, err := registerAllowingName(t, ctx, machine, name, func() (wire.ApplicationChange, error) { return directory.WithContext(ctx).Register(descriptor) }); err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register %s: %+v %v", name, change, err)
	}
	binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		t.Fatal(err)
	}
	apps := applications.NewApplicationsClient(binding.Transport().WithContext(ctx))
	read, err := apps.ReadAgentEnrollment(name)
	if err != nil || read.Enrollment == nil {
		t.Fatalf("read %s's enrollment: %+v %v", name, read, err)
	}
	if set, err := apps.SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: name, ExpectedRevision: read.Enrollment.Revision, Enabled: true}); err != nil || set.Outcome != applications.OutcomeApplied {
		t.Fatalf("request Keep for %s: %+v %v", name, set, err)
	}
	operator, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; {
		page, err := operator.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			// The enrollment asks the app's one connect question.
			if r.Key == asks.ConnectKey && r.Option == "" {
				if _, err := operator.AnswerQuestionContext(ctx, r.ID, "keep"); err != nil {
					t.Fatal(err)
				}
			}
		}
		read, err = apps.ReadAgentEnrollment(name)
		if err == nil && read.Enrollment != nil && read.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
			return boxMessagingAgent{name: name, program: program}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was not kept: %+v %v", name, read, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// allowMessaging records the person's rule that from may message to.
func allowMessaging(t *testing.T, ctx context.Context, machine *client.Machine, from, to boxMessagingAgent) {
	t.Helper()
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	rule := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: identity.NormalizeSubjectProgram(from.program)},
		Action: ActionApplicationMessage, Resource: "app:" + to.name, Permit: true}
	if edit, err := operator.SetRuleContext(ctx, page.Revision, rule); err != nil || edit.Outcome.String() != "applied" {
		t.Fatalf("allow %s to message %s: %+v %v", from.name, to.name, edit, err)
	}
}

var openCodeHelperFixture compiledFixtureImage

// buildOpenCodeHelperImage is the OpenCode helper's own test binary: under
// OA_PLUGTEST_RUNTIME, plugtest.Main runs plug.Main with OpenCode's
// production Host against an isolated runtime, as the shipped
// oa-opencode-integration runs it against the installed one. module is the
// helper's module folder, which the private workspace holds.
func buildOpenCodeHelperImage(module string) func(string) error {
	return func(path string) error { return buildGatewayTestImage(path, module) }
}

func buildBoxMessagingGateway(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway.test.exe")
	journeyGatewayFixture.write(t, path, buildJourneyGatewayImage)
	return path
}

// TestBoxChatsCarryOpenCodeMessagesClaudeThroughRuntime is the box
// messaging acceptance on the real runtime start, registry and schema, in an
// isolated test home: OpenCode starts in its box; the plugin's path in the
// box, abstraction.facade/box-chats@1, binds its chat on OpenCode's kept
// helper, which the runtime starts outside the box; it sends Claude a
// message, which Claude's chat receives through OA, and it receives Claude's
// answer. The runtime refuses every helper tool outside messaging, and the
// box never learns the helper's path.
func TestBoxChatsCarryOpenCodeMessagesClaudeThroughRuntime(t *testing.T) {
	// The installer script is private input: a published checkout ends here,
	// before the runtime starts.
	privateInput(t, "..", "adopters", "opencode", "official-install.js")
	fixed, err := sandbox.ApplicationProfileName("opencode", "")
	if err != nil {
		t.Fatal(err)
	}
	if fixedSID, err := sandbox.ProfileSID(fixed); err != nil || sandbox.ProfileExists(fixedSID) {
		t.Skip("this account holds a fixed OpenCode profile of an earlier release; the test leaves it to its own launch")
	}
	// The test binary is the unsigned runtime of a developer machine, which
	// trusts OpenCode's kept declaration as a person's Developer Mode
	// installation does.
	developerMachineForTest(t)
	openCodeHelper := filepath.Join(t.TempDir(), "opencode-helper.test.exe")
	openCodeHelperFixture.write(t, openCodeHelper, buildOpenCodeHelperImage(privateInput(t, "..", "adopters", "opencode", "integration")))
	// The test home has no installed OA: no installed shared gateway image
	// is excluded from enrollment (isolatedAgentGatewayExclusion), and the
	// test never reads the person's installation.
	savedGateway := installedAgentGatewayKey
	installedAgentGatewayKey = func(context.Context) (string, bool, error) { return "", false, nil }
	t.Cleanup(func() { installedAgentGatewayKey = savedGateway })
	options, applicationHost := boxedOpenCodeFixtureRuntime(t)
	runtimeProgram := testProgram(t)
	base := t.TempDir()
	plugin, ws, agents, person := filepath.Join(base, "plugin"), filepath.Join(base, "site"),
		filepath.Join(base, "agents"), filepath.Join(base, "person")
	roaming, localData := filepath.Join(person, "AppData", "Roaming"), filepath.Join(person, "AppData", "Local")
	bin := filepath.Join(localData, "Programs", "OpenCode")
	for _, dir := range []string{bin, plugin, ws, agents, roaming, localData} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		filepath.Join(plugin, "package.json"): `{"name":"@openabstractions/opencode","exports":{"./server":"./plugin.js"}}`,
		filepath.Join(plugin, "index.js"):     "provider fixture",
		filepath.Join(plugin, "plugin.js"):    "plugin fixture",
		filepath.Join(base, "opencode.json"):  `{"provider":{"oa":{"npm":"@openabstractions/opencode"}}}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// OpenCode's program lies under the account's local application data,
	// where its box declaration pins it; the runtime is running when it is
	// kept, as when the person installs OpenCode's integration.
	t.Setenv("LOCALAPPDATA", localData)
	program := copyTestBinaryTo(t, bin, "opencode")
	keepDeclaredOpenCodeFixture(t, options, applicationHost, program, "Programs/OpenCode/opencode.exe")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	boxDoor := assertOpenCodeBoxOwnPolicy(t, ctx, machine)
	setBoxAppRule(t, ctx, machine, "opencode", host.QuestionAskAction, host.QuestionAskResource)
	openCode := keepBoxMessagingAgent(t, ctx, machine, openCodeHelper, agents, "oa-opencode-integration", "OpenCode")
	// Claude's helper is the agent gateway serving its chat as the Claude
	// plug's Host does: oa_chat_start binds CLAUDE_CODE_SESSION_ID.
	claudeImage := filepath.Join(t.TempDir(), "claude-gateway.exe")
	if err := os.WriteFile(claudeImage, messagesGatewayImage(t), 0o700); err != nil {
		t.Fatal(err)
	}
	claude := keepBoxMessagingAgent(t, ctx, machine, claudeImage, agents, "oa-claude-integration", "Claude")
	allowMessaging(t, ctx, machine, claude, openCode)

	// Every helper reaches this runtime and keeps its state in the test home.
	fixture := func(state string) []string {
		config, err := json.Marshal(map[string]any{"endpoint": options.endpoint, "runtime_program": runtimeProgram, "args": []string{"--state-dir", state}})
		if err != nil {
			t.Fatal(err)
		}
		return []string{"OA_JOURNEY_GATEWAY=" + string(config), "OA_TEST_PERSON=" + person, "USERPROFILE=" + person, "HOME=" + person,
			"APPDATA=" + roaming, "LOCALAPPDATA=" + localData}
	}
	// The runtime starts OpenCode's helper for the box chat; under the
	// plugtest runtime variable it reaches this runtime.
	plugRuntime, err := json.Marshal(map[string]string{"endpoint": options.endpoint, "runtime_program": runtimeProgram})
	if err != nil {
		t.Fatal(err)
	}
	savedFixture := boxChatHelperFixture
	boxChatHelperFixture = append(fixture(filepath.Join(base, "opencode-helper-state")), plugtest.RuntimeVariable+"="+string(plugRuntime), plugtest.OwnNamesVariable+"=1")
	t.Cleanup(func() { boxChatHelperFixture = savedFixture })

	// Claude's chat: its helper as Claude Code starts it, outside any box.
	claudeState := filepath.Join(base, "claude-helper-state")
	if err := os.MkdirAll(claudeState, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeConfig, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
		ChatServer                            bool
	}{options.endpoint, claudeState, "oa-claude-integration", "box-review", runtimeExpectation(t), true})
	if err != nil {
		t.Fatal(err)
	}
	claudeCmd := childproc.Hidden(exec.Command(claude.program, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1"))
	claudeCmd.Dir = t.TempDir()
	claudeCmd.Env = append(append(os.Environ(), fixture(claudeState)...),
		"OA_RECEIVER_START_GATEWAY_FIXTURE="+string(claudeConfig), "CLAUDE_CODE_SESSION_ID="+newBoxTestUUID(), "CLAUDE_CONFIG_DIR="+t.TempDir())
	var claudeErr bytes.Buffer
	claudeCmd.Stderr = &claudeErr
	claudeSession, err := mcp.NewClient(&mcp.Implementation{Name: "Claude", Version: "box-messaging"}, nil).Connect(ctx, &mcp.CommandTransport{Command: claudeCmd}, nil)
	if err != nil {
		t.Fatalf("Claude's helper: %v\n%s", err, claudeErr.String())
	}
	defer claudeSession.Close()
	claudeCall := func(tool string, args map[string]any) string {
		out, err := claudeSession.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return "error: " + err.Error()
		}
		var text []string
		for _, part := range out.Content {
			if value, ok := part.(*mcp.TextContent); ok {
				text = append(text, value.Text)
			}
		}
		return strings.Join(text, "\n")
	}
	if text := claudeCall("oa_chat_start", map[string]any{"chat_title": "Box review"}); strings.Contains(text, "unavailable") || strings.HasPrefix(text, "error") {
		t.Fatalf("Claude's chat: %s\n%s", text, claudeErr.String())
	}
	opened := ""
	for i := 0; i < 20; i++ {
		opened = claudeCall("oa_messages_inbox_open", map[string]any{})
		if !strings.Contains(strings.ToLower(opened), "unavailable") && !strings.HasPrefix(opened, "error") {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	orders := openCodeOrders{Messages: &openCodeMessageOrders{ChatID: "ses_boxmsg" + newBoxTestUUID()[:8],
		Body: "hello from the box " + newBoxTestUUID()[:6], Answer: "answer from Claude " + newBoxTestUUID()[:6],
		QueuedBody:         "queued for the closed box chat " + newBoxTestUUID()[:6],
		AllowFirstSendFile: "oc-standin-person-send", DenyOpenFile: "oc-standin-deny-open"}}
	raw, err := json.Marshal(orders)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, openCodeStandInOrders), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, diag bytes.Buffer
	guest := openCodeGuestData(t, plugin, filepath.Join(base, "opencode.json"))
	done := make(chan error, 1)
	go func() {
		done <- openCodeBoxOpen(options, runtimeProgram, ws, program, plugin, guest, &stdout, &diag)
	}()
	t.Cleanup(func() {
		b, err := openCodeBoxOf(options.stateDir, ws)
		if err == nil {
			//unchecked: a profile already removed needs nothing
			sandbox.DeleteProfile(b)
		}
	})

	rosterReady := waitBoxFixtureFile(ctx, filepath.Join(ws, boxRetainedRosterReady))
	if !rosterReady {
		child, readErr := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
		t.Fatalf("the boxed chat roster was not published: %s, %v", child, readErr)
	}
	queued := sendToBoxRetainedChat(t, ctx, claudeSession, orders.Messages.QueuedBody)
	if err := os.WriteFile(filepath.Join(ws, boxRetainedMessageSent), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := allowBoxedFirstSend(ctx, machine, openCode, claude); err != nil {
		child, readErr := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
		t.Fatalf("observe the first Send through native Asks: %v\nOpenCode: %s (read: %v)", err, child, readErr)
	}
	if text := claudeCall("oa_messages_wait", map[string]any{"wait_ms": 0}); strings.Contains(text, orders.Messages.Body) {
		t.Fatal("first Send was replayed before another person turn")
	}
	if state, err := boxDoor.SetBox("opencode", false); err != nil || state.Outcome != applications.OutcomeApplied || state.Boxed {
		t.Fatalf("change the next OpenCode start to unboxed: %+v %v", state, err)
	}
	if state, err := boxDoor.ReadBox("opencode"); err != nil || state.Outcome != applications.OutcomePage || state.Boxed {
		t.Fatalf("read unboxed next-start preference: %+v %v", state, err)
	}
	if err := os.WriteFile(filepath.Join(ws, orders.Messages.AllowFirstSendFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Claude's chat receives the box's message through OA and answers it.
	received := ""
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline) && !strings.Contains(received, orders.Messages.Body); {
		select {
		case err := <-done:
			child, readErr := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
			records, _ := os.ReadFile(filepath.Join(options.stateDir, "logging", "records.jsonl"))
			var launch []string
			for line := range strings.SplitSeq(string(records), "\n") {
				if strings.Contains(line, "OpenCode messaging helper launch:") || strings.Contains(line, "journey gateway: refused") {
					launch = append(launch, line)
				}
			}
			t.Fatalf("opencode open ended before Claude received the message: %v\n%s\nClaude: %s\nOpenCode: %s (read: %v)\nRuntime helper diagnostics: %s",
				err, diag.String(), received, child, readErr, strings.Join(launch, "\n"))
		default:
		}
		received = claudeCall("oa_messages_wait", map[string]any{"wait_ms": 5000})
	}
	if !strings.Contains(received, orders.Messages.Body) {
		t.Fatalf("Claude's chat never received the box's message: %s\nlaunch: %s", received, diag.String())
	}
	answer := ""
	reply := map[string]any{"receiver": "OpenCode", "body": orders.Messages.Answer}
	for i := 0; i < 20 && !strings.Contains(answer, `"sent"`); i++ {
		answer = claudeCall("oa_messages_send", reply)
		// A send naming only the program lists its chats; Claude names the
		// listed OpenCode chat.
		var listed struct {
			Choices []struct{ Context string } `json:"choices"`
		}
		if json.Unmarshal([]byte(answer), &listed) == nil && len(listed.Choices) == 1 {
			reply["context"] = listed.Choices[0].Context
			answer = claudeCall("oa_messages_send", reply)
		}
		if !strings.Contains(answer, `"sent"`) {
			time.Sleep(time.Second)
		}
	}
	if !strings.Contains(answer, `"sent"`) {
		t.Fatalf("Claude could not answer OpenCode in its box: %s", answer)
	}

	// The person's retention rule ends the box's chat; it comes once the
	// box's wait has taken Claude's answer.
	if !waitBoxFixtureFile(ctx, filepath.Join(ws, boxAnswerTaken)) {
		child, readErr := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
		t.Fatalf("the box's wait for Claude's answer did not end: %s, %v", child, readErr)
	}
	liveBox, err := box.Locate(filepath.Join(options.stateDir, "boxes"), openCodeBoxApplication, ws)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	retention := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: liveBox.Subject},
		Action: grants.ApplicationMessageRetainAction, Resource: "app:" + openCodeBoxApplication, Permit: false}
	if read, err := operator.ExplainForContext(ctx, retention.Subject, retention.Action, retention.Resource); err != nil || read.Outcome.String() != "not_granted" {
		t.Fatalf("the same subject named outside the proof got a retention default: %+v %v", read, err)
	}
	policy, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := operator.SetRuleContext(ctx, policy.Revision, retention); err != nil || edit.Outcome.String() != "applied" {
		t.Fatalf("deny boxed chat retention: %+v %v", edit, err)
	}
	if err := os.WriteFile(filepath.Join(ws, orders.Messages.DenyOpenFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("opencode open: %v\n%s", err, diag.String())
		}
	case <-ctx.Done():
		t.Fatalf("opencode open did not end\n%s", diag.String())
	}
	data, err := os.ReadFile(filepath.Join(ws, openCodeStandInResult))
	if err != nil {
		t.Fatalf("the stand-in wrote no result: %v\n%s", err, diag.String())
	}
	var seen openCodeSeen
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	t.Logf("the box saw: %+v", seen.Messages)
	if len(seen.Errors) != 0 {
		t.Fatalf("the stand-in: %+v\n%s", seen, diag.String())
	}
	got := seen.Messages
	if got.QueuedMessageID != queued.MessageID {
		t.Fatalf("the retained chat's first Wait delivered %q, want queued message %q", got.QueuedMessageID, queued.MessageID)
	}
	if got.Connect != "" || !strings.Contains(got.Bound, `"observed"`) || !boxMessagingSent.MatchString(got.Sent) || got.Answer != orders.Messages.Answer {
		t.Fatalf("the box's messaging: %+v\nlaunch: %s", got, diag.String())
	}
	if got.DeniedOpen != "forbidden retained_chat" {
		t.Fatalf("the explicit person Deny did not fence the next Open: %q", got.DeniedOpen)
	}
	assertOpenCodeBoxOwnAudit(t, options.endpoint, runtimeProgram)
	for tool, outcome := range got.Refused {
		if outcome != "forbidden" {
			t.Errorf("the runtime carried %s for the box: %s", tool, outcome)
		}
	}
	if strings.Contains(string(data), openCode.program) || strings.Contains(string(data), filepath.Base(openCode.program)) {
		t.Errorf("the box learned the helper's path: %s", data)
	}
}

// These are the native calls the Permissions view reads. The core fixture has
// a kept registration and a configured box before it starts an OpenCode job.
func assertOpenCodeBoxOwnPolicy(t *testing.T, ctx context.Context, machine *client.Machine) *applications.ApplicationsOperatorClient {
	t.Helper()
	rights, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := rights.ListCompiledDefaultsContext(ctx)
	want := rightswire.CompiledDefault{Name: "box-own", Action: grants.ApplicationMessageRetainAction, Resource: "app:opencode"}
	if err != nil || defaults.Outcome != rightswire.PolicyPageOutcomePage || len(defaults.Defaults) != 1 || defaults.Defaults[0] != want {
		t.Fatalf("native compiled defaults: %+v %v", defaults, err)
	}
	binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		t.Fatal(err)
	}
	transport := binding.Transport().WithContext(ctx)
	directory := applications.NewApplicationsClient(transport)
	query := applications.Query{Application: "opencode", Limit: 1}
	page, err := directory.Observe(query)
	if err != nil || page.Outcome != applications.OutcomePage || page.Cursor == "" || len(page.Registrations) != 1 ||
		page.Registrations[0].State != registration.StateEnabled || len(page.Registrations[0].Applications) != 1 ||
		page.Registrations[0].Applications[0].Name != "opencode" || len(page.Registrations[0].Applications[0].Instances) != 0 {
		t.Fatalf("kept OpenCode registration before first launch: %+v %v", page, err)
	}
	door := applications.NewApplicationsOperatorClient(transport)
	if state, err := door.ReadBox("opencode"); err != nil || state.Outcome != applications.OutcomePage || state.Application != "opencode" || !state.Boxed {
		t.Fatalf("OpenCode next-start box preference before first launch: %+v %v", state, err)
	}
	query.Cursor = page.Cursor
	if after, err := directory.Observe(query); err != nil || after.Outcome != applications.OutcomePage || after.Cursor != page.Cursor || len(after.Registrations) != 0 {
		t.Fatalf("OpenCode registration did not recheck at its original cursor: %+v %v", after, err)
	}
	return door
}

func sendToBoxRetainedChat(t *testing.T, ctx context.Context, sender *mcp.ClientSession, body string) *msg.SendResult {
	t.Helper()
	prepared, err := sender.CallTool(ctx, &mcp.CallToolParams{Name: "oa_messages_prepare", Arguments: map[string]any{
		"receiver": "OpenCode", "body": body, "kind": "note", "context_title": boxRetainedChatTitle,
	}})
	if err != nil || prepared.IsError {
		t.Fatalf("prepare the closed chat: %+v, %v", prepared, err)
	}
	raw, err := json.Marshal(prepared.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var target struct {
		Outcome, Context string
		ChatTitle        string          `json:"chat_title"`
		SendArguments    json.RawMessage `json:"send_arguments"`
	}
	if err := json.Unmarshal(raw, &target); err != nil || target.Outcome != "prepared" ||
		target.Context == "" || target.ChatTitle != boxRetainedChatTitle || len(target.SendArguments) == 0 {
		t.Fatalf("prepare did not select the closed chat: %s, %v", raw, err)
	}
	sent, err := sender.CallTool(ctx, &mcp.CallToolParams{Name: "oa_messages_send", Arguments: target.SendArguments})
	if err != nil || sent.IsError {
		t.Fatalf("send to the closed chat: %+v, %v", sent, err)
	}
	raw, err = json.Marshal(sent.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := msg.DecodeSendResult(raw)
	if err != nil || receipt.Outcome != msg.OutcomeSent || !receipt.ReceiverWatching || receipt.Reason != "receiver_closed" ||
		receipt.ChatTitle != boxRetainedChatTitle || receipt.MessageID == "" {
		t.Fatalf("the closed chat did not queue the message: %s, %v", raw, err)
	}
	return receipt
}

// The owner reads back the native typed request before deciding it. Both
// its subject and its captured recipient must be the exact enrolled images.
func allowBoxedFirstSend(ctx context.Context, machine *client.Machine, from, to boxMessagingAgent) error {
	permission, err := machine.ResolveAsksPermissionOperator(ctx, local)
	if err != nil {
		return err
	}
	policy, err := machine.ResolveRightsOperatorV2(ctx, local)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		page, err := permission.ListPermissionsContext(ctx, "", 64)
		if err != nil {
			return err
		}
		for _, row := range page.Records {
			if row.Key != asks.TypedPermissionKey || row.Option != "" {
				continue
			}
			details, err := permission.ReadPermissionDetailsContext(ctx, row.ID)
			if err != nil || details.Effect == nil {
				return fmt.Errorf("read the first Send's ask: %v", err)
			}
			_, targets, valid := grants.AgentMessageLegacyEffect(*details.Effect)
			if !valid || len(targets) != 1 || targets[0].Sender.Name != from.name || targets[0].Receiver.Name != to.name ||
				!identity.SameSubjectProgram(details.Effect.Subject.Program, from.program) ||
				!identity.SameSubjectProgram(targets[0].Receiver.Program, to.program) {
				return fmt.Errorf("first Send presented a different native permission effect")
			}
			decision, err := grants.AnswerPermissionQuestion(ctx, permission, policy, details.Effect.Subject.Account, row.ID, "allow")
			if err != nil || decision.Decision.Outcome != askswire.OperatorDecisionOutcomeAnswered ||
				decision.Edit == nil || decision.Edit.Outcome != rightswire.PolicyEditOutcomeApplied {
				return fmt.Errorf("the person's Allow did not save the native permission: %+v %v", decision, err)
			}
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("no native person-only ask from the first Send: %w", ctx.Err())
}

// The actual listener's Rights decision goes through the runtime's log owner.
func assertOpenCodeBoxOwnAudit(t *testing.T, endpoint, runtimeProgram string) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	args := []string{"--endpoint", endpoint, "--timeout", "10s", "--json", "--source", "oa", "--text", "rights decision"}
	if err := logsCommand(args, &out, &diagnostics); err != nil {
		t.Fatalf("read native Rights audit: %v\n%s", err, diagnostics.String())
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		row, err := logwire.DecodeViewRow([]byte(line))
		if err != nil {
			t.Fatalf("decode native Rights audit: %v", err)
		}
		record := row.Record
		if record.Msg == "rights decision" && record.Attrs["source"] == "box-own" && record.Attrs["outcome"] == "permitted" &&
			record.Attrs["action"] == grants.ApplicationMessageRetainAction && record.Attrs["resource"] == "app:"+openCodeBoxApplication &&
			record.Attrs["policy_revision"] != "" && identity.SameSubjectProgram(row.Program, runtimeProgram) {
			return
		}
	}
	t.Fatalf("the successful native Open produced no attributed box-own Rights audit record\n%s\n%s", out.String(), diagnostics.String())
}

// openCodeBoxOf names the profile of OpenCode's box for a workspace.
func openCodeBoxOf(state, workspace string) (string, error) {
	b, err := box.Locate(filepath.Join(state, "boxes"), "opencode", workspace)
	if err != nil {
		return "", err
	}
	return b.Profile, nil
}

func newBoxTestUUID() string {
	nonce, err := boxLaunchNonce()
	if err != nil {
		panic(err)
	}
	return nonce[0:8] + "-" + nonce[8:12] + "-4" + nonce[13:16] + "-8" + nonce[17:20] + "-" + nonce[20:32]
}

// TestBoxedChatHelpersStayBounded: a box that starts and drops chats never
// holds more helpers than the bound (security review M2, box messaging
// ruling 2026-11-23). A helper still starting is never evicted, the live
// count covers helpers until their close returns, and one launch starts at
// most boxChatStarts helpers.
func TestBoxedChatHelpersStayBounded(t *testing.T) {
	ctx := context.Background()
	m := newBoxChatHelpers(ctx, nil, nil, nil)
	defer m.cancel()
	call := func(id string) msg.BoxChatReply {
		_, reply := m.chat(ctx, id, true)
		return reply
	}
	// Every live helper is still starting: none may be evicted.
	m.mu.Lock()
	for i := 0; i < boxChatHelperLimit; i++ {
		id := fmt.Sprintf("ses_starting%d", i)
		m.chats[id] = &boxChatHelper{id: id, ready: make(chan struct{})}
	}
	m.live = boxChatHelperLimit
	m.mu.Unlock()
	if reply := call("ses_new"); reply.Outcome != msg.BoxChatOutcomeUnavailable || reply.Message != "helper_capacity" {
		t.Fatalf("a new chat beside %d starting helpers: %+v", boxChatHelperLimit, reply)
	}
	// Helpers that were dropped but whose close has not returned still count.
	m.mu.Lock()
	m.chats = map[string]*boxChatHelper{}
	m.mu.Unlock()
	if reply := call("ses_new"); reply.Message != "helper_capacity" {
		t.Fatalf("a new chat while %d helpers are closing: %+v", boxChatHelperLimit, reply)
	}
	// A launch that started its whole allowance starts no more.
	m.mu.Lock()
	m.live, m.started = 0, boxChatStarts
	m.mu.Unlock()
	if reply := call("ses_new"); reply.Message != "helper_capacity" {
		t.Fatalf("a chat past %d starts: %+v", boxChatStarts, reply)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.chats) != 0 || m.live != 0 {
		t.Fatalf("a refused chat left a helper: %d listed, %d live", len(m.chats), m.live)
	}
}
