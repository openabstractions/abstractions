package main

import (
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func TestAgentReviewAfterNotNowRenewsOnlyOnExplicitReference(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	run.d.agentMaintenance = false
	first := prepareAgentUpdateFixture(t, run, request)
	answer(t, run.f, first.Question, "not_now")
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request); got.Intent != first.Intent || got.Reason != "not_now" {
		t.Fatal(got)
	}
	request.ReviewOf = first.Intent
	review := prepareAgentUpdateFixture(t, run, request)
	if review.Intent == first.Intent || review.Question == first.Question {
		t.Fatal(review)
	}
	answer(t, run.f, review.Question, "not_now")
	background := request
	background.ReviewOf = ""
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, background); got.Reason != "not_now" || got.Intent != review.Intent {
		t.Fatal("background renewed decline", got)
	}
	request.ReviewOf = review.Intent
	next := prepareAgentUpdateFixture(t, run, request)
	if next.Question == review.Question || next.Intent == review.Intent {
		t.Fatal(next)
	}
}

func TestAgentReviewRejectsForeignPendingMembersBindingAndSource(t *testing.T) {
	for _, mode := range []string{"foreign", "pending", "member", "revision", "source", "undo", "agent"} {
		t.Run(mode, func(t *testing.T) {
			run, request := agentMaintenanceFixture(t)
			run.d.agentMaintenance = false
			first := prepareAgentUpdateFixture(t, run, request)
			if mode != "pending" {
				answer(t, run.f, first.Question, "not_now")
			}
			request.ReviewOf = first.Intent
			subject := run.f.panel
			switch mode {
			case "foreign":
				request.ReviewOf = strings.Repeat("a", 48)
			case "member":
				request.Members[0].Application = "foreign-application"
			case "revision":
				request.Members[0].ExpectedRevision = strings.Repeat("b", 48)
			case "source":
				if err := os.WriteFile(request.SourceProgram, []byte("different source"), 0600); err != nil {
					t.Fatal(err)
				}
			case "undo":
				request.UndoOf = first.Intent
			case "agent":
				subject = run.f.answerer
			}
			got := run.d.prepareAgentUpdate(run.ctx, subject, request)
			want := applications.OutcomeConflict
			if mode == "agent" {
				want = applications.OutcomeForbidden
			}
			if got.Outcome != want || got.Question != "" || got.Intent != "" {
				t.Fatal(mode, got)
			}
		})
	}
}

func TestAgentReviewCurrentBindingAndAccountRechecked(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	run.d.agentMaintenance = false
	first := prepareAgentUpdateFixture(t, run, request)
	answer(t, run.f, first.Question, "not_now")
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	defer run.d.unlock()
	err := run.d.withRegistrationReadLocked(run.ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		if err != nil {
			return err
		}
		prior := agentUpdateIndex(marks)[first.Intent]
		if !run.d.agentReviewMembersCurrent(legacy, marks, request, prior) {
			t.Fatal("current reference refused")
		}
		name := request.Members[0].Application
		mark := marks[name]
		copy := *mark.Agent
		originalBinding := copy.Binding
		mark.Agent = &copy
		marks[name] = mark
		copy.Binding = strings.Repeat("c", 64)
		if run.d.agentReviewMembersCurrent(legacy, marks, request, prior) {
			t.Fatal("changed binding admitted")
		}
		copy.Binding = originalBinding
		copy.Account = "foreign-account"
		if run.d.agentReviewMembersCurrent(legacy, marks, request, prior) {
			t.Fatal("foreign account admitted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
