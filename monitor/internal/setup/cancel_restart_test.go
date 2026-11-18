package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
)

type cancelRetryTransfer struct {
	controller *ModelController
	states     map[string]string
	submits    []WorkIdentity
	cancels    []WorkIdentity
}

func (f *cancelRetryTransfer) key(work WorkIdentity) string {
	return fmt.Sprintf("%s#%d", work.Key, work.Attempt)
}

func (f *cancelRetryTransfer) Reserve(_ context.Context, _ PinnedDownload, key string) (WorkIdentity, error) {
	binding := client.JobsBinding{Endpoint: "fixture", LogicalOwner: "fixture"}
	return WorkIdentity{Key: key, HistoryEpoch: "epoch", Binding: binding, OperationsBinding: binding}, nil
}

func (f *cancelRetryTransfer) Submit(_ context.Context, _ PinnedDownload, work WorkIdentity) error {
	f.submits = append(f.submits, work)
	return nil
}

func (f *cancelRetryTransfer) Observe(_ context.Context, work WorkIdentity) (TransferObservation, error) {
	state := f.states[f.key(work)]
	if state == "" {
		state = "running"
	}
	return TransferObservation{State: state}, nil
}

func (f *cancelRetryTransfer) Cancel(_ context.Context, work WorkIdentity) error {
	f.cancels = append(f.cancels, work)
	return nil
}

func (*cancelRetryTransfer) Copy(context.Context, WorkIdentity, io.Writer) (int64, error) {
	return 0, errors.New("unused")
}

func (f *cancelRetryTransfer) Follow(ctx context.Context, work WorkIdentity, _ string, _ int64) (TransferObservation, string, error) {
	observation, err := f.Observe(ctx, work)
	return observation, "next", err
}

func TestModelStartAcceptedStartsNextAttemptAfterCancelOrFailure(t *testing.T) {
	plan := CodingModelPlan()
	root := t.TempDir()
	c := ModelController{Plan: &plan, JournalPath: filepath.Join(root, "coding.json"), StageDir: root, ProviderRoot: root,
		FreeBytes: func(string) (uint64, error) { return 1 << 50, nil }, LocalResults: true}
	f := &cancelRetryTransfer{controller: &c, states: map[string]string{}}
	c.Transfer = f
	approval := ModelApproval{PlanID: plan.ID, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Licenses: plan.Licenses}
	ctx := context.Background()
	if _, err := c.StartAccepted(ctx, approval); err != nil {
		t.Fatal(err)
	}
	state, err := c.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := *state.Effects["coding"].Work
	f.states[f.key(first)] = "cancelled"
	if _, err := c.StartAccepted(ctx, approval); err != nil {
		t.Fatal(err)
	}
	state, err = c.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second := *state.Effects["coding"].Work
	if state.Effects["coding"].Phase != Requested || second.Key == first.Key || second.Attempt != 0 {
		t.Fatalf("after cancellation work = %+v, first = %+v", second, first)
	}
	if len(f.submits) != 2 || !reflect.DeepEqual(f.submits[1], second) {
		t.Fatalf("submits = %+v", f.submits)
	}
	f.states[f.key(second)] = "failed"
	if _, err := c.StartAccepted(ctx, approval); err != nil {
		t.Fatal(err)
	}
	state, err = c.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	third := *state.Effects["coding"].Work
	if third.Key != second.Key || third.Attempt != second.Attempt+1 {
		t.Fatalf("after failure work = %+v, second = %+v", third, second)
	}
	f.states[f.key(third)] = "running"
	if err := c.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.cancels) != 1 || !reflect.DeepEqual(f.cancels[0], third) {
		t.Fatalf("cancels = %+v", f.cancels)
	}
}
