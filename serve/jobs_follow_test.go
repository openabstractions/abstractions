package main

import (
	"context"
	"errors"
	"testing"
	"time"

	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// scriptedFollower answers each follow read with the next scripted page and
// records the method, cursor and wait of every read.
type scriptedFollower struct {
	pages []api.WorkObservation
	reads []followRead
}

type followRead struct {
	method string
	after  string
	waitMS int64
}

func (f *scriptedFollower) next(method string, after string, waitMS int64) (api.WorkObservation, error) {
	f.reads = append(f.reads, followRead{method, after, waitMS})
	if len(f.pages) == 0 {
		return api.WorkObservation{}, errors.New("no scripted page left")
	}
	page := f.pages[0]
	f.pages = f.pages[1:]
	return page, nil
}

func (f *scriptedFollower) FollowJob(_ context.Context, _ api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f.next("FollowJob", after, waitMS)
}

func (f *scriptedFollower) FollowWork(_ context.Context, _ api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f.next("FollowWork", after, waitMS)
}

func changed(next string, state api.WorkState, done int64) api.WorkObservation {
	return api.WorkObservation{Outcome: api.WorkObservationOutcomeChanged, Next: next, Mechanism: api.WorkObservationMechanismNative,
		Snapshot: &api.OperationSnapshot{Receipt: api.Receipt{OperationID: "op"}, State: state, Progress: api.WorkProgress{Done: done, Total: 3}}}
}

func testWaiting(ctx context.Context) *waiting {
	return &waiting{ctx: ctx, signaled: context.Background(), stop: func() {}}
}

// WORK-FOLLOWED-BY-PUSH: a wait without progress reports follows the job's
// state with FollowJob, one read per change, each from the cursor the last
// read returned and waiting as long as the caller's budget allows.
func TestFollowReadsOncePerStateChange(t *testing.T) {
	budget := time.Until(testWaitDeadline(t))
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	f := &scriptedFollower{pages: []api.WorkObservation{
		changed("c1", api.WorkStatePending, 0),
		changed("c2", api.WorkStateRunning, 0),
		{Outcome: api.WorkObservationOutcomeUnchanged, Next: "c2", Mechanism: api.WorkObservationMechanismNative},
		changed("c3", api.WorkStateComplete, 3),
	}}
	snapshot, err := follow(testWaiting(ctx), "jobs wait", f, api.RequestIdentity{Key: "k", HistoryEpoch: "e"}, nil)
	if err != nil || snapshot == nil || snapshot.State != api.WorkStateComplete {
		t.Fatal(snapshot, err)
	}
	wantAfter := []string{"", "c1", "c2", "c2"}
	if len(f.reads) != len(wantAfter) {
		t.Fatalf("reads %+v, want one per change plus one unchanged", f.reads)
	}
	for i, read := range f.reads {
		if read.method != "FollowJob" || read.after != wantAfter[i] {
			t.Fatalf("read %d: %+v, want FollowJob after %q", i, read, wantAfter[i])
		}
		if read.waitMS <= 0 || read.waitMS > 30000 || time.Duration(read.waitMS)*time.Millisecond > budget {
			t.Fatalf("read %d waits %d ms outside the caller's budget %v", i, read.waitMS, budget)
		}
	}
}

// A wait that reports progress follows every change with FollowWork and
// reports each one once.
func TestFollowWithReportFollowsProgress(t *testing.T) {
	f := &scriptedFollower{pages: []api.WorkObservation{
		changed("c1", api.WorkStateRunning, 1),
		changed("c2", api.WorkStateRunning, 2),
		changed("c3", api.WorkStateComplete, 3),
	}}
	var reported []int64
	_, err := follow(testWaiting(t.Context()), "jobs wait", f, api.RequestIdentity{Key: "k", HistoryEpoch: "e"}, func(s *api.OperationSnapshot) error {
		reported = append(reported, s.Progress.Done)
		return nil
	})
	if err != nil || len(f.reads) != 3 || len(reported) != 3 || reported[0] != 1 || reported[2] != 3 {
		t.Fatal(err, f.reads, reported)
	}
	for _, read := range f.reads {
		if read.method != "FollowWork" || read.waitMS != 30000 {
			t.Fatalf("%+v, want FollowWork waiting 30000 ms without a deadline", read)
		}
	}
}

// A runtime restart (gap) restarts from a fresh read; a runtime that
// predates the follow read refuses with unsupported and never polls.
func TestFollowRestartsOnGapAndRefusesUnsupported(t *testing.T) {
	f := &scriptedFollower{pages: []api.WorkObservation{
		changed("c1", api.WorkStateRunning, 0),
		{Outcome: api.WorkObservationOutcomeGap, Next: "c1", Mechanism: api.WorkObservationMechanismNative},
		changed("d1", api.WorkStateCancelled, 0),
	}}
	snapshot, err := follow(testWaiting(t.Context()), "jobs wait", f, api.RequestIdentity{Key: "k", HistoryEpoch: "e"}, nil)
	if err != nil || snapshot.State != api.WorkStateCancelled || len(f.reads) != 3 || f.reads[2].after != "" {
		t.Fatal(snapshot, err, f.reads)
	}
	f = &scriptedFollower{pages: []api.WorkObservation{{Outcome: api.WorkObservationOutcomeUnsupported, Mechanism: api.WorkObservationMechanismPolled}}}
	_, err = follow(testWaiting(t.Context()), "jobs wait", f, api.RequestIdentity{Key: "k", HistoryEpoch: "e"}, nil)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitRefusedCall || len(f.reads) != 1 {
		t.Fatal(err, f.reads)
	}
}

// The budget ending between reads ends the wait with the work still
// running (exit 6), without another read.
func TestFollowEndsWhenTheBudgetEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	f := &scriptedFollower{pages: []api.WorkObservation{changed("c1", api.WorkStateRunning, 0)}}
	w := testWaiting(ctx)
	read := f.FollowJob
	follower := followerFunc(func(c context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
		page, err := read(c, id, after, waitMS)
		cancel()
		return page, err
	})
	_, err := follow(w, "jobs wait", follower, api.RequestIdentity{Key: "k", HistoryEpoch: "e"}, nil)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitWaiting || len(f.reads) != 1 {
		t.Fatal(err, f.reads)
	}
}

type followerFunc func(context.Context, api.RequestIdentity, string, int64) (api.WorkObservation, error)

func (f followerFunc) FollowJob(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f(ctx, id, after, waitMS)
}

func (f followerFunc) FollowWork(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f(ctx, id, after, waitMS)
}
