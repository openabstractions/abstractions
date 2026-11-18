package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestQuestionsPendingReadsOnlyQuestionWords(t *testing.T) {
	got := QuestionsPending("rights:not_granted content:read:forbidden rights:question_pending:a rights:question_pending:b rights:question_pending:a rights:question_pending:")
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("ids %v", got)
	}
	if got := QuestionsPending("rights:not_granted"); len(got) != 0 {
		t.Fatalf("a refusal naming no question: %v", got)
	}
}

func TestWaitForAnswerEndsAtTheDeadlineWithThePendingObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	pending := askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePending, Answer: &askswire.Answer{ID: "q1", Pending: true}}
	calls := 0
	got, err := WaitForAnswer(ctx, pending, func(ctx context.Context, waitMS int64) (askswire.PermissionObservation, error) {
		calls++
		if waitMS > 150 {
			t.Errorf("wait %d ms beyond the call's budget", waitMS)
		}
		<-ctx.Done()
		return askswire.PermissionObservation{}, ctx.Err()
	})
	if err != nil || got.Outcome != askswire.PermissionOutcomePending || calls != 1 {
		t.Fatalf("%+v %v calls=%d", got, err, calls)
	}
	answered := askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeAnswered, Answer: &askswire.Answer{ID: "q1", Option: "allow", Yes: true}}
	got, err = WaitForAnswer(context.Background(), pending, func(context.Context, int64) (askswire.PermissionObservation, error) { return answered, nil })
	if err != nil || got.Outcome != askswire.PermissionOutcomeAnswered {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestPermissionObservationCurrentPermittedOverridesHistoricalNever(t *testing.T) {
	old := &askswire.Answer{ID: "q1", Option: "never", Kept: true}
	current := askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted, Answer: old, PolicyRevision: "later-panel-grant"}
	if got := permissionObservationVerdict(current); got != verdictAllowed {
		t.Fatalf("current permitted with historical never: %v", got)
	}
	if got := permissionObservationVerdict(askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted, PolicyRevision: "current"}); got != verdictAllowed {
		t.Fatalf("current permitted without answer: %v", got)
	}
	if got := permissionObservationVerdict(askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeAnswered, Answer: old}); got != verdictBlocked {
		t.Fatalf("recorded never without current permission: %v", got)
	}
}

// failingExchange is a transport whose every exchange fails with err.
type failingExchange struct{ err error }

func (f failingExchange) ExchangeFrame([]byte) ([]byte, error) { return nil, f.err }

// permissionOver serves a permission@1 handler to the generated client, under
// each call's context.
func permissionOver(handler func(context.Context) askswire.PermissionApplication) *askswire.PermissionApplicationClient {
	return askswire.NewPermissionApplicationClient(&askswire.PermissionApplicationDispatcher{HandlerFor: handler})
}

// asksFailureBackend refuses oa_models_list pending question q1 and waits
// through the production OA wait.
type asksFailureBackend struct {
	fixtureBackend
	oa *OA
}

func (b *asksFailureBackend) Models(context.Context, ModelsInput) (ModelsOutput, error) {
	return ModelsOutput{}, &rightswire.Refusal{Word: "rights:not_granted rights:question_pending:q1"}
}

func (b *asksFailureBackend) AwaitPermissionQuestions(ctx context.Context, ids []string) (string, error) {
	return b.oa.AwaitPermissionQuestions(ctx, ids)
}

// An Asks service that cannot be resolved, or an observe that fails, reaches
// the caller with its cause; neither reads as the person still having to
// answer.
func TestPermissionWaitFailureKeepsItsCause(t *testing.T) {
	unreachable := errors.New("asks endpoint refused the connection")
	broken := errors.New("observe answered a malformed frame")
	for _, test := range []struct {
		name    string
		resolve func(context.Context) (*askswire.PermissionApplicationClient, error)
		want    []string
	}{
		{"service unreachable", func(context.Context) (*askswire.PermissionApplicationClient, error) { return nil, unreachable },
			[]string{"the Asks service could not be reached", unreachable.Error()}},
		{"observe failed", func(context.Context) (*askswire.PermissionApplicationClient, error) {
			return askswire.NewPermissionApplicationClient(failingExchange{broken}), nil
		},
			[]string{"following permission question q1 failed", broken.Error()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := &OA{permissionAt: test.resolve}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			verdict, err := o.AwaitPermissionQuestions(ctx, []string{"q1"})
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("answered %s with %v", verdict, err)
			}
			_, session := connected(t, &asksFailureBackend{oa: o}, "asks-failure", "2025-11-25")
			out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolModels, Arguments: map[string]any{}})
			if err == nil {
				t.Fatalf("the call answered %+v", out)
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("the caller read %q, want %q", err, want)
				}
			}
		})
	}
}
