package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	core "github.com/openabstractions/abstraction-facade/go-core/bootstrap"
)

// TestPanelRuntimeCheckStartsTheRuntimeOnce sends the Panel page's checks to
// the guarded /runtime route while the runtime is down. Concurrent POSTs
// start it once, a GET only reads, a request without the Panel key starts
// nothing, and a failed start's reason reaches the next answer.
func TestPanelRuntimeCheckStartsTheRuntimeOnce(t *testing.T) {
	previousReading, previousActivate := panelReadiness, panelActivate
	t.Cleanup(func() {
		panelReadiness, panelActivate, panelRuntimeStarts = previousReading, previousActivate, runtimeStarts{}
	})
	panelRuntimeStarts = runtimeStarts{}
	panelReadiness = func(context.Context) readinessView { return readinessView{Error: "open pipe: not found"} }
	release := make(chan struct{})
	var starts atomic.Int32
	panelActivate = func(context.Context) error {
		starts.Add(1)
		<-release
		return fmt.Errorf("start: %w", core.ErrUpgradeInProgress)
	}
	handler := guard("key", serveReadiness)
	call := func(method, key string) (int, readinessView) {
		request := httptest.NewRequest(method, "/runtime", nil)
		if key != "" {
			request.Header.Set("X-Panel-Key", key)
		}
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		var view readinessView
		if recorder.Code == http.StatusOK {
			if err := json.NewDecoder(recorder.Body).Decode(&view); err != nil {
				t.Fatal(err)
			}
		}
		return recorder.Code, view
	}
	if code, _ := call(http.MethodPost, ""); code != http.StatusForbidden || starts.Load() != 0 {
		t.Fatalf("a POST without the Panel key answered %d and started %d times", code, starts.Load())
	}
	if code, _ := call(http.MethodGet, "key"); code != http.StatusOK || starts.Load() != 0 {
		t.Fatalf("a GET answered %d and started %d times", code, starts.Load())
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, view := call(http.MethodPost, "key"); code != http.StatusOK || view.Start != "" {
				t.Errorf("a POST during the start answered %d with reason %q", code, view.Start)
			}
		}()
	}
	wg.Wait()
	panelRuntimeStarts.mu.Lock()
	done := panelRuntimeStarts.done
	panelRuntimeStarts.mu.Unlock()
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), testWait(t))
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the start did not end")
	}
	if starts.Load() != 1 {
		t.Fatalf("concurrent checks started the runtime %d times", starts.Load())
	}
	if _, view := call(http.MethodGet, "key"); !strings.Contains(view.Start, "installer is updating") {
		t.Fatalf("the failed start's reason is missing: %q", view.Start)
	}
}

// Only an installer that holds the start back puts a sentence under the
// banner. Every other failure stays in the log, and the page keeps its
// "still not running" line.
func TestPanelRuntimeStartShowsOnlyTheInstallerSentence(t *testing.T) {
	if got := runtimeStartReason(fmt.Errorf("start: %w", core.ErrUpgradeInProgress)); !strings.Contains(got, "installer is updating") {
		t.Fatalf("the installer's hold reads %q", got)
	}
	removal := fmt.Errorf("start: %w: %w", core.ErrRemovalInProgress, core.ErrUpgradeInProgress)
	if got := runtimeStartReason(removal); got != "An installer is removing OpenAbstractions." {
		t.Fatalf("a removal reads %q", got)
	}
	if got := runtimeStartReason(errors.New("bootstrap: openabstractions start exited 2: no such file")); got != "" {
		t.Fatalf("a raw start failure reaches the page: %q", got)
	}
}

// The reason of an earlier failed start leaves the answer once the runtime
// answers.
func TestPanelRuntimeStartReasonEndsOnceTheRuntimeAnswers(t *testing.T) {
	previousReading := panelReadiness
	t.Cleanup(func() { panelReadiness, panelRuntimeStarts = previousReading, runtimeStarts{} })
	panelRuntimeStarts = runtimeStarts{failed: runtimeStartReason(fmt.Errorf("start: %w", core.ErrUpgradeInProgress))}
	panelReadiness = func(context.Context) readinessView { return readinessView{} }
	recorder := httptest.NewRecorder()
	serveReadiness(recorder, httptest.NewRequest(http.MethodGet, "/runtime", nil))
	var view readinessView
	if err := json.NewDecoder(recorder.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	if view.Start != "" || panelRuntimeStarts.reason() != "" {
		t.Fatalf("the answering runtime still shows %q", view.Start)
	}
}
