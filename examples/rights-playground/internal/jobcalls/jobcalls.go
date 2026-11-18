// Package jobcalls runs one resolved job binding through the generated job
// calls (abstraction-job/job.recipes.json). Submit carries the guarantees the
// binding was resolved with, and every later call is held to the owner of the
// history window the binding answered.
package jobcalls

import (
	"context"
	"errors"
	"io"
	"time"

	client "github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/abstraction/job/recipes"
)

// followWait is the longest a result read waits for the job service.
const followWait = 30 * time.Second

// Jobs is one job binding with the guarantees it was resolved with.
type Jobs struct {
	binding    client.Binding
	guarantees []string
	owner      string
}

// New is the job calls of b, resolved with guarantees.
func New(b client.Binding, guarantees []string) *Jobs {
	return &Jobs{binding: b, guarantees: guarantees}
}

// GetHistoryWindow reads the binding's history window and holds its owner.
func (j *Jobs) GetHistoryWindow(ctx context.Context) (api.HistoryWindow, error) {
	window, err := api.NewRecoverableAcceptanceClient(j.binding.Transport()).WithContext(ctx).GetHistoryWindow()
	if err == nil {
		j.owner = window.LogicalOwner
	}
	return window, err
}

// held is the owner this binding answered, read once.
func (j *Jobs) held(ctx context.Context) (string, error) {
	if j.owner != "" {
		return j.owner, nil
	}
	_, err := j.GetHistoryWindow(ctx)
	return j.owner, err
}

// Submit submits s with the binding's guarantees. A refusal is its answer;
// an accepted answer that fails a check is an error.
func (j *Jobs) Submit(ctx context.Context, s api.Submission) (api.AcceptanceResult, error) {
	owner, err := j.held(ctx)
	if err != nil {
		return api.AcceptanceResult{}, err
	}
	out, err := recipes.Submit(ctx, j.binding.Transport(), recipes.SubmitInput{Submission: s, Guarantees: j.guarantees, Owner: owner})
	if err != nil {
		return refusal(err)
	}
	return api.AcceptanceResult{Outcome: api.AcceptanceOutcomeAccepted, Receipt: out.Receipt}, nil
}

// refusal is the answer of a job service that did not accept, or err.
func refusal(err error) (api.AcceptanceResult, error) {
	var step *recipes.StepError
	if errors.As(err, &step) {
		if answer, ok := step.Response.(api.AcceptanceResult); ok && answer.Outcome != api.AcceptanceOutcomeAccepted {
			return answer, nil
		}
	}
	return api.AcceptanceResult{}, err
}

// Reconcile asks the binding's owner whether it accepted id.
func (j *Jobs) Reconcile(ctx context.Context, id api.RequestIdentity) (api.AcceptanceResult, error) {
	owner, err := j.held(ctx)
	if err != nil {
		return api.AcceptanceResult{}, err
	}
	out, err := recipes.Reconcile(ctx, j.binding.Transport(), recipes.ReconcileInput{Identity: id, Owner: owner})
	if err != nil {
		return refusal(err)
	}
	return out.Result, nil
}

// ObserveWork reads the job's current state.
func (j *Jobs) ObserveWork(ctx context.Context, id api.RequestIdentity) (api.ObservationResult, error) {
	return api.NewOperationControlClient(j.binding.Transport()).WithContext(ctx).ObserveWork(id)
}

// CopyResult copies the complete job's result to w.
func (j *Jobs) CopyResult(ctx context.Context, id api.RequestIdentity, w io.Writer) (int64, error) {
	owner, err := j.held(ctx)
	if err != nil {
		return 0, err
	}
	out, err := recipes.CopyResult(ctx, j.binding.Transport().WithWait(followWait), recipes.CopyResultInput{Identity: id, Owner: owner, Destination: w, Parallel: 16})
	return out.Written, err
}
