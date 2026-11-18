package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// [FAC-M34] jobsFixture is the native gateway fixture with a kept, enrolled agent
// caller and an application offering a long-running download, job.status,
// job.cancel and app_job (FAC-M34). commit grants the agent's standing
// permit; without it a commit call would raise the person's question.
func jobsFixture(t *testing.T, commit bool) (*applicationV3GatewayFixture, *answererFixture, *jobReach) {
	t.Helper()
	f, permission := agentOpenFixture(t, appmodel.CommandClassRead, true)
	actions := []string{"abstraction.facade/command.read"}
	if commit {
		actions = append(actions, "abstraction.facade/command.commit")
	}
	for _, action := range actions {
		if err := permission.a.rights.policy.Set(f.subject, action, "app:fixture", true); err != nil {
			t.Fatal(err)
		}
	}
	f.manifest.Offers.Commands = []appmodel.DeclaredCommand{
		{Name: "workflow.download_models", Class: appmodel.CommandClassCommit},
		{Name: "job.status", Class: appmodel.CommandClassRead},
		{Name: "job.cancel", Class: appmodel.CommandClassCommit},
	}
	jobSchema := `{"type":"object","properties":{"job":{"type":"string","minLength":1,"maxLength":64}},"required":["job"],"additionalProperties":false}`
	f.description.Kinds = []appmodel.Kind{{Name: "workflow", Schema: `{}`, Fields: []appmodel.KindField{}}, {Name: "job", Schema: `{}`, Fields: []appmodel.KindField{}}}
	f.description.Extensions = []string{"async"}
	f.description.Commands = []appmodel.CommandSpec{
		{Name: "workflow.download_models", Class: appmodel.CommandClassCommit, Title: "Download", InputSchema: `{"type":"object","properties":{"workflow":{"type":"string"}},"required":["workflow"],"additionalProperties":false}`, OutputSchema: `{}`, Targets: []string{}, LongRunning: true},
		{Name: "job.status", Class: appmodel.CommandClassRead, Title: "Read a job", InputSchema: jobSchema, OutputSchema: `{}`, Targets: []string{}},
		{Name: "job.cancel", Class: appmodel.CommandClassCommit, Title: "Cancel a job", InputSchema: jobSchema, OutputSchema: `{}`, Targets: []string{}},
	}
	reached := &jobReach{counts: map[string]int{}}
	next := 0
	f.mu.Lock()
	f.answer = func(name string, arguments json.RawMessage) []byte {
		var raw []byte
		switch name {
		case "workflow.download_models":
			next++
			reached.add(name)
			raw, _ = appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeAccepted, Revision: "r1", Job: "j" + string(rune('0'+next))})
		case "job.status", "job.cancel", "app_job":
			reached.add(name)
			raw, _ = appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1", Effects: `{"state":"downloading"}`})
		}
		return raw
	}
	f.mu.Unlock()
	return f, permission, reached
}

// jobReach counts the job calls that reached the application.
type jobReach struct {
	mu     sync.Mutex
	counts map[string]int
}

func (r *jobReach) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[name]++
}

func (r *jobReach) of(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[name]
}

func (r *jobReach) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := json.Marshal(r.counts)
	return string(raw)
}

func (f *applicationV3GatewayFixture) jobCall(t *testing.T, n int, tool, arguments string) *appmodel.CommandResult {
	t.Helper()
	call := appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: tool, Arguments: appmodel.Raw(arguments)}
	if tool == "workflow.download_models" || tool == "job.cancel" {
		// A kept agent's change names the revision it read.
		call.ExpectedRevision = "r1"
	}
	result, err := f.c.Call(receiptKey(n, time.Now()), call)
	if err != nil || result.Outcome != applications.OutcomeApplied || result.Answer == nil || result.Answer.Result == nil {
		t.Fatalf("%s %s: %+v %v", tool, arguments, result, err)
	}
	return result.Answer.Result
}

func (f *applicationV3GatewayFixture) startJob(t *testing.T, n int) string {
	t.Helper()
	started := f.jobCall(t, n, "workflow.download_models", `{"workflow":"user:cats.json"}`)
	if started.Outcome != appmodel.CommandOutcomeAccepted || started.Job == "" {
		t.Fatalf("download was not accepted: %+v", started)
	}
	return started.Job
}

func notFoundJob(t *testing.T, what string, r *appmodel.CommandResult) {
	t.Helper()
	if r.Outcome != appmodel.CommandOutcomeNotFound || r.Reason != "job" || r.Job != "" || r.Revision != "" || r.Effects != "" {
		t.Fatalf("%s: want not_found/job with nothing else, got %+v", what, r)
	}
}

func TestApplicationV3JobVerbsReachOnlyTheStartersJob(t *testing.T) {
	f, permission, reached := jobsFixture(t, true)
	mine := f.startJob(t, 200)
	// Another caller's job: the same application, started by another agent
	// program, recorded through the production owner record.
	other := f.startJob(t, 201)
	f.s.jobs.mu.Lock()
	f.s.jobs.jobs[other] = applicationV3Party{account: f.subject.Account, program: "another-agent", desktop: "elsewhere", known: true}
	f.s.jobs.mu.Unlock()

	for i, tool := range []string{"job.status", "job.cancel"} {
		got := f.jobCall(t, 210+i, tool, `{"job":"`+mine+`"}`)
		if got.Outcome != appmodel.CommandOutcomeApplied || reached.of(tool) != 1 {
			t.Fatalf("starter's %s: %+v, reached %v", tool, got, reached)
		}
	}
	if got := f.jobCall(t, 212, "app_job", `{"instance":"`+f.instance+`","job":"`+mine+`"}`); got.Outcome != appmodel.CommandOutcomeApplied || reached.of("app_job") != 1 {
		t.Fatalf("starter's app_job: %+v, reached %v", got, reached)
	}

	n := 220
	for _, tool := range []string{"job.status", "job.cancel", "app_job"} {
		answers := map[string]string{}
		for _, job := range []string{other, "j9"} {
			arguments := `{"job":"` + job + `"}`
			if tool == "app_job" {
				arguments = `{"instance":"` + f.instance + `","job":"` + job + `"}`
			}
			got := f.jobCall(t, n, tool, arguments)
			n++
			notFoundJob(t, tool+" "+job, got)
			got.IdempotencyKey = ""
			raw, _ := appmodel.ToJSON(got)
			answers[job] = string(raw)
		}
		if answers[other] != answers["j9"] {
			t.Fatalf("%s tells another caller's job from no job: %q vs %q", tool, answers[other], answers["j9"])
		}
	}
	if reached.of("job.status") != 1 || reached.of("job.cancel") != 1 || reached.of("app_job") != 1 {
		t.Fatalf("another caller's job reached the application: %v", reached)
	}
	if pending := pendingApplicationQuestions(t, permission); len(pending) != 0 {
		t.Fatalf("a job verb raised a question: %+v", pending)
	}
	// A command of the job kind names its job.
	f.description.Commands = append(f.description.Commands, appmodel.CommandSpec{Name: "job.list", Class: appmodel.CommandClassRead, Title: "List", InputSchema: `{}`, OutputSchema: `{}`, Targets: []string{}})
	f.manifest.Offers.Commands = append(f.manifest.Offers.Commands, appmodel.DeclaredCommand{Name: "job.list", Class: appmodel.CommandClassRead})
	if got := f.jobCall(t, 230, "job.list", `{}`); got.Outcome != appmodel.CommandOutcomeInvalid || got.Reason != "field:job:missing" {
		t.Fatalf("job verb without a job: %+v", got)
	}
}

// Without a commit permit, another caller's job answers before the
// person's question: a foreign job id never puts a popup on screen.
func TestApplicationV3ForeignJobOrKeyAsksNobody(t *testing.T) {
	f, permission, reached := jobsFixture(t, false)
	f.s.jobs.recordJob("j1", applicationV3Party{account: f.subject.Account, program: "another-agent", desktop: "elsewhere", known: true})
	notFoundJob(t, "cancel", f.jobCall(t, 240, "job.cancel", `{"job":"j1"}`))
	if pending := pendingApplicationQuestions(t, permission); len(pending) != 0 || reached.of("job.cancel") != 0 {
		t.Fatalf("foreign cancel asked or reached: %+v %v", pending, reached)
	}
	// A key another caller sent reads invalid before the commit question.
	f.s.jobs.claimKey("shared-key", applicationV3Party{account: f.subject.Account, program: "another-agent", desktop: "elsewhere", known: true})
	result, err := f.c.Call(receiptKey(241, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "workflow.download_models", Arguments: `{"workflow":"user:cats.json"}`, IdempotencyKey: "shared-key", ExpectedRevision: "r1"})
	if err != nil || result.Answer == nil || result.Answer.Result == nil || result.Answer.Result.Outcome != appmodel.CommandOutcomeInvalid || result.Answer.Result.Reason != "idempotency_key" {
		t.Fatalf("another caller's key: %+v %v", result, err)
	}
	if pending := pendingApplicationQuestions(t, permission); len(pending) != 0 || reached.of("workflow.download_models") != 0 {
		t.Fatalf("another caller's key asked or reached: %+v %v", pending, reached)
	}
}

// An idempotency key another caller sent to this instance is refused before
// the application could replay that caller's accepted answer and job.
func TestApplicationV3KeyOfAnotherCallerIsRefused(t *testing.T) {
	f, _, reached := jobsFixture(t, true)
	f.s.jobs.claimKey("shared-key", applicationV3Party{account: f.subject.Account, program: "another-agent", desktop: "elsewhere", known: true})
	result, err := f.c.Call(receiptKey(250, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "workflow.download_models", Arguments: `{"workflow":"user:cats.json"}`, IdempotencyKey: "shared-key", ExpectedRevision: "r1"})
	if err != nil || result.Answer == nil || result.Answer.Result == nil || result.Answer.Result.Outcome != appmodel.CommandOutcomeInvalid || result.Answer.Result.Reason != "idempotency_key" || reached.of("workflow.download_models") != 0 {
		t.Fatalf("another caller's key was sent: %+v %v, reached %v", result, err, reached)
	}
	own, err := f.c.Call(receiptKey(251, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "workflow.download_models", Arguments: `{"workflow":"user:cats.json"}`, IdempotencyKey: "own-key", ExpectedRevision: "r1"})
	if err != nil || own.Answer == nil || own.Answer.Result == nil || own.Answer.Result.Outcome != appmodel.CommandOutcomeAccepted {
		t.Fatalf("own key: %+v %v", own, err)
	}
	if got := f.jobCall(t, 252, "job.status", `{"job":"`+own.Answer.Result.Job+`"}`); got.Outcome != appmodel.CommandOutcomeApplied {
		t.Fatalf("starter with its own key: %+v", got)
	}
}

// Job ownership lives with the owned session of one runtime run. After a
// runtime restart the old instance reads stale, and a session the new run
// bound holds no record: the starter's job id reads not_found and reaches
// nothing.
func TestApplicationV3JobOwnershipEndsWithTheRuntimeRun(t *testing.T) {
	f, _, reached := jobsFixture(t, true)
	job := f.startJob(t, 260)

	// The restarted runtime binds the application's announcement in a new
	// session of a new runtime epoch.
	peer, _ := applicationV3NativePeer(t)
	restarted, _ := applicationV3PendingSession(t, peer)
	f.g.mu.Lock()
	f.g.epoch = "runtime2"
	restarted.binding.runtimeEpoch = f.g.epoch
	restarted.binding.instance = f.instance
	f.g.owned = map[string]*ownedApplicationSession{"fixture": restarted}
	f.g.mu.Unlock()
	notFoundJob(t, "status after restart", f.jobCall(t, 261, "job.status", `{"job":"`+job+`"}`))
	notFoundJob(t, "cancel after restart", f.jobCall(t, 262, "job.cancel", `{"job":"`+job+`"}`))

	// The old instance's lease ended with the old run.
	f.g.directory.mu.Lock()
	f.g.directory.instances = map[string]applicationLease{}
	f.g.directory.mu.Unlock()
	got := f.jobCall(t, 263, "job.cancel", `{"job":"`+job+`"}`)
	if got.Outcome != appmodel.CommandOutcomeStale || !strings.HasPrefix(got.Reason, "instance:") {
		t.Fatalf("old instance after restart: %+v", got)
	}
	if reached.of("job.status") != 0 || reached.of("job.cancel") != 0 {
		t.Fatalf("a job id from before the restart reached the application: %v", reached)
	}
}
