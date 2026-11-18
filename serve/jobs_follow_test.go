package main

import (
	"bytes"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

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
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitRefusedCall || len(f.reads) != 1 {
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
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitWaiting || len(f.reads) != 1 {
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

// restartingFollower passes reads to the runtime's client. The first read
// after the download starts is in flight when the runtime stops, so its
// connection closes under it; the runtime then starts again.
type restartingFollower struct {
	jobs    operationsFollower
	started <-chan struct{}
	restart func()
	done    bool
}

func (f *restartingFollower) read(ctx context.Context, id api.RequestIdentity, after string, waitMS int64,
	call func(operationsFollower, context.Context, api.RequestIdentity, string, int64) (api.WorkObservation, error)) (api.WorkObservation, error) {
	if f.done || after == "" {
		return call(f.jobs, ctx, id, after, waitMS)
	}
	type answer struct {
		page api.WorkObservation
		err  error
	}
	answered := make(chan answer, 1)
	go func() { page, err := call(f.jobs, ctx, id, after, waitMS); answered <- answer{page, err} }()
	select {
	case a := <-answered:
		return a.page, a.err
	case <-f.started:
	}
	f.done = true
	f.restart()
	a := <-answered
	if a.err == nil {
		return api.WorkObservation{}, errors.New("the follow read outlived the runtime it read from")
	}
	return a.page, a.err
}

func (f *restartingFollower) FollowJob(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f.read(ctx, id, after, waitMS, operationsFollower.FollowJob)
}

func (f *restartingFollower) FollowWork(ctx context.Context, id api.RequestIdentity, after string, waitMS int64) (api.WorkObservation, error) {
	return f.read(ctx, id, after, waitMS, operationsFollower.FollowWork)
}

// A wait that loses its connection mid-download, through the real runtime
// start, registry and job schema, reads again after the runtime comes back
// and prints the job's final state.
func TestJobsWaitOutlivesALostConnection(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	body := bytes.Repeat([]byte("follow fixture\n"), 8192)
	started := make(chan struct{})
	var first sync.Once
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opened := false
		first.Do(func() { opened = true })
		if opened {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			//unchecked: the runtime stopping is what this response waits for
			_, _ = w.Write(body[:4096])
			w.(http.Flusher).Flush()
			close(started)
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "model", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(origin.Close)
	options, _ := isolatedRuntime(t)
	stop := startGroupRuntime(t, options)
	jobs := groupJobs(t, options.endpoint)
	ctx, cancel := context.WithDeadline(t.Context(), testWaitDeadline(t))
	defer cancel()
	window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	member := downloadMember(t, window.HistoryEpoch, "follow/model", origin.URL+"/model", body)
	accepted, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).Submit(member.Submission)
	if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted {
		t.Fatalf("submit: %+v %v", accepted, err)
	}
	follower := &restartingFollower{jobs: operationsFollower{jobs}, started: started, restart: func() {
		stop()
		stop = startGroupRuntime(t, options)
	}}
	var printed bytes.Buffer
	snapshot, err := follow(testWaiting(ctx), "jobs wait", follower, member.Submission.Identity, func(s *api.OperationSnapshot) error {
		_, err := fmt.Fprintf(&printed, "%-10s %d / %d\n", s.State, s.Progress.Done, s.Progress.Total)
		return err
	})
	if err != nil || snapshot == nil || snapshot.State != api.WorkStateComplete || !follower.done {
		t.Fatalf("wait across a restart: %+v %v (restarted %v)\n%s", snapshot, err, follower.done, printed.String())
	}
	if !strings.Contains(printed.String(), "complete") {
		t.Fatalf("the final state was not printed:\n%s", printed.String())
	}
}
