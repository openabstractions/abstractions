package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"syscall"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// panelWindowRequest is one request of a native Panel window to its own
// routes, keyed as the page sends it.
func panelWindowRequest(ctx context.Context, resources *panelResources, key, method, path string, body any) panelResourceResponse {
	h := http.Header{}
	h.Set("X-Panel-Key", key)
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
		h.Set("Content-Type", "application/json")
	}
	return resources.serve(ctx, panelResourceRequest{Method: method, URL: testResourceOrigin + path, Header: h, Body: data})
}

// The person clicks Allow on the Permissions page twice while the runtime's
// save is held, and the window closes before the runtime answers. The click
// runs to its end once: one answer, one save, and both clicks report it
// saved. A page opened again while the click runs shows the runtime's state.
func TestAPanelClickOutlivesItsWindowAndRunsOnce(t *testing.T) {
	operator := panelTypedFixture(t)
	saving := make(chan struct{})
	gate := make(chan struct{})
	var once sync.Once
	rules := &fakePermissionRules{onApply: func() {
		once.Do(func() { close(saving) })
		<-gate
	}}
	permissionsRules = func() grants.PermissionRuleOperator { return rules }
	key := "test-key"
	resources := newPanelResources(testResourceOrigin, (&servicePanel{}).routes(key))
	record := operator.details.Question.Question.Record
	click := permissionAction{ID: record.ID, Option: "allow", Digest: operator.details.EffectDigest}

	window, closeWindow := context.WithCancel(t.Context())
	answers := make(chan panelResourceResponse, 2)
	for range 2 {
		go func() {
			answers <- panelWindowRequest(window, resources, key, http.MethodPost, "/rights/requests", click)
		}()
	}
	<-saving
	closeWindow()

	reopened := panelWindowRequest(t.Context(), resources, key, http.MethodGet, "/rights/requests", nil)
	if page := decodePanel[permissionsPage](t, reopened.Status, reopened.Body); page.Outcome != "page" || len(page.Requests) != 0 {
		t.Fatalf("the reopened page must show the recorded answer: %+v", page)
	}
	close(gate)
	answered := 0
	for range 2 {
		out := <-answers
		if out.Aborted {
			continue
		}
		answered++
		if result := decodePanel[permissionAnswerResult](t, out.Status, out.Body); result.Outcome != "answered" || result.Message != "Allowed. The app may try again." {
			t.Fatalf("the click must end saved: %+v", result)
		}
	}
	if answered == 0 {
		t.Fatal("no click answered")
	}
	waitPanelClicks()
	if len(operator.answers) != 1 || len(rules.applied) != 1 {
		t.Fatalf("the click ran more than once or not to its end: answers=%v applied=%v", operator.answers, rules.applied)
	}
}

// The person clicks Allow on the Permissions page; the runtime holds the
// answer until the window closed and then replies "unavailable". The click
// waits for the runtime, sends the Allow again and reports it saved only
// once it is.
func TestAPermissionsPageAllowIsSentAgainUntilSaved(t *testing.T) {
	operator := panelTypedFixture(t)
	gate := make(chan struct{})
	late := &unavailableOncePermissions{fakePermissionOperator: operator, release: gate}
	permissionsOperator = func(context.Context) (presenterPermissionOperator, error) { return late, nil }
	rules := &fakePermissionRules{}
	permissionsRules = func() grants.PermissionRuleOperator { return rules }
	key := "test-key"
	resources := newPanelResources(testResourceOrigin, (&servicePanel{}).routes(key))
	record := operator.details.Question.Question.Record
	click := permissionAction{ID: record.ID, Option: "allow", Digest: operator.details.EffectDigest}
	window, closeWindow := context.WithCancel(t.Context())
	answer := make(chan panelResourceResponse, 1)
	go func() {
		answer <- panelWindowRequest(window, resources, key, http.MethodPost, "/rights/requests", click)
	}()
	closeWindow()
	close(gate)
	out := <-answer
	if result := decodePanel[permissionAnswerResult](t, out.Status, out.Body); result.Outcome != "answered" || result.Message != "Allowed. The app may try again." {
		t.Fatalf("the Allow must end saved: %+v", result)
	}
	if len(operator.answers) != 1 || len(rules.applied) != 1 {
		t.Fatalf("answers=%v applied=%v", operator.answers, rules.applied)
	}
}

// Turn off, Turn on and Turn off again on one address, each still running:
// the third runs on its own, and a fourth equal to the third joins it.
func TestAPanelClickJoinsOnlyTheLatestEqualClick(t *testing.T) {
	joining := make(chan struct{})
	j := panelJoin{joined: func() { close(joining) }}
	route := "POST " + testResourceOrigin + "/switch"
	gates := map[string]chan struct{}{}
	var mu sync.Mutex
	runs := []string{}
	start := func(name, body string, started chan<- struct{}) <-chan panelResourceResponse {
		gate := make(chan struct{})
		gates[name] = gate
		out := make(chan panelResourceResponse, 1)
		go func() {
			out <- j.do(t.Context(), http.MethodPost, route, route+"\x00"+body, func() panelResourceResponse {
				mu.Lock()
				runs = append(runs, name)
				mu.Unlock()
				close(started)
				<-gate
				return panelResourceResponse{Status: http.StatusOK, Body: []byte(name)}
			})
		}()
		return out
	}
	begun := func(name, body string) <-chan panelResourceResponse {
		started := make(chan struct{})
		out := start(name, body, started)
		<-started
		return out
	}
	off1 := begun("off1", "off")
	on := begun("on", "on")
	off3 := begun("off3", "off")
	// The fourth equal click joins the third: it starts no run of its own.
	off4 := make(chan panelResourceResponse, 1)
	go func() {
		off4 <- j.do(t.Context(), http.MethodPost, route, route+"\x00off", func() panelResourceResponse {
			t.Error("the fourth click ran although the third equal one was running")
			return panelResourceResponse{}
		})
	}()
	<-joining
	for _, name := range []string{"off3", "on", "off1"} {
		close(gates[name])
	}
	for name, out := range map[string]<-chan panelResourceResponse{"off1": off1, "on": on, "off3": off3, "off4": off4} {
		want := name
		if name == "off4" {
			want = "off3"
		}
		if got := string((<-out).Body); got != want {
			t.Fatalf("%s got the answer of %s", name, got)
		}
	}
	if len(runs) != 3 {
		t.Fatalf("runs=%v", runs)
	}
}

// cutOffPermissions loses the reply to the first answer, as when the runtime
// ends during the call.
type cutOffPermissions struct{ *fakePermissionOperator }

func (o cutOffPermissions) AnswerPermissionIfPendingContext(context.Context, string, string) (askclient.OperatorDecision, error) {
	return askclient.OperatorDecision{}, io.ErrUnexpectedEOF
}

// The runtime ends while the person's Allow from the Permissions page is on
// its way and does not come back. The click ends, so the Panel process
// waits for no click after its window closed.
func TestAPanelClickEndsWhenTheRuntimeEnds(t *testing.T) {
	operator := panelTypedFixture(t)
	var mu sync.Mutex
	resolved := 0
	permissionsOperator = func(context.Context) (presenterPermissionOperator, error) {
		mu.Lock()
		defer mu.Unlock()
		resolved++
		if resolved > 1 {
			return nil, syscall.Errno(2)
		}
		return cutOffPermissions{operator}, nil
	}
	permissionsRules = func() grants.PermissionRuleOperator { return &fakePermissionRules{} }
	key := "test-key"
	resources := newPanelResources(testResourceOrigin, (&servicePanel{}).routes(key))
	record := operator.details.Question.Question.Record
	click := permissionAction{ID: record.ID, Option: "allow", Digest: operator.details.EffectDigest}
	window, closeWindow := context.WithCancel(t.Context())
	closeWindow()
	out := panelWindowRequest(window, resources, key, http.MethodPost, "/rights/requests", click)
	if out.Status != http.StatusServiceUnavailable {
		t.Fatalf("the click must end with the runtime: %d %s", out.Status, out.Body)
	}
	waitPanelClicks()
}

// A read joined to an equal one whose page went away is still wanted: it
// makes its own request and gets its own answer, not the first one's abort.
func TestAJoinedReadWhoseFirstPageWentAwayMakesItsOwnRequest(t *testing.T) {
	joining := make(chan struct{})
	j := panelJoin{joined: func() { close(joining) }}
	route := "POST " + testResourceOrigin + "/read"
	key := route + "\x00same"
	firstPage, leave := context.WithCancel(t.Context())
	first := make(chan panelResourceResponse, 1)
	started := make(chan struct{})
	go func() {
		first <- j.do(firstPage, http.MethodPost, route, key, func() panelResourceResponse {
			close(started)
			<-firstPage.Done()
			return panelResourceResponse{Aborted: true}
		})
	}()
	<-started
	second := make(chan panelResourceResponse, 1)
	go func() {
		second <- j.do(t.Context(), http.MethodPost, route, key, func() panelResourceResponse {
			return panelResourceResponse{Status: http.StatusOK, Body: []byte("own")}
		})
	}()
	<-joining
	leave()
	if out := <-first; !out.Aborted {
		t.Fatalf("the first read outlived its page: %+v", out)
	}
	if out := <-second; out.Aborted || string(out.Body) != "own" {
		t.Fatalf("the second read got %+v, want its own answer", out)
	}
}
