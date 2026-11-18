package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
)

// observedRuntime hosts a real application Book whose operator admits this
// test process, and asks one question in it.
func observedRuntime(t *testing.T, request string) (*asks.Book, string) {
	t.Helper()
	var allow atomic.Bool
	allow.Store(true)
	book := panelQuestionRuntime(t, &allow)
	return book, askObserved(t, book, request)
}

// askObserved asks about a program named after request. The Book joins a
// request with the same scope, key and slots to the pending occurrence, so
// each request names its own program.
func askObserved(t *testing.T, book *asks.Book, request string) string {
	t.Helper()
	record, _, err := book.AskApplicationFrom("runtime-scope", "OpenAbstractions", request, asks.ConnectKey,
		map[string]string{"program": `C:\Apps\` + request + `.exe`, "title": request, "name": request,
			"requests": "Ask you questions", "purposes": "Ask you questions: To check with you"}, listen.Seen{}, asks.Publisher{})
	if err != nil || record.ID == "" {
		t.Fatal(record, err)
	}
	return record.ID
}

// awaitObservation returns once an operator observation waits on book's
// change gate.
func awaitObservation(t *testing.T, book *asks.Book) {
	t.Helper()
	for book.ChangeGate().Waiting() == 0 {
		if t.Context().Err() != nil {
			t.Fatal("no observation started waiting")
		}
		time.Sleep(time.Millisecond)
	}
}

// Ruling 49.7: a wait for the person's answer follows the asks operator's
// Observe from the real runtime. It wakes on the answer, returns at once for
// a question already answered, and ends with the caller's context.
func TestAwaitQuestionAnswerFollowsTheOperatorObserve(t *testing.T) {
	book, id := observedRuntime(t, "observe-answer")
	done := make(chan error, 1)
	go func() { done <- awaitPanelQuestionAnswer(t.Context(), id) }()
	awaitObservation(t, book)
	if _, outcome, err := book.AnswerApplication(id, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if err := <-done; err != nil {
		t.Fatal("the answer did not end the wait:", err)
	}
	if err := awaitPanelQuestionAnswer(t.Context(), id); err != nil {
		t.Fatal("an answered question kept the wait open:", err)
	}
	if err := awaitPanelQuestionAnswer(t.Context(), ""); err == nil {
		t.Fatal("a wait without a question id was accepted")
	}

	pending := askObserved(t, book, "observe-cancel")
	ctx, cancel := context.WithCancel(t.Context())
	go func() { done <- awaitPanelQuestionAnswer(ctx, pending) }()
	awaitObservation(t, book)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled wait for a pending question returned nil")
	}
}

// The sidebar badge counts the waiting questions at once, then each request
// with the returned cursor waits until the operator reports a change. A wait
// that ends with none returns the same cursor and no count.
func TestPanelBadgeFollowsTheOperatorObserve(t *testing.T) {
	const key = "badge-test-key"
	book, _ := observedRuntime(t, "badge-first")
	handler := (&servicePanel{}).handler(key)
	get := func(query url.Values) navBadge {
		req := httptest.NewRequest("GET", "/panel/badge.json?"+query.Encode(), nil)
		req.Host = "127.0.0.1"
		req.Header.Set("X-Panel-Key", key)
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, req)
		var seen navBadge
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &seen) != nil || seen.ID != navBadgeID {
			t.Fatalf("badge.json: %d %s", got.Code, got.Body.String())
		}
		return seen
	}
	present := get(url.Values{})
	if present.Badge == nil || *present.Badge != 1 || present.Cursor == "" {
		t.Fatalf("present %+v", present)
	}
	wait := observeWaitMS(t.Context())
	replies := make(chan navBadge, 1)
	go func() {
		replies <- get(url.Values{"cursor": {present.Cursor}, "wait_ms": {strconv.FormatInt(wait, 10)}})
	}()
	awaitObservation(t, book)
	askObserved(t, book, "badge-second")
	changed := <-replies
	if changed.Badge == nil || *changed.Badge != 2 || changed.Cursor == "" || changed.Cursor == present.Cursor {
		t.Fatalf("after an admission %+v", changed)
	}
	quiet := get(url.Values{"cursor": {changed.Cursor}, "wait_ms": {"1"}})
	if quiet.Badge != nil || quiet.Cursor != changed.Cursor {
		t.Fatalf("a wait with no change %+v", quiet)
	}
}
