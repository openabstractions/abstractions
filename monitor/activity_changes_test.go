package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	job "github.com/openabstractions/abstraction-job/go"
)

// activityFollower long-polls /activity/changes as the Activity page does:
// each answer is one request, and the next request sends its after token.
type activityFollower struct {
	calls   atomic.Int32
	answers chan activityChangesReply
}

func followActivityPage(t *testing.T, p *servicePanel, after string) *activityFollower {
	t.Helper()
	h := p.handler("test-key")
	f := &activityFollower{answers: make(chan activityChangesReply, 16)}
	// The follow ends with the test, before the runtime stops.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			f.calls.Add(1)
			body, _ := json.Marshal(map[string]any{"after": after, "wait_ms": 20000})
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/activity/changes", bytes.NewReader(body))
			r.Host = "127.0.0.1:8734"
			r.Header.Set("X-Panel-Key", "test-key")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var reply activityChangesReply
			if ctx.Err() != nil || w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
				return
			}
			f.answers <- reply
			after = reply.After
		}
	}()
	return f
}

// change makes one change and expects an answer naming every section of
// want, each section once, and no further answer while nothing else changes.
// Sources that wake together share one answer; one that wakes after the
// answer's settle span on a loaded computer brings the next.
func (f *activityFollower) change(t *testing.T, want []string, do func()) {
	t.Helper()
	// The follow request is waiting on its sources once it has been sent;
	// the change follows it.
	time.Sleep(300 * time.Millisecond)
	before := f.calls.Load()
	do()
	missing, answers := slices.Clone(want), int32(0)
	for len(missing) > 0 {
		select {
		case reply := <-f.answers:
			answers++
			left := slices.DeleteFunc(slices.Clone(missing), func(section string) bool { return slices.Contains(reply.Sections, section) })
			if len(left) == len(missing) {
				t.Fatalf("answer %d for one change names %v and none of %v", answers, reply.Sections, missing)
			}
			missing = left
		case <-time.After(testWait(t)):
			t.Fatalf("the change did not answer for %v", missing)
		}
	}
	select {
	case reply := <-f.answers:
		t.Fatalf("a further answer for one change: %v", reply.Sections)
	case <-time.After(500 * time.Millisecond):
	}
	if got := f.calls.Load() - before; got != answers {
		t.Fatalf("%d answers took %d long-polls", answers, got)
	}
}

// The Activity page's one long-poll answers once per change of the runtime's
// real job store, naming the sections it changed, and asks no read between
// changes; a write of the Panel's own installer-request record answers it
// too (architect ruling 2026-11-27).
func TestActivityChangesOneLongPollPerChange(t *testing.T) {
	own(t)
	root := unitsRuntime(t)
	p := newTestPanel(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ids := submitSetupInstall(t, ctx, "follow-model")
	h := p.handler("test-key")
	first := decodePanel[activityChangesReply](t, 200, panelRequest(t, h, "/activity/changes", map[string]any{"after": "", "wait_ms": 0}).Body.Bytes())
	for _, section := range []string{"account", "storage", "inventory", "app-requests"} {
		if !slices.Contains(first.Sections, section) {
			t.Fatalf("the first answer %v names no %s", first.Sections, section)
		}
	}
	cursors := decodeActivityToken(first.After)
	if cursors["account"] == "" || cursors["account"] == activityOff || cursors["inventory"] == "" || cursors["inventory"] == activityOff {
		t.Fatalf("the job inventories are not followed: %v", cursors)
	}
	store, err := job.NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	follower := followActivityPage(t, p, first.After)
	follower.change(t, []string{"account", "inventory"}, func() {
		if _, err := store.SetIntent(ids[1], job.WantPause, "activity-test"); err != nil {
			t.Fatal(err)
		}
	})
	log := applicationActivityLog{path: filepath.Join(t.TempDir(), "application-activity.json")}
	follower.change(t, []string{"app-requests"}, func() {
		log.add(applicationActivity{App: "Example", What: "Installed", Outcome: "kept"})
	})
}

// followActivity gathers the sources one change wakes into one answer, keeps
// the cursor of a wait it ended, and leaves a refused source out of later
// waits.
func TestFollowActivitySettlesAndKeepsCursors(t *testing.T) {
	wake := make(chan struct{})
	var refusedCalls atomic.Int32
	quick := activitySource{name: "quick", sections: []string{"a"}, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		if cursor == "" {
			return activityAnswer{next: "q1", changed: []string{"a"}}
		}
		select {
		case <-wake:
			return activityAnswer{next: "q2", changed: []string{"a"}}
		case <-ctx.Done():
			return activityAnswer{next: cursor}
		}
	}}
	together := activitySource{name: "together", sections: []string{"b"}, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		if cursor == "" {
			return activityAnswer{next: "t1", changed: []string{"b"}}
		}
		select {
		case <-wake:
			time.Sleep(10 * time.Millisecond)
			return activityAnswer{next: "t2", changed: []string{"b"}}
		case <-ctx.Done():
			return activityAnswer{next: cursor}
		}
	}}
	still := activitySource{name: "still", sections: []string{"c"}, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		if cursor == "" {
			return activityAnswer{next: "s1", changed: []string{"c"}}
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		return activityAnswer{next: cursor}
	}}
	refused := activitySource{name: "refused", sections: []string{"d"}, observe: func(context.Context, string, time.Duration) activityAnswer {
		refusedCalls.Add(1)
		return activityAnswer{off: true}
	}}
	sources := []activitySource{quick, together, still, refused}
	start := followActivity(t.Context(), sources, nil, 0)
	if !slices.Equal(start.Sections, []string{"a", "b", "c", "d"}) {
		t.Fatalf("start %v", start.Sections)
	}
	cursors := decodeActivityToken(start.After)
	if cursors["quick"] != "q1" || cursors["refused"] != activityOff {
		t.Fatalf("start cursors %v", cursors)
	}
	go func() { time.Sleep(50 * time.Millisecond); close(wake) }()
	next := followActivity(t.Context(), sources, cursors, 5*time.Second)
	if !slices.Equal(next.Sections, []string{"a", "b"}) {
		t.Fatalf("one change answered %v", next.Sections)
	}
	cursors = decodeActivityToken(next.After)
	if cursors["quick"] != "q2" || cursors["together"] != "t2" || cursors["still"] != "s1" || cursors["refused"] != activityOff {
		t.Fatalf("cursors after one change %v", cursors)
	}
	if refusedCalls.Load() != 1 {
		t.Fatalf("a refused source was asked %d times", refusedCalls.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	quiet := followActivity(ctx, []activitySource{still}, map[string]string{"still": "s1"}, 50*time.Millisecond)
	if len(quiet.Sections) != 0 || decodeActivityToken(quiet.After)["still"] != "s1" {
		t.Fatalf("a quiet wait %+v", quiet)
	}
}

// A source that failed rests for activityRetry, is then asked again, stays
// quiet while it still fails, and names its sections once it answers.
func TestFollowActivityRetriesAFailedSource(t *testing.T) {
	var healthy atomic.Bool
	var calls atomic.Int32
	flaky := activitySource{name: "flaky", sections: []string{"f"}, observe: func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		calls.Add(1)
		if !healthy.Load() {
			return activityFailed
		}
		return activityAnswer{next: "f1", changed: []string{"f"}}
	}}
	sources := []activitySource{flaky}
	start := followActivity(t.Context(), sources, nil, 0)
	failedAt := decodeActivityToken(start.After)["flaky"]
	if !slices.Equal(start.Sections, []string{"f"}) || !strings.HasPrefix(failedAt, activityOff) || failedAt == activityOff {
		t.Fatalf("a failed source at the start %+v", start)
	}
	resting := followActivity(t.Context(), sources, map[string]string{"flaky": failedAt}, 10*time.Millisecond)
	if len(resting.Sections) != 0 || calls.Load() != 1 || decodeActivityToken(resting.After)["flaky"] != failedAt {
		t.Fatalf("a resting source was asked: %+v after %d calls", resting, calls.Load())
	}
	due := activityOff + strconv.FormatInt(time.Now().Add(-activityRetry).UnixMilli(), 10)
	again := followActivity(t.Context(), sources, map[string]string{"flaky": due}, 10*time.Millisecond)
	if len(again.Sections) != 0 || calls.Load() != 2 || !strings.HasPrefix(decodeActivityToken(again.After)["flaky"], activityOff) {
		t.Fatalf("a second failure was not quiet: %+v after %d calls", again, calls.Load())
	}
	healthy.Store(true)
	recovered := followActivity(t.Context(), sources, map[string]string{"flaky": due}, 10*time.Millisecond)
	if !slices.Equal(recovered.Sections, []string{"f"}) || decodeActivityToken(recovered.After)["flaky"] != "f1" {
		t.Fatalf("a recovered source %+v", recovered)
	}
}
