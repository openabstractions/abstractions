//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// accountHistory090 holds account states the 0.9.0 runtime wrote (commit
// 5cb45882b3). hist090_gen_windows_test.go.txt beside them is the program
// that wrote them: it starts 0.9.0's own runtime composition in its test
// process and drives it through its calls, as the person and the apps do.
// sanitize.py puts {{STATE}}, {{SELF}}, {{SELFDIR}} and {{ACCOUNT}} where
// the folder, program and account of the writing computer stood.
//
//	git worktree add --detach .forks/w/hist-090 5cb45882b3
//	cp serve/testdata/account-history-090/hist090_gen_windows_test.go.txt .forks/w/hist-090/serve/hist090_gen_windows_test.go
//	OA_HIST090_OUT=<out> GOFLAGS=-tags=oa_identitytest py -3.12 scripts/gotest.py serve -run TestHist090   (in .forks/w/hist-090)
//	py -3.12 serve/testdata/account-history-090/sanitize.py <out> serve/testdata/account-history-090
//
// after-48-agents and after-48-messages are the agents and messages states
// after the build of 29 December (5cc2f86cd3) started on them:
// hist48_gen_windows_test.go.txt, run the same way at that commit with
// OA_HIST_FIXTURES naming this folder, then sanitize.py.
const accountHistory090 = "testdata/account-history-090"

// accountHistory is the runtime of this version started through its real
// start on the state a history holds.
type accountHistory struct {
	options runtimeFlags
	// h is the composed applications host, nil while the app list is held.
	h       *applicationsHost
	self    rights.Subject
	machine *client.Machine
	run     *gatedRun
}

// startAccountHistory copies the history's state into a private state folder
// and starts the runtime on it, with each adjust applied to its options
// after the copy. The application directory's clock, which the message
// store reads, starts at the time the history was written.
func startAccountHistory(t *testing.T, name string, adjust ...func(o *runtimeFlags)) *accountHistory {
	t.Helper()
	return startAccountHistoryIn(t, "", name, adjust...)
}

// startAccountHistoryIn is startAccountHistory in the state folder state,
// which stays after the runtime has stopped; "" is a folder of t's own.
func startAccountHistoryIn(t *testing.T, state, name string, adjust ...func(o *runtimeFlags)) *accountHistory {
	t.Helper()
	a := runAccountHistory(t, state, name, true, adjust...)
	if a.h == nil {
		t.Fatal("the runtime composed no applications host")
	}
	return a
}

// runAccountHistory starts the runtime on the history's state in state; copy
// writes the history's files there first. A runtime that composed no
// applications host leaves h nil.
func runAccountHistory(t *testing.T, state, name string, copy bool, adjust ...func(o *runtimeFlags)) *accountHistory {
	t.Helper()
	from := filepath.Join(accountHistory090, name)
	var written struct {
		Written time.Time
		Account string
	}
	raw, err := os.ReadFile(filepath.Join(from, "history.json"))
	if err != nil || json.Unmarshal(raw, &written) != nil {
		t.Fatalf("history time: %v", err)
	}
	self := probeSelf()
	if sum := sha256.Sum256([]byte(self.Account)); strings.HasSuffix(name, "messages") && hex.EncodeToString(sum[:]) != written.Account {
		t.Skip("the message history keys its files by the account that wrote it")
	}
	began := time.Now()
	composed := make(chan *applicationsHost, 1)
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {
		if stateDir == state {
			// The installed gateway this test runs beside is none of the
			// history's agents; a test binary may not look it up.
			h.directory.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
			composed <- h
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	run := startGatedRun(t, state, func(o *runtimeFlags) {
		state = o.stateDir
		if copy {
			copyAccountHistory(t, from, o.stateDir, map[string]string{
				"{{STATE}}": o.stateDir, "{{SELF}}": self.Program, "{{SELFDIR}}": filepath.Dir(self.Program), "{{ACCOUNT}}": self.Account,
				"{{SHARED}}": accountHistoryShared(t),
			})
		}
		for _, a := range adjust {
			a(o)
		}
		o.applications = append(o.applications, func(d *applicationDirectory) {
			d.now = func() time.Time { return written.Written.Add(time.Since(began) + time.Minute) }
		})
	})
	var h *applicationsHost
	select {
	case h = <-composed:
	default:
	}
	return &accountHistory{options: run.options, h: h, self: rights.Subject{Account: self.Account, Program: self.Program},
		machine: client.NewVerified(run.options.endpoint, runtimeExpectation(t)), run: run}
}

// copyAccountHistory writes every file under from into to with each mark
// replaced, JSON-escaped in .json and .jsonl files. Programs are copied
// first: {{KEY:<file>}} is the file key of the copy and {{BINDING:<app>}}
// the enrollment binding of the app's descriptor at its new place. A file
// names.json lists is written under the name the runtime gave it, which is
// too long for a Windows checkout of the repository. {{SHA256:<file>}} and
// {{SIZE:<file>}} are then the hash and size of the rewritten file, and the
// size and hash of each registration file in the applications@3 index the
// rewritten file's. The rights rules then take the order the rights store
// keeps (sortRightsRules). The places history's programs are made by its
// test before the copy; {{KEY:places/<name>}} is the file key of each.
func copyAccountHistory(t *testing.T, from, to string, marks map[string]string) {
	t.Helper()
	for _, exe := range accountHistoryPrograms(t, from) {
		b := manifestPE([]byte(strings.TrimSuffix(filepath.Base(exe), ".exe")), false)
		copied, key := filepath.Join(to, "programs", filepath.Base(exe)), filepath.Base(exe)
		if filepath.Base(filepath.Dir(exe)) == "shared" {
			copied, key = filepath.Join(marks["{{SHARED}}"], filepath.Base(exe)), "shared/"+filepath.Base(exe)
			t.Cleanup(func() { os.Remove(copied) })
		}
		if key == filepath.Base(exe) && ensurePrivateFolders(to, "programs") != nil {
			t.Fatal("programs folder")
		}
		if err := os.WriteFile(copied, b, 0o700); err != nil {
			t.Fatal("copy program", err)
		}
		held, err := fileid.Open(t.Context(), fileid.Self, copied, fileid.Options{})
		if err != nil {
			t.Fatal(err)
		}
		marks["{{KEY:"+key+"}}"] = held.FileID().Key()
		held.Close()
	}
	if _, err := os.Stat(filepath.Join(from, "programs", "places.json")); err == nil {
		accountHistoryPlaceKeys(t, to, marks)
	}
	if raw, err := os.ReadFile(filepath.Join(from, "applications", "descriptors.json")); err == nil {
		var descriptors map[string]wire.ApplicationDescriptor
		if err := json.Unmarshal(raw, &descriptors); err != nil {
			t.Fatal(err)
		}
		for name, d := range descriptors {
			for mark, value := range marks {
				d.Program = strings.ReplaceAll(d.Program, mark, value)
			}
			b, _ := json.Marshal(struct {
				Descriptor wire.ApplicationDescriptor
				Revision   string
			}{d, ""})
			marks["{{BINDING:"+name+"}}"] = applicationV3Hash(b)
		}
	}
	names := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(from, "names.json")); err == nil {
		if err := json.Unmarshal(raw, &names); err != nil {
			t.Fatal("names.json:", err)
		}
	}
	var sized []string
	err := filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil || relative == "history.json" || relative == "names.json" || strings.HasSuffix(relative, ".exe") || strings.HasSuffix(relative, ".py") || strings.HasSuffix(relative, ".txt") {
			return err
		}
		written := relative
		if long, ok := names[filepath.ToSlash(relative)]; ok {
			written = filepath.FromSlash(long)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(b, []byte("MZ")) {
			for mark, value := range marks {
				if strings.Contains(relative, ".json") || strings.HasPrefix(string(bytes.TrimSpace(b)), "{") {
					quoted, _ := json.Marshal(value)
					value = string(quoted[1 : len(quoted)-1])
				}
				b = bytes.ReplaceAll(b, []byte(mark), []byte(value))
			}
		}
		if bytes.Contains(b, []byte("{{SHA256:")) || bytes.Contains(b, []byte("{{SIZE:")) {
			sized = append(sized, written)
		}
		if err := ensurePrivateFolders(to, filepath.Dir(written)); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, written), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, written := range sized {
		b, err := os.ReadFile(filepath.Join(to, written))
		if err != nil {
			t.Fatal(err)
		}
		b = fileMark.ReplaceAllFunc(b, func(mark []byte) []byte {
			parts := fileMark.FindSubmatch(mark)
			of, err := os.ReadFile(filepath.Join(to, filepath.FromSlash(string(parts[2]))))
			if err != nil {
				t.Fatal(err)
			}
			if string(parts[1]) == "SIZE" {
				return []byte(fmt.Sprint(len(of)))
			}
			sum := sha256.Sum256(of)
			return []byte(hex.EncodeToString(sum[:]))
		})
		if err := os.WriteFile(filepath.Join(to, written), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sortRightsRules(t, to)
	dir := filepath.Join(to, "applications-v3", "registrations")
	raw, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var index map[string][]struct {
		Revision string
		Hash     string
		Bytes    int64
	}
	_ = json.Unmarshal(raw, &index)
	out := raw
	for _, list := range []string{"programs", "removals", "prepared"} {
		for _, ref := range index[list] {
			b, err := os.ReadFile(filepath.Join(dir, ref.Revision+".json"))
			if err != nil {
				continue
			}
			sum := sha256.Sum256(b)
			out = bytes.Replace(out, []byte(fmt.Sprintf(`"hash":%q,"bytes":%d`, ref.Hash, ref.Bytes)), []byte(fmt.Sprintf(`"hash":%q,"bytes":%d`, hex.EncodeToString(sum[:]), len(b))), 1)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// accountHistoryPrograms lists the programs the history's programs/keys.json
// names, as paths under from/programs. The writer made each one with
// manifestPE of its name, and copyAccountHistory makes it again the same way:
// the repository holds no program files.
func accountHistoryPrograms(t *testing.T, from string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(from, "programs", "keys.json"))
	if os.IsNotExist(err) {
		return nil
	}
	var keys map[string]string
	if err != nil || json.Unmarshal(raw, &keys) != nil {
		t.Fatalf("the history's program keys: %v", err)
	}
	var programs []string
	for name := range keys {
		programs = append(programs, filepath.Join(from, "programs", filepath.FromSlash(name)))
	}
	sort.Strings(programs)
	return programs
}

// sortRightsRules puts the rules of the state's rights decisions in the
// order the rights store keeps them: by account, program, action and
// resource. The writing computer's folders sorted them; marks filled in with
// this computer's folders can change that order.
func sortRightsRules(t *testing.T, to string) {
	t.Helper()
	path := filepath.Join(to, "rights", "decisions.json")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal("rights decisions:", err)
	}
	rules := file.Rules
	key := func(rule json.RawMessage) string {
		var r struct {
			Subject          struct{ Account, Program string }
			Action, Resource string
		}
		_ = json.Unmarshal(rule, &r)
		return r.Subject.Account + "\x00" + r.Subject.Program + "\x00" + r.Action + "\x00" + r.Resource
	}
	if sort.SliceIsSorted(rules, func(i, j int) bool { return key(rules[i]) < key(rules[j]) }) {
		return
	}
	// Only the rules array changes, so the file keeps the store's own form.
	was, _ := json.Marshal(rules)
	sort.SliceStable(rules, func(i, j int) bool { return key(rules[i]) < key(rules[j]) })
	now, _ := json.Marshal(rules)
	if !bytes.Contains(raw, was) {
		t.Fatal("rights decisions: the rules array is not in the store's form")
	}
	if err := os.WriteFile(path, bytes.Replace(raw, was, now, 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fileMark is {{SHA256:<file>}} or {{SIZE:<file>}} of a file of the state.
var fileMark = regexp.MustCompile(`\{\{(SHA256|SIZE):([^}]+)\}\}`)

// accountHistoryShared is the folder of the message history's programs in the
// account's profile, AppData\Local\Temp\oa-account-history-090: the place
// the history's writer used, which the account keeps across test runs.
func accountHistoryShared(t *testing.T) string {
	t.Helper()
	profile, err := windows.GetCurrentProcessToken().GetUserProfileDirectory()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(profile, "AppData", "Local", "Temp", "oa-account-history-090")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ensurePrivateFolders makes each folder of relative under root private to
// this account, as the runtime that wrote the history made them.
func ensurePrivateFolders(root, relative string) error {
	dir := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		dir = filepath.Join(dir, part)
		if err := privatedir.Ensure(dir); err != nil {
			return err
		}
	}
	return nil
}

// noQuestion fails when the runtime holds a question nobody answered.
func (a *accountHistory) noQuestion(t *testing.T) {
	t.Helper()
	questions, err := a.machine.ResolveAsksOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := questions.ListQuestionsContext(t.Context(), "", 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Records {
		if r.Option == "" {
			t.Errorf("the update raised a question: %s %s", r.Key, r.About)
		}
	}
}

func (a *accountHistory) program(name string) string {
	return filepath.Join(a.options.stateDir, "programs", name+".exe")
}

// Claude, Codex and OpenCode allowed in 0.9.0 stay allowed, the refused agent
// stays refused, the saved permission keeps its reason, the provider stays
// declared, the app added again stays and the removed app stays gone. The
// start asks nothing.
func TestAccountHistory090AgentsPermissionsAndApps(t *testing.T) {
	accountHistoryAgents(t, "agents")
}

// The messages state after 0.9.0 and then the build of 29 December (.48,
// 5cc2f86cd3) started on it: the second update keeps the waiting notes and
// chats the first kept.
func TestAccountHistoryAfter48WaitingMessagesAndChats(t *testing.T) {
	accountHistoryMessages(t, "after-48-messages")
}

func accountHistoryAgents(t *testing.T, history string) {
	a := startAccountHistory(t, history)
	gateway, err := applicationsV3Client(t.Context(), a.machine)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]applications.AgentEnrollmentState{
		"oa-claude-integration": applications.AgentEnrollmentStateEnrolled, "oa-codex-integration": applications.AgentEnrollmentStateEnrolled,
		"oa-opencode-integration": applications.AgentEnrollmentStateEnrolled, "refused-agent": applications.AgentEnrollmentStateNone,
	} {
		got, err := gateway.ReadAgentEnrollment(name)
		if err != nil || got.Enrollment == nil || got.Enrollment.State != want {
			t.Errorf("%s after the update: %+v %+v %v, want %s", name, got, got.Enrollment, err, want)
		}
	}
	listed := map[string]bool{}
	for _, e := range a.h.directory.observe(t.Context(), a.self, "", 0).Applications {
		listed[e.Descriptor.Name] = true
	}
	for name, want := range map[string]bool{"oa-claude-integration": true, "oa-codex-integration": true, "oa-opencode-integration": true,
		"refused-agent": true, "readded-app": true, "gone-app": false} {
		if listed[name] != want {
			t.Errorf("%s listed %v, want %v (listed %v)", name, listed[name], want, listed)
		}
	}
	operator, err := a.machine.ResolveRightsOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := operator.ReadRuleContext(t.Context(), rights.Subject{Account: a.self.Account, Program: a.program("oa-claude-integration")}, ActionApplicationMessage, "app:oa-codex-integration")
	if err != nil || rule.Record == nil || !rule.Record.Rule.Permit || rule.Record.Why != "Claude asks Codex for reviews" {
		t.Errorf("the saved permission after the update: %+v %v", rule, err)
	}
	out, err := runProvider(t, "list", "--json", "--endpoint", a.options.endpoint)
	if err != nil || !strings.Contains(out, `"history-provider"`) {
		t.Errorf("the provider after the update: %v\n%s", err, out)
	}
	a.everyRuleKept(t, history, accountHistoryRightKinds[history])
	a.noQuestion(t)
}

// accountHistoryRightKinds names every kind of right the saved rules of each
// history hold. A history written again without one of them fails, so every
// kind stays proved across the update.
var accountHistoryRightKinds = map[string][]string{
	"agents": accountHistory090RightKinds,
	"places": accountHistory090RightKinds,
	"after-48-agents": append(withoutKind(accountHistory090RightKinds, "abstraction.storage/content.read"),
		"abstraction.download/operation.restart", "abstraction.facade/application.activate",
		"abstraction.facade/application.read", "abstraction.facade/application.receive",
		"abstraction.router/resident.load", "abstraction.router/resident.unload", "abstraction.storage/operator.read"),
}

func withoutKind(kinds []string, drop string) []string {
	var kept []string
	for _, kind := range kinds {
		if kind != drop {
			kept = append(kept, kind)
		}
	}
	return kept
}

var accountHistory090RightKinds = []string{
	"abstraction.config/key.read", "abstraction.config/user.replace", "abstraction.credentials/holder.manage",
	"abstraction.credentials/holder.read", "abstraction.download/operator.read", "abstraction.download/schedule.raise",
	"abstraction.facade/application.manage", "abstraction.facade/application.message", "abstraction.facade/provider.manage",
	"abstraction.inference/audit.read", "abstraction.inference/host.manage", "abstraction.inference/key.issue",
	"abstraction.inference/selection.manage", "abstraction.inference/selection.manage_for",
	"abstraction.job/acceptance.cancel", "abstraction.job/acceptance.submit", "abstraction.job/inventory.read",
	"abstraction.logging/history.read", "abstraction.model/lookup", "abstraction.resource/hold",
	"abstraction.resource/table.read", "abstraction.router/inventory.read", "abstraction.router/route",
	"abstraction.storage/content.read", "abstraction.storage/inventory.read",
}

// everyRuleKept reads each rule the history saved back from the updated
// runtime: the same subject, right and resource keep their permit and their
// reason. The one rule the update withdraws on purpose is the installation's
// content.read on a model file's digest (withdrawInstalledDigestReads): it
// must be gone. kinds must be exactly the kinds of right those rules hold.
func (a *accountHistory) everyRuleKept(t *testing.T, history string, kinds []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(accountHistory090, history, "rights", "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Rules []struct {
			Subject  struct{ Account, Program string }
			Action   string
			Resource string
			Permit   bool
			Why      string
		}
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal("the history's rights rules:", err)
	}
	marks := strings.NewReplacer("{{STATE}}", a.options.stateDir, "{{SELFDIR}}", filepath.Dir(a.self.Program),
		"{{SELF}}", a.self.Program, "{{ACCOUNT}}", a.self.Account, "{{SHARED}}", accountHistoryShared(t))
	operator, err := a.machine.ResolveRightsOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, r := range saved.Rules {
		held[r.Action] = true
		subject := rights.Subject{Account: marks.Replace(r.Subject.Account), Program: marks.Replace(r.Subject.Program)}
		got, err := operator.ReadRuleContext(t.Context(), subject, r.Action, r.Resource)
		if r.Action == "abstraction.storage/content.read" && strings.HasPrefix(r.Resource, "sha256:") && r.Why == "installation" {
			if err != nil || got.Record != nil {
				t.Errorf("the installation's digest read %s for %s stays after the update: %+v %v", r.Resource, subject.Program, got, err)
			}
			continue
		}
		if err != nil || got.Record == nil || got.Record.Rule.Permit != r.Permit || got.Record.Why != r.Why {
			t.Errorf("the saved rule %s %s for %s after the update: %+v %v", r.Action, r.Resource, subject.Program, got, err)
		}
	}
	want := map[string]bool{}
	for _, kind := range kinds {
		want[kind] = true
		if !held[kind] {
			t.Errorf("the history holds no rule of %s; write it again with one", kind)
		}
	}
	for kind := range held {
		if !want[kind] {
			t.Errorf("the history's rule of %s is not named in accountHistoryRightKinds", kind)
		}
	}
	if len(saved.Rules) == 0 {
		t.Fatal("the history saved no rights rules")
	}
}

// Two notes each way wait between Claude and Codex, each with an open chat.
// After the start each chat keeps its conversation and each note is handed
// to its receiver once.
func TestAccountHistory090WaitingMessagesAndChats(t *testing.T) {
	accountHistoryMessages(t, "messages")
}

func accountHistoryMessages(t *testing.T, history string) {
	checkAccountHistoryMessages(t, startAccountHistory(t, history), history)
}

// checkAccountHistoryMessages checks the message history's chats and
// waiting notes in the runtime a.
func checkAccountHistoryMessages(t *testing.T, a *accountHistory, history string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(accountHistory090, history, "programs", "chats.json"))
	if err != nil {
		t.Fatal(err)
	}
	var chats map[string]string
	if err := json.Unmarshal(raw, &chats); err != nil {
		t.Fatal(err)
	}
	account := a.self.Account
	s := a.h.messages
	for receiver, chat := range map[string]string{"oa-claude-integration": "claude-chat", "oa-codex-integration": "codex-chat"} {
		program := identity.NormalizeSubjectProgram(filepath.Join(accountHistoryShared(t), receiver+".exe"))
		got, err := s.contextForChat(t.Context(), account, program, chat)
		if err != nil || got != chats[receiver] {
			t.Errorf("%s's chat after the update: %q %v, want %q", receiver, got, err, chats[receiver])
		}
		actor := messageActor{Account: account, Program: program, Application: receiver, Context: chats[receiver]}
		seen := map[string]int{}
		cursor := ""
		for range 3 {
			page, _ := s.deliveryPage(t.Context(), account, program, chats[receiver], "history", cursor, true, messagesPermitted(t, s, actor, program, chats[receiver]), nil)
			for _, m := range page.Messages {
				seen[m.Body]++
			}
			cursor = page.Cursor
		}
		sender := map[string]string{"oa-claude-integration": "codex-to-claude", "oa-codex-integration": "claude-to-codex"}[receiver]
		for _, body := range []string{sender + "-1", sender + "-2"} {
			if seen[body] != 1 {
				t.Errorf("%s received %q %d times (all %v)", receiver, body, seen[body], seen)
			}
		}
		if len(seen) != 2 {
			t.Errorf("%s received %v", receiver, seen)
		}
	}
	a.noQuestion(t)
}

// The paired computer stays paired and the saved key keeps its name.
func TestAccountHistory090PairedComputerAndKey(t *testing.T) {
	a := startAccountHistory(t, "paired")
	key, err := os.ReadFile(filepath.Join(accountHistory090, "paired", "pairing", "history-peer.key"))
	if err != nil {
		t.Fatal(err)
	}
	if a.h.messagePairing == nil {
		_, err := loadRuntimePairingState(t.Context(), a.options.stateDir)
		t.Fatalf("the runtime composed no pairing: %v", err)
	}
	_, peers, err := a.h.messagePairing.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if peer, ok := peers[string(key)]; !ok || peer.RightsEffect == "" {
		t.Errorf("the paired computer after the update: %+v (all %v)", peer, peers)
	}
	out, diag, err := runCredentialsWithRuntimeProof(t, "", "list", "--json", "--endpoint", a.options.endpoint)
	if err != nil || !strings.Contains(out, "history-key") {
		t.Errorf("the saved key after the update: %v\n%s%s", err, out, diag)
	}
	a.noQuestion(t)
}
