package main

import (
	"context"
	"slices"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// racingRules lands other rights edits before the numbered list or write of
// an answer. Every call reaches the runtime's own policy.
type racingRules struct {
	policyRules
	lists, writes           int
	beforeList, beforeWrite map[int]func()
}

func (r *racingRules) ListPolicyContext(ctx context.Context, cursor string, limit int64) (rwire.PolicyPage, error) {
	r.lists++
	if edit := r.beforeList[r.lists]; edit != nil {
		edit()
	}
	return r.policyRules.ListPolicyContext(ctx, cursor, limit)
}

func (r *racingRules) writing() {
	r.writes++
	if edit := r.beforeWrite[r.writes]; edit != nil {
		edit()
	}
}

func (r *racingRules) ApplyFirstUseAllowContext(ctx context.Context, expected, id string) (rwire.PolicyEdit, error) {
	r.writing()
	return r.policyRules.ApplyFirstUseAllowContext(ctx, expected, id)
}

func (r *racingRules) SetRulesForContext(ctx context.Context, expected string, rules []rwire.PolicyRule, ttl time.Duration, why string) (rwire.PolicyEdit, error) {
	r.writing()
	return r.policyRules.SetRulesForContext(ctx, expected, rules, ttl, why)
}

// TestAnswerNeverReplacesANewerRule answers a question with two targets while
// other rights edits land. An unrelated edit delays the rules; a rule set or
// removed on either target after the answer stays as it is. A Retry the
// person presses afterwards writes the recorded answer.
func TestAnswerNeverReplacesANewerRule(t *testing.T) {
	const permitted, denied, none = rwire.DecisionOutcomePermitted, rwire.DecisionOutcomeDenied, rwire.DecisionOutcomeNotGranted
	type edits map[int]string
	for _, c := range []struct {
		name                    string
		before                  []string
		option                  string
		beforeList, beforeWrite edits
		write, read             rwire.DecisionOutcome
		lands                   bool
	}{
		{"unrelated edits", nil, "allow", nil, edits{1: "other", 2: "other again"}, permitted, permitted, true},
		{"older read block", []string{"deny read"}, "allow", nil, edits{1: "other"}, permitted, permitted, true},
		{"unrelated edits under Never", nil, "never", nil, edits{1: "other"}, denied, denied, true},
		{"deny first target", nil, "allow", nil, edits{1: "deny write"}, denied, none, false},
		{"deny second target", nil, "allow", nil, edits{1: "deny read"}, none, denied, false},
		{"deny before the first list", nil, "allow", edits{1: "deny read"}, nil, none, denied, false},
		{"deny after an unrelated edit", nil, "allow", edits{2: "deny write"}, edits{1: "other"}, denied, none, false},
		{"deny after the reread", nil, "allow", nil, edits{1: "other", 2: "deny read"}, none, denied, false},
		{"revocation before the write", []string{"allow read"}, "allow", nil, edits{1: "revoke read"}, none, none, false},
		{"revocation before the relist", []string{"allow read"}, "allow", edits{2: "revoke read"}, edits{1: "other"}, none, none, false},
		{"Never against a newer Allow", nil, "never", nil, edits{1: "allow both"}, permitted, permitted, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, a, book := inputAsks(t)
			program := appProgram("editor")
			subject := rwire.Subject{Account: r.owner, Program: program}
			r.askInput(t.Context(), inference.Subject{Account: r.owner, Program: program}, inference.InputImage)
			records, _, err := book.ApplicationHistory()
			if err != nil || len(records) != 1 {
				t.Fatal(records, err)
			}
			set := func(s rwire.Subject, action string, permit bool) {
				if err := r.policy.Set(s, action, "input:image", permit); err != nil {
					t.Error(err)
				}
			}
			apply := func(edit string) {
				other := rwire.Subject{Account: r.owner, Program: appProgram("other")}
				switch edit {
				case "other":
					set(other, contentReadAction, true)
				case "other again":
					set(other, contentReadAction, false)
				case "deny write":
					set(subject, contentWriteAction, false)
				case "deny read":
					set(subject, contentReadAction, false)
				case "allow read":
					set(subject, contentReadAction, true)
				case "allow both":
					set(subject, contentWriteAction, true)
					set(subject, contentReadAction, true)
				case "revoke read":
					if err := r.policy.Revoke(subject, contentReadAction, "input:image"); err != nil {
						t.Error(err)
					}
				}
			}
			schedule := func(planned edits) map[int]func() {
				out := map[int]func(){}
				for at, edit := range planned {
					out[at] = func() { apply(edit) }
				}
				return out
			}
			for _, edit := range c.before {
				apply(edit)
			}
			panel := policyRules{policy: r.policy, by: rwire.Subject{Account: r.owner, Program: appProgram("Abstraction Panel")}, asks: a}
			check := func(when string, write, read rwire.DecisionOutcome) {
				t.Helper()
				got := []rwire.DecisionOutcome{r.decide(t.Context(), subject, contentWriteAction, "input:image").Outcome, r.decide(t.Context(), subject, contentReadAction, "input:image").Outcome}
				if want := []rwire.DecisionOutcome{write, read}; !slices.Equal(got, want) {
					t.Errorf("%s: write and read decide %v, want %v", when, got, want)
				}
			}
			question := askclient.RecordMetadata{Key: records[0].Key, About: records[0].About, Text: records[0].Text}
			racing := &racingRules{policyRules: panel, beforeList: schedule(c.beforeList), beforeWrite: schedule(c.beforeWrite)}
			answered, err := grants.AnswerQuestion(t.Context(), pendingQuestion{record: question, book: book}, racing, r.owner, records[0].ID, c.option)
			landed := answered.Edit != nil && answered.Edit.Outcome == rwire.PolicyEditOutcomeApplied
			if err != nil || landed != c.lands || (answered.RuleOutcome == "changed") == c.lands {
				t.Errorf("answer: landed=%v outcome=%q %v", landed, answered.RuleOutcome, err)
			}
			check("after the answer", c.write, c.read)
			if c.lands {
				return
			}
			// Retry is a new decision: it replaces what the person left
			// before it, and keeps what lands while it runs.
			newer, left, answer := "deny read", denied, permitted
			if c.read != none {
				newer, left = "revoke read", none
			}
			if c.option == "never" {
				answer = denied
			}
			raced := &racingRules{policyRules: panel, beforeWrite: schedule(edits{1: newer})}
			retried, err := grants.RetryFirstUseRule(t.Context(), pendingQuestion{book: book}, raced, r.owner, records[0].ID)
			if err != nil || retried.RuleOutcome != "changed" {
				t.Errorf("raced retry: %+v %v", retried, err)
			}
			check("after the raced retry", c.write, left)
			if _, err := grants.RetryFirstUseRule(t.Context(), pendingQuestion{book: book}, panel, r.owner, records[0].ID); err != nil {
				t.Error("retry", err)
			}
			check("after Retry", answer, answer)
		})
	}
}

// answerRace is the question operator whose first details read can fail, and
// which runs recorded as soon as the answer is on record.
type answerRace struct {
	pendingQuestion
	blockFirst bool
	recorded   func()
}

func (q *answerRace) ReadQuestionAskerContext(ctx context.Context, id string) (askclient.QuestionAsker, error) {
	if q.blockFirst {
		q.blockFirst = false
		if _, bounded := ctx.Deadline(); bounded {
			<-ctx.Done()
		}
		return askclient.QuestionAsker{}, context.DeadlineExceeded
	}
	return q.pendingQuestion.ReadQuestionAskerContext(ctx, id)
}

func (q *answerRace) AnswerQuestionIfPendingContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error) {
	decision, err := q.pendingQuestion.AnswerQuestionIfPendingContext(ctx, id, option)
	if q.recorded != nil {
		q.recorded()
	}
	return decision, err
}

// TestAnswerComparesWithTheRulesBeforeItWasRecorded: a deny that lands as the
// answer is recorded stays. A read before the answer that never returns
// neither blocks nor loses the answer. An expired deny that an unrelated edit
// removes is no newer decision.
func TestAnswerComparesWithTheRulesBeforeItWasRecorded(t *testing.T) {
	for _, name := range []string{"deny as the answer is recorded", "read before the answer hangs", "expired deny pruned"} {
		t.Run(name, func(t *testing.T) {
			r, a, book := inputAsks(t)
			program := appProgram("editor")
			subject := rwire.Subject{Account: r.owner, Program: program}
			r.askInput(t.Context(), inference.Subject{Account: r.owner, Program: program}, inference.InputImage)
			records, _, err := book.ApplicationHistory()
			if err != nil || len(records) != 1 {
				t.Fatal(records, err)
			}
			panel := rwire.Subject{Account: r.owner, Program: appProgram("Abstraction Panel")}
			questions := &answerRace{pendingQuestion: pendingQuestion{book: book}}
			racing := &racingRules{policyRules: policyRules{policy: r.policy, by: panel, asks: a}}
			want := rwire.DecisionOutcomePermitted
			switch name {
			case "deny as the answer is recorded":
				want = rwire.DecisionOutcomeDenied
				questions.recorded = func() {
					if err := r.policy.Set(subject, contentReadAction, "input:image", false); err != nil {
						t.Error(err)
					}
				}
			case "read before the answer hangs":
				questions.blockFirst = true
			case "expired deny pruned":
				start := time.Now()
				now := start
				r.policy.Clock = func() time.Time { return now }
				snapshot, err := r.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				permit := false
				edit, err := r.policy.ChangeRule(snapshot.Revision, subject, contentReadAction, "input:image",
					rights.RuleEdit{Permit: &permit, By: panel, TTL: time.Minute, Exact: true}, func() error { return nil })
				if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatal(edit, err)
				}
				now = start.Add(time.Hour)
				racing.beforeWrite = map[int]func(){1: func() {
					if err := r.policy.Set(rwire.Subject{Account: r.owner, Program: appProgram("other")}, contentReadAction, "input:image", true); err != nil {
						t.Error(err)
					}
				}}
			}
			answered, err := grants.AnswerQuestion(t.Context(), questions, racing, r.owner, records[0].ID, "allow")
			if err != nil || answered.Decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
				t.Fatalf("answer: %+v %v", answered, err)
			}
			if got := r.decide(t.Context(), subject, contentReadAction, "input:image").Outcome; got != want {
				t.Errorf("read decides %v, want %v (%q)", got, want, answered.RuleOutcome)
			}
		})
	}
}
