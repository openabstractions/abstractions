package plugtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// ContractCase names the programs RunContract runs.
type ContractCase struct {
	Runtime string // the openabstractions program
	Plug    string // the built plug program under test, without resources
	// Application and Panel are the plug's two manifests. RunContract
	// stamps them into Plug as ContractDocuments rewrites them.
	Application, Panel []byte
	Env                []string // NAME=value entries for the plug
	// Chats are two chats of the plug's agent program, as the program
	// starts the plug for each. The first sends; the second receives and
	// is closed before its message arrives.
	Chats [2]ContractChat
	// NamePending starts the plug with its name unanswered: RunContract
	// leaves the name question open until a listing has shown it, which
	// refuses the plug's first registration as name_pending, and then
	// allows it. The register stage fails when no name question was asked.
	NamePending bool
	// OpenTurns, when set, names an agent program that starts a turn in an
	// open chat for a message, and adds the stage open_chat_is_turned.
	OpenTurns *OpenTurns
}

// OpenTurns is the agent program's side of the open_chat_is_turned stage.
// The program starts closed. Its stand-in turn reads the woken message with
// the pointer's ticket and replies to it.
type OpenTurns struct {
	// Turns is the number of turns the program was asked to start in the
	// second chat.
	Turns func() int
	// Open opens the program.
	Open func()
	// Idle reports that the program runs no turn now.
	Idle func() bool
}

// ContractChat is one chat of the agent program: the environment the
// program starts the plug with for that chat, and the MCP "_meta" object,
// as JSON, the program puts on each tool call. Either may be empty.
type ContractChat struct {
	Env  []string
	Meta json.RawMessage
}

// pollEvery is how often RunContract reads a state it waits for: a
// three-thousandth of the test's remaining time, or the last read's own
// duration when the test has no deadline.
func pollEvery(t *testing.T, last time.Duration) time.Duration {
	if deadline, ok := t.Deadline(); ok {
		return time.Until(deadline) / 3000
	}
	return last
}

// RunContract starts the OpenAbstractions program at c.Runtime as an
// isolated runtime of its own, registers the plug program at c.Plug, connects
// and enrolls it as the person would, and drives it through the agent
// contract: a chat opens; a message from a second chat reaches it; the closed
// chat is woken; the woken turn reads and replies; Disconnect and removal
// leave nothing registered. c.Env is added to the plug's environment. Each
// stage is a subtest; a stage that fails skips the stages after it.
func RunContract(t *testing.T, c ContractCase) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("not run: on macOS the plug's manifest is a sealed resource of a signed bundle, which plugtest does not build")
	}
	r := &contractRun{t: t, c: c, work: t.TempDir()}
	application, panel, err := ContractDocuments(c.Application, c.Panel)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		// Linux admits a self-registering program only from a folder root
		// alone can change. The plug and its manifest are placed there, as a
		// plug author installs them.
		stage := t.TempDir()
		raw, err := os.ReadFile(c.Plug)
		if err != nil {
			t.Fatal(err)
		}
		staged := filepath.Join(stage, filepath.Base(c.Plug))
		if err := os.WriteFile(staged, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := StampManifests(staged, application, panel); err != nil {
			t.Fatal(err)
		}
		c.Plug = filepath.Join(PlaceTree(t, stage), filepath.Base(c.Plug))
		r.c = c
	} else if err := StampManifests(c.Plug, application, panel); err != nil {
		t.Fatal(err)
	}
	stages := []struct {
		name string
		run  func(*testing.T)
	}{
		{"runtime", r.startRuntime},
		{"register", r.register},
		{"enroll", r.enroll},
		{"chat_opens", r.openChats},
		{"message_reaches_open_chat", r.messageReachesOpenChat},
		{"open_chat_is_turned", r.openChatIsTurned},
		{"closed_chat_is_woken", r.closedChatIsWoken},
		{"remove", r.remove},
	}
	for _, s := range stages {
		began := time.Now()
		t.Logf("%s stage %s begins", began.Format("15:04:05.000"), s.name)
		passed := t.Run(s.name, s.run)
		t.Logf("%s stage %s ends after %s", time.Now().Format("15:04:05.000"), s.name, time.Since(began).Round(time.Millisecond))
		if !passed {
			r.showLogs()
			t.Fatalf("stage %s failed; later stages need it", s.name)
		}
	}
}

type contractRun struct {
	t        *testing.T
	c        ContractCase
	work     string
	endpoint string
	runtime  string
	machine  *facade.Machine
	app      string
	revision string
	chats    [2]*contractChat
	// nameAsked is set once the plug's name question was seen open.
	nameAsked atomic.Bool
}

type contractChat struct {
	session *mcp.ClientSession
	meta    mcp.Meta
	context string
}

func (r *contractRun) log(name string) *os.File {
	f, err := os.Create(filepath.Join(r.work, name))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = f.Close() })
	return f
}

func (r *contractRun) startRuntime(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r.runtime, err = filepath.Abs(r.c.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	cmd, endpoint, err := StartRuntime(r.t.Context(), RuntimeStart{
		Program: r.runtime, Isolated: "plug-" + fmt.Sprint(time.Now().UnixNano()%1e10), StateDir: filepath.Join(r.work, "state"),
		Operator: self, Env: r.runtimeEnv(), Stdout: r.log("runtime.stdout.log"), Stderr: r.log("runtime.stderr.log"),
	})
	if err != nil {
		t.Fatalf("start %s: %v (logs in %s)", r.runtime, err, r.work)
	}
	r.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	r.endpoint = endpoint
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	r.machine = facade.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(r.runtime))})
	r.answerQuestions()
}

// answerQuestions plays the person for the rest of the run: every question
// the runtime asks is answered with the option that gets on with the task,
// as the Panel answers it: the Asks answer, then the rule an Allow writes.
func (r *contractRun) answerQuestions() {
	ctx, stop := context.WithCancel(r.t.Context())
	var wg sync.WaitGroup
	r.t.Cleanup(func() { stop(); wg.Wait() })
	wg.Go(func() {
		var read time.Duration
		answered := map[string]bool{}
		var account string
		var rules grants.RuleOperator
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pollEvery(r.t, read)):
			}
			began := time.Now()
			op, err := r.machine.ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				continue
			}
			page, err := op.ListQuestionsContext(ctx, "", 64)
			read = time.Since(began)
			if err != nil {
				continue
			}
			for _, q := range page.Records {
				if q.Option != "" || answered[q.ID] {
					continue
				}
				if r.c.NamePending && strings.Contains(q.Text, grants.ApplicationReceiveAction) && !r.nameAsked.Load() {
					r.nameAsked.Store(true)
					r.t.Logf("question %s %q: held open for one listing", q.Key, q.About)
					continue
				}
				if rules == nil {
					caller, err := r.machine.ObserveCaller(ctx)
					if err != nil {
						break
					}
					operator, err := r.machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
					if err != nil {
						break
					}
					account, rules = caller.Account, operator
				}
				option := personsChoice(q.Options)
				result, err := grants.AnswerQuestion(ctx, op, rules, account, q.ID, option)
				answered[q.ID] = err == nil
				r.t.Logf("question %s %q: answered %s (%s, %v)", q.Key, q.About, option, result.Decision.Outcome, err)
			}
		}
	})
}

// personsChoice is the answer a person gives to get on with the task.
func personsChoice(options []string) string {
	for _, want := range []string{"keep", "allow", "always", "yes", "once"} {
		for _, o := range options {
			if o == want {
				return o
			}
		}
	}
	if len(options) > 0 {
		return options[0]
	}
	return "allow"
}

// plugCommand is the plug as the agent program starts it for chat.
func (r *contractRun) plugCommand(chat ContractChat, args ...string) *exec.Cmd {
	cmd := exec.Command(r.c.Plug, args...)
	cmd.Dir = r.project()
	cmd.Env = r.plugEnv(chat.Env)
	cmd.Stderr = r.log(fmt.Sprintf("plug-%d.stderr.log", time.Now().UnixNano()))
	return cmd
}

// personEnv is the fixture home every program of the run uses: the plug's
// chats, the runtime and the instances it starts. RuntimeVariable names the
// isolated runtime; endpoint, when set, is its endpoint.
func (r *contractRun) personEnv(endpoint string) []string {
	person := filepath.Join(r.work, "person")
	roaming := filepath.Join(person, "AppData", "Roaming")
	local := filepath.Join(person, "AppData", "Local")
	config := filepath.Join(person, ".config")
	for _, dir := range []string{roaming, local, config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.t.Fatal(err)
		}
	}
	selected, err := json.Marshal(map[string]string{"runtime_program": r.runtime, "endpoint": endpoint})
	if err != nil {
		r.t.Fatal(err)
	}
	return []string{PersonVariable + "=" + person, "USERPROFILE=" + person, "HOME=" + person,
		"APPDATA=" + roaming, "LOCALAPPDATA=" + local, "XDG_CONFIG_HOME=" + config, RuntimeVariable + "=" + string(selected)}
}

// runtimeEnv is the isolated runtime's environment additions: the fixture
// home and c.Env. Instances it starts take its own endpoint.
func (r *contractRun) runtimeEnv() []string {
	return append(r.personEnv(""), r.c.Env...)
}

// plugEnv is this process's environment naming the isolated runtime and the
// fixture home, then c.Env, then extra.
func (r *contractRun) plugEnv(extra []string) []string {
	out := []string{}
	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(strings.ToUpper(v), "=")
		if name == "ABSTRACTION_RUNTIME_ENDPOINT" {
			continue
		}
		out = append(out, v)
	}
	out = append(out, "ABSTRACTION_RUNTIME_ENDPOINT="+r.endpoint)
	out = append(out, r.personEnv(r.endpoint)...)
	out = append(out, r.c.Env...)
	return append(out, extra...)
}

// operator is the operator-only applications service, served on the
// applications@3 binding's endpoint.
func (r *contractRun) operator(ctx context.Context) (*applications.ApplicationsOperatorClient, error) {
	binding, err := r.machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsOperatorClient(binding.Transport().WithContext(ctx)), nil
}

// project is the folder inside the fixture home where the agent program
// starts the plug for both chats.
func (r *contractRun) project() string {
	dir := filepath.Join(r.work, "person", "project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func (r *contractRun) applications(ctx context.Context) (*applications.ApplicationsClient, error) {
	binding, err := r.machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsClient(binding.Transport().WithContext(ctx)), nil
}

// waitFor reads until done answers true or the test's context ends.
func waitFor(t *testing.T, what string, done func(context.Context) (bool, string)) {
	t.Helper()
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		// End the wait before the test binary's own limit, so the stage
		// fails with the state it last read and its cleanups run.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
		defer cancel()
	}
	last := ""
	for {
		began := time.Now()
		ok, state := done(ctx)
		read := time.Since(began)
		if ok {
			return
		}
		if ctx.Err() == nil {
			last = state
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %s", what, last)
		case <-time.After(pollEvery(t, read)):
		}
	}
}

// register is the person's Connect: the runner, as the Panel, records the
// pin of the plug's image; the agent program starts the plug for the first
// chat, the plug registers itself, and the matched pin keeps the
// registration.
func (r *contractRun) register(t *testing.T) {
	plug := identity.CanonicalProgramPath(filepath.Clean(mustAbs(t, r.c.Plug)))
	image, err := os.ReadFile(r.c.Plug)
	if err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(image)
	// A runtime under load answers its first resolutions late; the stage
	// waits for the operator service under the test's own limit.
	var operator *applications.ApplicationsOperatorClient
	waitFor(t, "the runtime's operator service", func(ctx context.Context) (bool, string) {
		var err error
		operator, err = r.operator(t.Context())
		if err != nil {
			return false, err.Error()
		}
		return true, ""
	})
	if change, err := operator.ExpectConnect(applications.ConnectExpectation{Application: ContractName, Program: mustAbs(t, r.c.Plug), SHA256: hex.EncodeToString(pin[:])}); err != nil || change.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("ExpectConnect %s: %+v %v", ContractName, change, err)
	}
	r.chats[0] = r.connect(t, r.c.Chats[0])
	waitFor(t, "the plug's registration", func(ctx context.Context) (bool, string) {
		// A refused registration ends the plug's attempts: the stage fails
		// at the refusal, with the plug's own line.
		if line := r.plugLogLine(plugRegistrationEnds); line != "" {
			t.Fatalf("the plug's registration was refused: %s", line)
		}
		client, err := r.applications(ctx)
		if err != nil {
			return false, err.Error()
		}
		page, err := client.Observe(applications.Query{Limit: 64})
		if err != nil {
			return false, err.Error()
		}
		for _, reg := range page.Registrations {
			if !identity.SamePathName(identity.CanonicalProgramPath(reg.Spec.Program), plug) || len(reg.Spec.Applications) == 0 {
				continue
			}
			r.app, r.revision = reg.Spec.Applications[0].Name, reg.Revision
			return reg.State.String() == "enabled", "state " + reg.State.String() + " " + reg.Reason
		}
		return false, fmt.Sprintf("%s is not among %d registrations (%s)", plug, len(page.Registrations), page.Outcome)
	})
	if r.c.NamePending && !r.nameAsked.Load() {
		t.Fatal("the plug's name was admitted with no question")
	}
}

func mustAbs(t *testing.T, path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// enroll is the person's Connect: the plug's agent connection is kept.
func (r *contractRun) enroll(t *testing.T) {
	ctx := t.Context()
	client, err := r.applications(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.ReadAgentEnrollment(r.app)
	if err != nil || read.Enrollment == nil {
		t.Fatalf("read enrollment %s: %+v %v", r.app, read, err)
	}
	set, err := client.SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: r.app, ExpectedRevision: read.Enrollment.Revision, Enabled: true})
	if err != nil || set.Outcome != applications.OutcomeApplied {
		t.Fatalf("enroll %s: %+v %v", r.app, set, err)
	}
	waitFor(t, "enrollment", func(ctx context.Context) (bool, string) {
		client, err := r.applications(ctx)
		if err != nil {
			return false, err.Error()
		}
		read, err := client.ReadAgentEnrollment(r.app)
		if err != nil || read.Enrollment == nil {
			return false, fmt.Sprint(read, err)
		}
		return read.Enrollment.State == applications.AgentEnrollmentStateEnrolled, read.Enrollment.State.String()
	})
}

// connect starts the plug as chat's MCP server, as the agent program does.
func (r *contractRun) connect(t *testing.T, chat ContractChat) *contractChat {
	cmd := r.plugCommand(chat)
	client := mcp.NewClient(&mcp.Implementation{Name: "plugtest", Version: "contract"}, nil)
	session, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("start %s as a chat's MCP server: %v", r.c.Plug, err)
	}
	r.t.Cleanup(func() { _ = session.Close() })
	c := &contractChat{session: session}
	if len(chat.Meta) > 0 {
		if err := json.Unmarshal(chat.Meta, &c.meta); err != nil {
			t.Fatalf("chat meta %s: %v", chat.Meta, err)
		}
	}
	if _, err := gateway.DiscloseAll(t.Context(), session); err != nil {
		t.Logf("disclose tools: %v", err)
	}
	return c
}

func (c *contractChat) call(ctx context.Context, tool string, args map[string]any) (map[string]any, error) {
	res, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: c.meta})
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw, &out)
	}
	text := []string{}
	for _, part := range res.Content {
		if t, ok := part.(*mcp.TextContent); ok {
			text = append(text, t.Text)
		}
	}
	if len(out) == 0 {
		_ = json.Unmarshal([]byte(strings.Join(text, "\n")), &out)
	}
	if res.IsError {
		return out, fmt.Errorf("%s: %s", tool, strings.Join(text, "\n"))
	}
	return out, nil
}

// openChats opens both chats' mailboxes and reads each chat's own inbox.
// The first chat's plug started before the person's Connect, to register;
// its inbox open was refused, and a refused connection stays refused after
// a later enrollment. The agent program starts the plug again for that chat,
// as it does for every chat once its connection is kept.
func (r *contractRun) openChats(t *testing.T) {
	if err := r.chats[0].session.Close(); err != nil {
		t.Logf("close the first chat's registering plug: %v", err)
	}
	r.chats[0] = r.connect(t, r.c.Chats[0])
	r.chats[1] = r.connect(t, r.c.Chats[1])
	for i, chat := range r.chats {
		out, err := chat.call(t.Context(), gateway.ToolMessagesInboxOpen, map[string]any{})
		if err != nil {
			t.Fatalf("chat %d %s: %v", i, gateway.ToolMessagesInboxOpen, err)
		}
		if out["outcome"] != "opened" {
			t.Fatalf("chat %d %s: %v", i, gateway.ToolMessagesInboxOpen, out)
		}
		list, err := chat.call(t.Context(), gateway.ToolMessagesInboxesList, map[string]any{})
		if err != nil {
			t.Fatalf("chat %d %s: %v", i, gateway.ToolMessagesInboxesList, err)
		}
		inboxes, _ := list["inboxes"].([]any)
		for _, inbox := range inboxes {
			if m, _ := inbox.(map[string]any); m["mine"] == true {
				chat.context, _ = m["context"].(string)
			}
		}
		if chat.context == "" {
			t.Fatalf("chat %d opened no mailbox: %v", i, out)
		}
	}
}

// send sends body from the first chat to the second and returns the
// send's outcome.
func (r *contractRun) send(t *testing.T, body string) map[string]any {
	out, err := r.chats[0].call(t.Context(), gateway.ToolMessagesSend, map[string]any{"receiver": "app:" + r.app, "context": r.chats[1].context, "body": body})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	return out
}

// mustSend sends body to the open second chat and ends the stage at once
// unless the send answered sent.
func (r *contractRun) mustSend(t *testing.T, body string) {
	t.Helper()
	out := r.send(t, body)
	t.Logf("send: %v", out)
	if out["outcome"] != "sent" {
		t.Fatalf("a send to the open chat answered %v, want sent", out)
	}
}

// messageReachesOpenChat: the second chat reads a message the first sent.
func (r *contractRun) messageReachesOpenChat(t *testing.T) {
	body := "contract message " + fmt.Sprint(time.Now().UnixNano())
	r.mustSend(t, body)
	waitFor(t, "the message in the open chat", func(ctx context.Context) (bool, string) {
		out, err := r.chats[1].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(out)
		return strings.Contains(string(raw), body), string(raw)
	})
}

// openChatIsTurned: with the program closed, a message to the idle open
// chat starts no turn and the plug logs one line why. With the program
// open, two messages sent together start one turn, whose reply reaches the
// first chat. A case without OpenTurns skips the stage.
func (r *contractRun) openChatIsTurned(t *testing.T) {
	o := r.c.OpenTurns
	if o == nil {
		t.Skip("the agent program starts no turns in open chats")
	}
	before := o.Turns()
	r.mustSend(t, "contract unstarted "+fmt.Sprint(time.Now().UnixNano()))
	waitFor(t, "the plug's line for a wake that did not start", func(context.Context) (bool, string) {
		return r.plugLogs(openWakeNotStarted) > 0, "no line"
	})
	if n := o.Turns() - before; n != 0 {
		t.Fatalf("the closed program was asked for %d turns", n)
	}
	o.Open()
	r.mustSend(t, "contract turn a "+fmt.Sprint(time.Now().UnixNano()))
	r.mustSend(t, "contract turn b "+fmt.Sprint(time.Now().UnixNano()))
	waitFor(t, "the open chat's turn reply", func(ctx context.Context) (bool, string) {
		out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(out)
		return strings.Contains(string(raw), "reply"), string(raw)
	})
	waitFor(t, "the program's turn to end", func(context.Context) (bool, string) {
		return o.Idle(), "a turn runs"
	})
	if n := o.Turns() - before; n != 1 {
		t.Fatalf("two messages sent together started %d turns, want 1", n)
	}
}

// openWakeNotStarted begins the plug's log line for an open chat's wake
// that started no turn.
const openWakeNotStarted = "agent plug: open chat wake did not start"

// plugRegistrationEnds is the plug's line for a registration the runtime
// refused (plug.Run).
const plugRegistrationEnds = "agent plug registration ends"

// plugLogLine is the first plug log line that contains text, or "".
func (r *contractRun) plugLogLine(text string) string {
	names, _ := filepath.Glob(filepath.Join(r.work, "plug-*.stderr.log"))
	for _, name := range names {
		raw, err := readShared(name)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, text) {
				return strings.TrimSpace(line)
			}
		}
	}
	return ""
}

// plugLogs counts the plug log lines that contain text.
func (r *contractRun) plugLogs(text string) int {
	names, _ := filepath.Glob(filepath.Join(r.work, "plug-*.stderr.log"))
	n := 0
	for _, name := range names {
		raw, err := readShared(name)
		if err == nil {
			n += strings.Count(string(raw), text)
		}
	}
	return n
}

// closedChatAnswer reports whether a send to a chat with no live connection
// was kept for it: sent, with the reason naming why the chat is not live.
func closedChatAnswer(result map[string]any) bool {
	outcome, _ := result["outcome"].(string)
	reason, _ := result["reason"].(string)
	switch reason {
	case "receiver_lapsed", "receiver_withdrawn", "receiver_not_connected":
		return outcome == "sent"
	}
	return outcome == "receiver_closed"
}

// closedChatIsWoken: the second chat ends, and a message to it is sent and
// waits, the answer naming the chat as not live. The person then allows full tool use when the
// plug messages itself, as the Panel's switch does; the next message wakes
// the closed chat, and the woken turn reads and replies to the first chat.
func (r *contractRun) closedChatIsWoken(t *testing.T) {
	if err := r.chats[1].session.Close(); err != nil {
		t.Logf("close the second chat: %v", err)
	}
	waiting := r.send(t, "contract waiting "+fmt.Sprint(time.Now().UnixNano()))
	t.Logf("send to the closed chat: %v", waiting)
	if !closedChatAnswer(waiting) {
		t.Fatalf("a message to the closed chat without the person's rule answered %v, want it sent with the receiver not live", waiting)
	}
	r.allowFullTools(t)
	body := "contract wake " + fmt.Sprint(time.Now().UnixNano())
	sent := r.send(t, body)
	t.Logf("send after the rule: %v", sent)
	if outcome, _ := sent["outcome"].(string); outcome == "receiver_closed" {
		t.Fatalf("the closed chat was not woken: the send answered receiver_closed (%v)", sent)
	}
	waitFor(t, "the woken turn's reply", func(ctx context.Context) (bool, string) {
		out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(out)
		return strings.Contains(string(raw), "reply"), string(raw)
	})
}

// allowFullTools sets the person's rule application.message_full_tools on
// the plug's own app for the plug's program, as the Panel's switch does.
func (r *contractRun) allowFullTools(t *testing.T) {
	ctx := t.Context()
	caller, err := r.machine.ObserveCaller(ctx)
	if err != nil || caller.Account == "" {
		t.Fatalf("observe the operator's account: %+v %v", caller, err)
	}
	operator, err := r.machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	subject := rightsclient.Subject{Account: caller.Account, Program: mustAbs(t, r.c.Plug)}
	edit, err := operator.SetRuleContext(ctx, page.Revision, rightsclient.PolicyRule{Subject: subject, Action: grants.ApplicationMessageFullToolsAction, Resource: "app:" + r.app, Permit: true})
	if err != nil {
		t.Fatalf("set %s: %+v %v", grants.ApplicationMessageFullToolsAction, edit, err)
	}
	t.Logf("set %s for %s: %+v", grants.ApplicationMessageFullToolsAction, r.app, edit)
}

// remove is the person's Disconnect and removal: nothing stays registered.
func (r *contractRun) remove(t *testing.T) {
	ctx := t.Context()
	client, err := r.applications(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change, err := client.Remove(applications.ChangeRequest{Application: r.app, ExpectedRevision: r.revision})
	if err != nil || change.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove %s: %+v %v", r.app, change, err)
	}
	waitFor(t, "removal", func(ctx context.Context) (bool, string) {
		client, err := r.applications(ctx)
		if err != nil {
			return false, err.Error()
		}
		page, err := client.Observe(applications.Query{Application: r.app, Limit: 1})
		if err != nil {
			return false, err.Error()
		}
		return len(page.Registrations) == 0, fmt.Sprint(len(page.Registrations), " registrations")
	})
}

// showLogs logs the end of each log file the run wrote, and the message
// and wake lines of each record file.
func (r *contractRun) showLogs() {
	// The runtime's log folder outlives the failed test.
	if kept, err := r.keptLogFolder(); err == nil {
		r.keepLogs(kept)
	} else {
		r.t.Logf("runtime log folder not kept: %v", err)
	}
	var logs []string
	_ = filepath.WalkDir(r.work, func(name string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(name, ".log") || strings.HasSuffix(name, ".jsonl")) {
			logs = append(logs, name)
		}
		return nil
	})
	for _, name := range logs {
		raw, err := os.ReadFile(name)
		if err != nil || len(raw) == 0 {
			continue
		}
		if strings.HasSuffix(name, ".jsonl") {
			var kept []string
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.Contains(line, "messages: ") || strings.Contains(line, "wake") || strings.Contains(line, "applications: ") || strings.Contains(line, "agent enrollment") || strings.Contains(line, "presence: ") {
					kept = append(kept, line)
				}
			}
			raw = []byte(strings.Join(kept, "\n"))
			if len(raw) == 0 {
				continue
			}
		}
		if len(raw) > 12000 {
			raw = raw[len(raw)-12000:]
		}
		r.t.Logf("%s:\n%s", filepath.Base(name), raw)
	}
}

// keepLogs copies the runtime's log files to dir, skipping files it cannot
// read, such as a writer's lock.
func (r *contractRun) keepLogs(dir string) {
	from := filepath.Join(r.work, "state", "logging")
	kept := 0
	_ = fs.WalkDir(os.DirFS(from), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := filepath.Join(from, filepath.FromSlash(rel))
		raw, err := readShared(name)
		if err != nil {
			r.t.Logf("runtime log %s not kept: %v", name, err)
			return nil
		}
		to := filepath.Join(dir, filepath.FromSlash(rel))
		if os.MkdirAll(filepath.Dir(to), 0o700) == nil && os.WriteFile(to, raw, 0o600) == nil {
			kept++
		}
		return nil
	})
	r.t.Logf("runtime log folder kept at %s: %d files", dir, kept)
}

// keptLogFolder is a new folder for the runtime's logs: under
// OA_CONTRACT_LOGS when it is set, otherwise under the checkout's
// .forks/evidence/logs, which test runs keep.
func (r *contractRun) keptLogFolder() (string, error) {
	name := "contract-" + strings.NewReplacer("/", "-", "\\", "-").Replace(r.t.Name()) + "-" + time.Now().Format("20060102-150405") + "-"
	if parent := os.Getenv("OA_CONTRACT_LOGS"); parent != "" {
		return os.MkdirTemp(parent, name)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if filepath.Base(dir) == ".forks" {
			break
		}
		if info, err := os.Stat(filepath.Join(dir, ".forks")); err == nil && info.IsDir() {
			dir = filepath.Join(dir, ".forks")
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no .forks folder above the test")
		}
		dir = parent
	}
	logs := filepath.Join(dir, "evidence", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(logs, name)
}
