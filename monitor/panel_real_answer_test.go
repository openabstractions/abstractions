package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// Each row runs its page's own script against the answer the runtime's
// code sends: the real handler where it reads through a replaceable seam,
// the handler's own encoding of the runtime's type elsewhere.
func TestFourPanelRowsShowTheRuntimeAnswer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	savedLogs, savedInventory := storageReadLogUsage, storageRemovalInventoryTransport
	t.Cleanup(func() { storageReadLogUsage, storageRemovalInventoryTransport = savedLogs, savedInventory })
	storageReadLogUsage = func(context.Context) (logwire.HistoryUsageResult, error) {
		return logwire.HistoryUsageResult{Outcome: logwire.HistoryUsageOutcomeAvailable, Usage: &logwire.HistoryUsage{RetainedBytes: 2048}}, nil
	}
	storageRemovalInventoryTransport = func(context.Context) (listen.FrameClient, error) {
		return listen.FrameClient{}, errors.New("inventory not resolved: unavailable")
	}
	real := (&servicePanel{}).handler("test-key")
	mux := http.NewServeMux()
	mux.HandleFunc("/registry/view", func(w http.ResponseWriter, r *http.Request) {
		panelJSON(w, registryView{
			Hosts:     iclient.HostList{Outcome: iwire.ListOutcomePage, Hosts: []iclient.HostState{}},
			Providers: fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Declarations: []fwire.DeclarationState{}},
			Remote:    []rclient.HostState{{Host: "lab/openrouter", Domain: "lab", Hosted: true, Wire: "openai-compatible", Profiles: []string{"chat"}, Up: true}},
			Titles:    map[string]string{}, Paired: true,
		})
	})
	mux.HandleFunc("/inference/gateway", func(w http.ResponseWriter, r *http.Request) {
		panelJSON(w, iclient.GatewayState{Outcome: iwire.ListOutcomePage, Revision: "r1"})
	})
	mux.Handle("/", real)
	server := httptest.NewServer(mux)
	defer server.Close()

	pages := panelPages()
	type testCase struct {
		Name     string   `json:"name"`
		Fragment string   `json:"fragment"`
		Run      string   `json:"run"`
		IDs      []string `json:"ids"`
	}
	cases := []testCase{
		{"remote", pages["registry"], "read()", []string{"remote"}},
		{"logs", pages["storage"], "storageLogs()", []string{"storage-size-logs"}},
		{"removable", pages["storage"], "storageCandidates()", []string{"storage-models-status"}},
		{"gateway", pages["credentials"], "readGateway()", []string{"connect-gateway-status"}},
	}
	raw, err := json.Marshal(struct {
		Base  string     `json:"base"`
		Key   string     `json:"key"`
		Cases []testCase `json:"cases"`
	}{server.URL, "test-key", cases})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), node, "panel_real_answer_test.js", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	shown := map[string]map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		name, rest, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "case "), " ")
		if !ok || !strings.HasPrefix(line, "case ") {
			continue
		}
		texts := map[string]string{}
		if err := json.Unmarshal([]byte(rest), &texts); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		shown[name] = texts
	}
	for _, want := range []struct{ name, id, contains, absent string }{
		{"remote", "remote", "lab/openrouter", "Not reachable"},
		{"logs", "storage-size-logs", "2 KB", "Size unavailable"},
		{"removable", "storage-models-status", "could not be read", "No model files"},
		{"gateway", "connect-gateway-status", "under Services", "Providers"},
	} {
		got, ok := shown[want.name][want.id]
		if !ok || !strings.Contains(got, want.contains) || strings.Contains(got, want.absent) {
			t.Errorf("%s: #%s shows %q, want %q and no %q\n%s", want.name, want.id, got, want.contains, want.absent, out)
		}
	}
}
