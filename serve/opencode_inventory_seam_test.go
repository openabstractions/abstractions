package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

// inventorySeamServers answers as an Ollama and as a hosted service on loopback.
type inventorySeamServers struct {
	mu     sync.Mutex
	hosted []string
}

func (s *inventorySeamServers) set(models []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosted = models
}

func (s *inventorySeamServers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/models":
		s.mu.Lock()
		rows := make([]string, len(s.hosted))
		for i, model := range s.hosted {
			rows[i] = fmt.Sprintf(`{"id":%q,"context_length":1048576}`, model)
		}
		s.mu.Unlock()
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
	case "/api/tags":
		io.WriteString(w, `{"models":[{"name":"small:1b"}]}`)
	case "/api/ps":
		io.WriteString(w, `{"models":[]}`)
	case "/api/show":
		io.WriteString(w, `{"capabilities":["completion"],"model_info":{"general.architecture":"qwen3","qwen3.context_length":40960},"parameters":"num_ctx 16384"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestOpenCodePluginFollowsTheRealRouter: the OpenCode plugin reads Offer,
// ObserveOffer and Models from a real router service that counts a local and a
// hosted server.
func TestOpenCodePluginFollowsTheRealRouter(t *testing.T) {
	if err := identity.CanEver(router.Bound); err != nil {
		t.Skip(err)
	}
	provider := stageOpenCodeProvider(t)
	servers := &inventorySeamServers{hosted: []string{"deepseek-flash"}}
	upstream := httptest.NewServer(servers)
	defer upstream.Close()
	local := router.Ollama(upstream.URL)
	local.DeclareModel("small:1b", nil, &router.ReasoningControl{Kind: router.ReasoningEffortField,
		Values: map[string]string{"none": "none", "high": "high"}, Default: "high"})
	hosted := router.NewHosted("deepseek", upstream.URL+"/v1", router.WireOpenAICompatible, "")
	for _, model := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		hosted.DeclareModel(model, nil, &router.ReasoningControl{Kind: router.ReasoningEffortField,
			Values: map[string]string{"none": "none", "low": "low", "medium": "high", "high": "high"}, Default: "high"})
	}
	routes := router.New(local, hosted)
	routes.Survey()
	offers, _, err := routes.Offer(router.Request{Placement: router.PlacementAny, Reserve: 4096})
	if err != nil || len(offers) != 2 {
		t.Fatalf("the router offers %+v, %v; want the local and the hosted model", offers, err)
	}

	endpoint := fullEndpoint(t, "opencode-inventory-seam")
	service, err := routerservice.Listen(endpoint, routes)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnablePolicy(func(context.Context, *identity.Peer, string, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	served := make(chan error, 1)
	go func() { served <- service.Serve(ctx) }()
	defer func() { cancel(); <-served }()

	frames := listen.FrameClient{Endpoint: endpoint}
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil && r.URL.Path == "/models" {
			servers.set(strings.Split(string(body), ","))
			err = routes.SurveyContext(r.Context())
			body = nil
		} else if err == nil {
			body, err = frames.ExchangeFrameContext(r.Context(), body)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Write(body)
	}))
	defer bridge.Close()

	root := filepath.Dir(provider)
	command := exec.CommandContext(ctx, "node", "--import", "./runtime-isolation.mjs", "--test", filepath.Join("test", "router-seam.test.mjs"))
	command.Dir = root
	command.Env = append(os.Environ(), "OA_ROUTER_SEAM="+bridge.URL)
	out, err := command.CombinedOutput()
	if err != nil || strings.Contains(string(out), "# SKIP") {
		t.Fatalf("OpenCode plugin on the real router: %v\n%s", err, out)
	}
}
