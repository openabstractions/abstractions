package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func TestOpenCodeConnectionPanelProjectsNativeOutcome(t *testing.T) {
	for _, outcome := range []string{"page", "connect_pending", "conflict"} {
		t.Run(outcome, func(t *testing.T) {
			mux := http.NewServeMux()
			calls := 0
			(&servicePanel{}).installedAgentConnectionRoutesWith(mux, "fixture", func(context.Context) (installedAgentConnectionView, error) {
				return installedAgentConnectionView{Outcome: "page", Revision: "held"}, nil
			}, func(ctx context.Context, revision string) (installedAgentConnectionView, error) {
				calls++
				if revision != "held" {
					t.Fatal(revision)
				}
				v := installedAgentConnectionView{Outcome: outcome, Registration: "absent"}
				if outcome == "page" {
					v.Registration, v.Owned = "saved", true
				}
				if outcome == "conflict" {
					return v, errors.New("changed")
				}
				return v, nil
			}, integrationUpdater{pending: func(context.Context) bool { return false }})
			if outcome == "page" {
				page := httptest.NewRecorder()
				mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/connections/opencode?k=fixture", nil))
				if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "OpenCode connection") ||
					!strings.Contains(page.Body.String(), `agentHost="opencode"`) {
					t.Fatalf("installed connection page HTTP %d", page.Code)
				}
			}
			r := httptest.NewRequest(http.MethodPost, "/connections/opencode/connect", strings.NewReader(`{"revision":"held"}`))
			r.Header.Set("X-Panel-Key", "fixture")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			var v installedAgentConnectionView
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Outcome != outcome || v.Owned != (outcome == "page") || calls != 1 {
				t.Fatalf("%d %s calls=%d", w.Code, w.Body, calls)
			}
		})
	}
}

func TestOpenCodeConnectionPanelOffersIntegrationUpdate(t *testing.T) {
	mux := http.NewServeMux()
	pending, updates := true, 0
	(&servicePanel{}).installedAgentConnectionRoutesWith(mux, "fixture", func(context.Context) (installedAgentConnectionView, error) {
		return installedAgentConnectionView{Outcome: "page", Revision: "held"}, nil
	}, nil, integrationUpdater{
		pending: func(context.Context) bool { return pending },
		update:  func(context.Context) error { updates++; pending = false; return nil },
	})
	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/connections/opencode?k=fixture", nil))
	if !strings.Contains(page.Body.String(), "OpenCode needs an updated OpenAbstractions integration.") || !strings.Contains(page.Body.String(), `id="agent-integration-update"`) {
		t.Fatal("connection page has no integration update row")
	}
	read := func() installedAgentConnectionView {
		r := httptest.NewRequest(http.MethodGet, "/connections/opencode/state", nil)
		r.Header.Set("X-Panel-Key", "fixture")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var v installedAgentConnectionView
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("state %d %s", w.Code, w.Body)
		}
		return v
	}
	if !read().IntegrationUpdate {
		t.Fatal("state does not report the needed update")
	}
	r := httptest.NewRequest(http.MethodPost, "/connections/opencode/integration-update", strings.NewReader(`{}`))
	r.Header.Set("X-Panel-Key", "fixture")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 || updates != 1 || strings.Contains(w.Body.String(), "true") || read().IntegrationUpdate {
		t.Fatalf("update %d %s updates=%d", w.Code, w.Body, updates)
	}
}

// An update never replaces the integration of a running OpenCode: the
// first request reports waiting, and a waiting request updates after exit.
func TestOpenCodeIntegrationUpdateWaitsForRunningApp(t *testing.T) {
	mux := http.NewServeMux()
	running, updates := true, 0
	exited := make(chan struct{})
	(&servicePanel{}).installedAgentConnectionRoutesWith(mux, "fixture", nil, nil, integrationUpdater{
		pending: func(context.Context) bool { return updates == 0 },
		update: func(context.Context) error {
			if running {
				return setup.ErrDesktopIntegrationRunning
			}
			updates++
			return nil
		},
		wait: func(ctx context.Context) error { <-exited; running = false; return nil },
	})
	post := func(body string) map[string]any {
		r := httptest.NewRequest(http.MethodPost, "/connections/opencode/integration-update", strings.NewReader(body))
		r.Header.Set("X-Panel-Key", "fixture")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var reply map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return reply
	}
	if reply := post(`{}`); reply["outcome"] != "waiting" || updates != 0 {
		t.Fatalf("running app: %v updates=%d", reply, updates)
	}
	close(exited)
	if reply := post(`{"wait":true}`); reply["outcome"] != "updated" || reply["integration_update"] != false || updates != 1 {
		t.Fatalf("after exit: %v updates=%d", reply, updates)
	}
}
