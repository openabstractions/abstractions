package plugtest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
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
	// NextPlug, when set, is the plug's next release, built like Plug. The
	// stage open_chat_moves_to_next_release places it at Plug's path while
	// both chats are open; without it that stage places a copy of Plug.
	NextPlug string
	// NextPlugAdmitted reports that the runtime admits NextPlug at Plug's
	// path as it is, as it admits a release in a Setup's folder. Without
	// it the stage first proves the refusal keeps the chat, then records
	// the build's pin as the person's Connect does.
	NextPlugAdmitted bool
	// NextPlugAllowed has the person answer Allow to the question about
	// a NextPlug the runtime does not admit. Without it the question
	// stays open and the person presses Connect on the app's page.
	NextPlugAllowed bool
	// HeldTurn, when set, names an agent program whose woken turn waits
	// until the test lets it go, and adds the stage
	// woken_turn_holds_its_chat.
	HeldTurn *HeldTurn
	// FormerStart, when set, names the start tool an earlier release's host
	// piece calls and adds the stage former_start_is_served.
	FormerStart *FormerStart
	// AgentPrograms is the folder of the stand-in agent programs the plug
	// starts turns from; empty is the folder of Plug. Where the Panel
	// manifest's agent_host names a signer, the run, built with the tag
	// oa_identitytest, has the plug count that signer as the publisher of
	// the programs in this folder.
	AgentPrograms string
	// Records, when set, is the agent program's own record of its chats,
	// and adds the stage title_follows_the_record.
	Records *ChatRecords
}

// ChatRecords is the agent program's side of the title_follows_the_record
// stage.
type ChatRecords struct {
	// Retitle makes the program record title as the title of the chat
	// c.Chats[chat] names.
	Retitle func(chat int, title string)
}

// FormerStart is a call an earlier release's host piece makes when a chat
// starts: its start tool, oa_<declaration name>_session_start, with
// Arguments, answered with outcome Outcome. The run calls it under the
// contract's declaration name.
type FormerStart struct {
	Arguments map[string]any
	Outcome   string
}

// UnansweredMarker in a message's body asks the stand-in agent turn to read
// the message and leave it unanswered.
const UnansweredMarker = "leave this unanswered"

// HeldTurn is the agent program's side of the woken_turn_holds_its_chat
// stage. While a turn is held, the program reports itself running.
type HeldTurn struct {
	// Hold makes the next woken turn wait once it has started.
	Hold func()
	// Release lets the held turn go on.
	Release func()
	// Running reports a held turn that has started and not ended.
	Running func() bool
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
	work := t.TempDir()
	env, err := heldStartEnv(c, work)
	if err != nil {
		t.Fatal(err)
	}
	c.Env = append(append([]string(nil), c.Env...), env...)
	r := &contractRun{t: t, c: c, work: work, checksPublisher: len(env) > 0}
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
		c.Plug = filepath.Join(trustedpathtest.PlaceTree(t, stage), filepath.Base(c.Plug))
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
		{"title_follows_the_record", r.titleFollowsTheRecord},
		{"open_chat_moves_to_next_release", r.openChatMovesToNextRelease},
		{"open_chat_is_turned", r.openChatIsTurned},
		{"closed_chat_is_woken", r.closedChatIsWoken},
		{"woken_turn_holds_its_chat", r.wokenTurnHoldsItsChat},
		{"held_start_checks_the_publisher", r.heldStartChecksThePublisher},
		{"remove", r.remove},
	}
	if c.FormerStart != nil {
		stages = append(stages[:4:4], append([]struct {
			name string
			run  func(*testing.T)
		}{{"former_start_is_served", r.formerStartIsServed}}, stages[4:]...)...)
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
	r.waitStartedTurns()
	r.showLogs()
}

// waitStartedTurns ends, by PID, every process the runtime started that
// still runs: a woken turn outlives its runtime on purpose, and the test
// owns its stand-ins. Each is named, and one that does not end is a fault.
func (r *contractRun) waitStartedTurns() {
	names, _ := filepath.Glob(filepath.Join(r.work, "started-*.stderr.log"))
	until := time.Now().Add(pollEvery(r.t, 0) * 20)
	// The stand-in agent turns a woken helper started come first, then the
	// helpers themselves.
	type started struct {
		pid  int
		name string
	}
	var all []started
	for _, name := range names {
		raw, _ := readShared(name)
		for _, line := range strings.Split(string(raw), "\n") {
			if _, after, ok := strings.Cut(line, "agent plug turn started "); ok {
				if _, digits, ok := strings.Cut(after, " pid="); ok {
					var pid int
					if _, err := fmt.Sscanf(digits, "%d", &pid); err == nil && pid > 0 {
						all = append(all, started{pid, "turn of " + filepath.Base(name)})
					}
				}
			}
		}
	}
	for _, name := range names {
		var pid int
		if _, err := fmt.Sscanf(filepath.Base(name), "started-%d.stderr.log", &pid); err == nil && pid > 0 {
			all = append(all, started{pid, filepath.Base(name)})
		}
	}
	for _, s := range all {
		pid, name := s.pid, s.name
		// The run's programs lie in the test's own temporary folder.
		owned, running, ended := endOwnedProcess(pid, filepath.Dir(r.work), time.Until(until))
		if owned && running {
			r.t.Logf("ended pid %d (%s), still running at the end of the run", pid, name)
		}
		if owned && !ended {
			r.t.Errorf("pid %d (%s) did not end", pid, name)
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
	// checksPublisher is set when the plug counts the stand-ins as the
	// declared signer's programs; publisherFile then changes their publisher.
	checksPublisher bool
	// nameAsked is set once the plug's name question was seen open.
	nameAsked atomic.Bool
	// holdReview keeps the questions about a new program at the plug's
	// place unanswered: the person uses the app page's Connect instead.
	holdReview atomic.Bool
	// openMu guards open, the questions the last listing showed
	// unanswered, by ID.
	openMu sync.Mutex
	open   map[string]string
	// questions counts the questions the run answered for the person.
	questions atomic.Int64
	// answeredMu guards answered, the key and text of each question the
	// run answered, in order.
	answeredMu sync.Mutex
	answered   []string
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
	r.openMu.Lock()
	r.open = map[string]string{}
	r.openMu.Unlock()
	r.t.Cleanup(func() {
		stop()
		wg.Wait()
		r.openMu.Lock()
		defer r.openMu.Unlock()
		for id, about := range r.open {
			r.t.Logf("question %s left open at the end of the run: %s", id, about)
		}
	})
	wg.Go(func() {
		var read time.Duration
		answered := map[string]bool{}
		// failure is the last reason a listing gave no questions; each new
		// reason is written once.
		failure := ""
		fail := func(reason string) {
			if reason != failure && ctx.Err() == nil {
				r.t.Logf("questions: the listing failed: %s", reason)
			}
			failure = reason
		}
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
				fail("resolve: " + err.Error())
				continue
			}
			var records []asksapi.RecordMetadata
			cursor, listed := "", true
			for {
				page, err := op.ListQuestionsContext(ctx, cursor, 64)
				if err != nil || page.Outcome != asksapi.OperatorPageOutcomePage {
					fail(fmt.Sprint(page.Outcome, " ", err))
					listed = false
					break
				}
				records = append(records, page.Records...)
				if page.Complete || page.Next == "" {
					break
				}
				cursor = page.Next
			}
			read = time.Since(began)
			if !listed {
				continue
			}
			failure = ""
			waiting := map[string]string{}
			for _, q := range records {
				if q.Option == "" {
					waiting[q.ID] = q.Key + " " + strconv.Quote(q.Text)
				}
			}
			r.openMu.Lock()
			r.open = waiting
			r.openMu.Unlock()
			for _, q := range records {
				if q.Option != "" || answered[q.ID] {
					continue
				}
				if r.holdReview.Load() && (q.Key == "registry.program.review" || q.Key == "application.agent_enrollment") {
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
				r.answeredMu.Lock()
				r.answered = append(r.answered, q.Key+" "+q.Text)
				r.answeredMu.Unlock()
				r.questions.Add(1)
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
	cmd.Env = r.plugEnv(append([]string{logsVariable + "="}, chat.Env...))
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
		"APPDATA=" + roaming, "LOCALAPPDATA=" + local, "XDG_CONFIG_HOME=" + config, RuntimeVariable + "=" + string(selected),
		logsVariable + "=" + r.work}
}

// runtimeEnv is the isolated runtime's environment additions: the fixture
// home and c.Env. Instances it starts take its own endpoint.
func (r *contractRun) runtimeEnv() []string {
	return append(r.personEnv(""), r.c.Env...)
}

// plugEnv is this process's environment naming the isolated runtime and the
// fixture home, then c.Env, then extra.
func (r *contractRun) plugEnv(extra []string) []string {
	out := append(environWithoutEndpoint(), "ABSTRACTION_RUNTIME_ENDPOINT="+r.endpoint)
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
		t.Fatalf("start %s as a chat's MCP server: %v%s", r.c.Plug, err, firstLineOf(cmd.Stderr))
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
	// A message that arrives after a turn read its messages starts the next
	// turn. On a busy machine the second message can be that late, and the
	// pair is sent again.
	for pair := 1; ; pair++ {
		before = o.Turns()
		body := fmt.Sprintf("contract turn %d %d", pair, time.Now().UnixNano())
		r.mustSend(t, body+" a")
		r.mustSend(t, body+" b")
		waitFor(t, "the open chat's turn reply", func(ctx context.Context) (bool, string) {
			out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
			if err != nil {
				return false, err.Error()
			}
			raw, _ := json.Marshal(out)
			return strings.Contains(string(raw), "reply"), string(raw)
		})
		waitFor(t, "the program's turn to end", func(context.Context) (bool, string) {
			return o.Turns() > before && o.Idle(), "a turn runs"
		})
		n := o.Turns() - before
		if n == 1 {
			return
		}
		if n != 2 || pair == 3 {
			t.Fatalf("pair %d of two messages sent together started %d turns, want 1", pair, n)
		}
		t.Logf("pair %d started 2 turns", pair)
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
	if reason := helperStartMissing(); reason != "" {
		t.Skip(reason)
	}
	if err := r.chats[1].session.Close(); err != nil {
		t.Logf("close the second chat: %v", err)
	}
	before := r.turnLogs()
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
	// A closed chat has at most one woken turn, which reads every waiting
	// message. A turn queued before the chat closed may read them instead.
	if turns := r.turnLogs() - before; turns > 1 {
		t.Errorf("the closed chat had %d woken turns, want at most one", turns)
	}
}

// wokenTurnHoldsItsChat: message A wakes the closed chat, and its turn is
// held before it reads. Message B arrives meanwhile and starts no second
// turn; the runtime logs that B waits. The held turn then reads A and B on
// its page and answers A alone. The held turn ends well, so its page counts
// as read at its end: B's sender gets its delivery report although the turn
// never waited again, and B starts no turn of its own. This stage is
// TestIntegrationWakeEndReadsThePage.
func (r *contractRun) wokenTurnHoldsItsChat(t *testing.T) {
	if reason := helperStartMissing(); reason != "" {
		t.Skip(reason)
	}
	held := r.c.HeldTurn
	if held == nil {
		t.Skip("the agent program cannot hold a turn")
	}
	{
		before := r.turnLogs()
		held.Hold()
		r.mustSend(t, "contract held A "+fmt.Sprint(time.Now().UnixNano()))
		waitFor(t, "the held turn's start", func(context.Context) (bool, string) {
			return held.Running(), fmt.Sprintf("%d turns", r.turnLogs()-before)
		})
		// B asks for its delivery report and stays unanswered: only the end
		// of the held turn that read it, with success, acknowledges it.
		out, err := r.chats[0].call(t.Context(), gateway.ToolMessagesSend, map[string]any{"receiver": "app:" + r.app, "context": r.chats[1].context, "body": "contract held B " + UnansweredMarker + " " + fmt.Sprint(time.Now().UnixNano()), "notify_delivered": true})
		if err != nil || out["outcome"] != "sent" {
			t.Fatalf("send B: %v %v", out, err)
		}
		// B is accepted and waits: a read of the sender's inbox while A's
		// turn is held shows no delivery report for B.
		if out, err := r.chats[0].call(t.Context(), gateway.ToolMessagesWait, map[string]any{"wait_ms": 0}); err != nil {
			t.Fatalf("read while A's turn is held: %v", err)
		} else if raw, _ := json.Marshal(out); strings.Contains(string(raw), "OA delivered your message") {
			t.Fatalf("B was delivered while A's turn was held: %s", raw)
		}
		if turns := r.turnLogs() - before; turns != 1 {
			t.Fatalf("%d turns while the held turn ran, want one", turns)
		}
		held.Release()
		want := 1
		replies, delivered := 0, 0
		waitFor(t, "the reply to A and B's delivery", func(ctx context.Context) (bool, string) {
			out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
			if err != nil {
				return false, err.Error()
			}
			raw, _ := json.Marshal(out)
			replies += strings.Count(string(raw), "reply from the woken turn")
			delivered += strings.Count(string(raw), "OA delivered your message")
			return replies >= 1 && delivered > 0 && !held.Running(), fmt.Sprintf("%d replies, %d delivery reports, %d turns", replies, delivered, r.turnLogs()-before)
		})
		// The end of the held turn's connection decides B at once; a turn
		// it started would log before B's wait is logged as decided.
		waitFor(t, "B decided after the held turn", func(context.Context) (bool, string) {
			return r.helperLogs("agent plug turn ended") >= r.helperLogs("agent plug turn started"), "a turn runs"
		})
		if turns := r.turnLogs() - before; turns != want {
			t.Fatalf("%d turns, want %d", turns, want)
		}
		// B reached the chat once: one delivery report. B starts no turn of
		// its own after A, because A's turn read B on its page and its end
		// counted that page as read; turns stays one.
		if delivered != 1 {
			t.Fatalf("%d delivery reports for B, want one", delivered)
		}
	}
}

// helperLogs counts the lines containing text in the stderr of the plugs
// and of the processes the runtime started.
func (r *contractRun) helperLogs(text string) int {
	started, _ := filepath.Glob(filepath.Join(r.work, "started-*.stderr.log"))
	plugs, _ := filepath.Glob(filepath.Join(r.work, "plug-*.stderr.log"))
	n := 0
	for _, name := range append(started, plugs...) {
		if raw, err := readShared(name); err == nil {
			n += strings.Count(string(raw), text)
		}
	}
	return n
}

// turnLogs counts the turns the plugs have run or handed over so far.
func (r *contractRun) turnLogs() int {
	return r.helperLogs("agent plug turn started") + r.helperLogs("agent plug turn queued")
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
	// The Panel removes the registration it shows: a plug's next release
	// registers its own file. A plug that registers again between the read
	// and the Remove answers conflict, and the maker's Remove reads again.
	for {
		if page, err := client.Observe(applications.Query{Application: r.app, Limit: 1}); err == nil && len(page.Registrations) == 1 {
			r.revision = page.Registrations[0].Revision
		}
		change, err := client.Remove(applications.ChangeRequest{Application: r.app, ExpectedRevision: r.revision})
		if err == nil && change.Outcome == applications.OutcomeConflict && ctx.Err() == nil {
			continue
		}
		if err != nil || change.Outcome != applications.OutcomeApplied {
			t.Fatalf("remove %s: %+v %v", r.app, change, err)
		}
		break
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
		if err == nil && !d.IsDir() && (strings.HasSuffix(name, ".log") || strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.gz")) {
			logs = append(logs, name)
		}
		return nil
	})
	for _, name := range logs {
		raw, err := readShared(name)
		if err != nil {
			r.t.Logf("%s not read: %v", filepath.Base(name), err)
			continue
		}
		// The runtime's earlier records lie compressed in its history folder.
		if strings.HasSuffix(name, ".gz") {
			if raw, err = gunzip(raw); err != nil {
				r.t.Logf("%s not read: %v", filepath.Base(name), err)
				continue
			}
		}
		if len(raw) == 0 {
			continue
		}
		if strings.Contains(name, ".jsonl") {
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

// gunzip is the uncompressed content of raw.
func gunzip(raw []byte) ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	return io.ReadAll(z)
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
	// The output of every process the runtime started is kept beside them.
	started, _ := filepath.Glob(filepath.Join(r.work, "started-*.log"))
	for _, name := range started {
		if raw, err := readShared(name); err == nil && os.WriteFile(filepath.Join(dir, filepath.Base(name)), raw, 0o600) == nil {
			kept++
		}
	}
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

// firstLineOf is the first line a stopped program wrote to its stderr file,
// as "; it said: <line>", or empty when it wrote nothing.
func firstLineOf(stderr io.Writer) string {
	f, ok := stderr.(*os.File)
	if !ok {
		return ""
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if line == "" {
		return ""
	}
	return "; it said: " + strings.TrimSpace(line)
}

// formerStartIsServed calls the earlier release's start tool on each open
// chat's plug connection, as that release's host piece does.
func (r *contractRun) formerStartIsServed(t *testing.T) {
	f := r.c.FormerStart
	for _, tool := range gateway.MessagesBoxFormerToolNames(ContractName) {
		for i, chat := range r.chats {
			out, err := chat.call(t.Context(), tool, f.Arguments)
			if err != nil {
				t.Fatalf("chat %d %s: %v", i, tool, err)
			}
			if out["outcome"] != f.Outcome {
				t.Fatalf("chat %d %s answered %v, want outcome %s", i, tool, out, f.Outcome)
			}
		}
	}
}

// heldStartEnv names, for a plug built with oa_identitytest, the publisher
// its stand-in agent programs count as: the signer the Panel manifest's
// agent_host declares. A manifest without a signer needs nothing.
func heldStartEnv(c ContractCase, work string) ([]string, error) {
	var panel struct {
		AgentHost struct {
			Signer string `json:"signer"`
		} `json:"agent_host"`
	}
	if err := json.Unmarshal(c.Panel, &panel); err != nil {
		return nil, fmt.Errorf("panel manifest: %w", err)
	}
	if panel.AgentHost.Signer == "" || runtime.GOOS != "windows" {
		return nil, nil
	}
	if !identityTestBuild {
		return nil, fmt.Errorf("the Panel manifest declares a signer for its agent programs: run with --tags oa_identitytest so the stand-ins count as its programs")
	}
	programs := c.AgentPrograms
	if programs == "" {
		programs = filepath.Dir(c.Plug)
	}
	programs, err := filepath.Abs(programs)
	if err != nil {
		return nil, err
	}
	return []string{"OA_IDENTITYTEST_AGENT_PROGRAMS=" + programs, "OA_IDENTITYTEST_AGENT_PUBLISHER=" + panel.AgentHost.Signer,
		"OA_IDENTITYTEST_AGENT_PUBLISHER_FILE=" + publisherFile(work)}, nil
}

// publisherFile is the file that, while it exists, names another publisher
// for the run's stand-in agent programs.
func publisherFile(work string) string { return filepath.Join(work, "agent-publisher.txt") }

// titleFollowsTheRecord: the program renames the open second chat, and after
// the person's next turn in it, the first chat lists it under the new title. A case
// without Records skips the stage.
func (r *contractRun) titleFollowsTheRecord(t *testing.T) {
	if r.c.Records == nil {
		t.Skip("the agent program keeps no record of its chats")
	}
	title := "Contract title " + fmt.Sprint(time.Now().UnixNano())
	r.c.Records.Retitle(1, title)
	if _, err := r.chats[1].call(t.Context(), gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "turn": "person"}); err != nil {
		t.Fatalf("the person's turn: %v", err)
	}
	// The chat carries its new title to the runtime after the turn; the
	// first chat's listing shows it.
	waitFor(t, "the new title in the first chat's listing", func(ctx context.Context) (bool, string) {
		list, err := r.chats[0].call(ctx, gateway.ToolMessagesInboxesList, map[string]any{})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(list)
		return strings.Contains(string(raw), title), string(raw)
	})
	r.mustSend(t, "contract after the title "+fmt.Sprint(time.Now().UnixNano()))
}

// heldStartRefused begins the plug's log line for a program whose publisher
// is not the declared signer.
const heldStartRefused = "agent plug refused the program: its publisher is not the declared one"

// heldStartChecksThePublisher: the stand-in agent program's publisher
// changes. A message to the closed chat starts no turn, and the plug logs
// why. A case whose Panel manifest declares no signer skips the stage.
func (r *contractRun) heldStartChecksThePublisher(t *testing.T) {
	if reason := helperStartMissing(); reason != "" {
		t.Skip(reason)
	}
	if !r.checksPublisher {
		t.Skip("the Panel manifest declares no signer for the agent program")
	}
	file := publisherFile(r.work)
	if err := os.WriteFile(file, []byte("authenticode-dn-sha256:"+strings.Repeat("0", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(file) })
	before, refused := r.turnLogs(), r.helperLogs(heldStartRefused)
	sent := r.send(t, "contract other publisher "+fmt.Sprint(time.Now().UnixNano()))
	t.Logf("send under another publisher: %v", sent)
	if blocked, _ := sent["wake_blocked"].(string); blocked != "" {
		t.Skipf("the runtime woke nothing for this send (%s): the run's earlier stages used the chat's wakes", blocked)
	}
	waitFor(t, "the plug's refusal of the other publisher", func(context.Context) (bool, string) {
		return r.helperLogs(heldStartRefused) > refused, "no refusal logged"
	})
	if turns := r.turnLogs() - before; turns != 0 {
		t.Fatalf("%d turns started from a program of another publisher", turns)
	}

}
