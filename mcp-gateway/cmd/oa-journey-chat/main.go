// Command oa-journey-chat is the journey suite's stand-in model host
// (release/testing/journeys.py, J-MODELS). It serves the native chat@1 leaf a
// model host serves and states one loaded model on Describe, the way the
// model host's llama.cpp residency reaches the router. It runs no model: its
// router reads one chat engine on 127.0.0.1 that answers every request with
// one fixed reply.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-inference/go/service"
	router "github.com/openabstractions/abstraction-router/go"
)

func main() {
	endpoint := flag.String("endpoint", "", "native provider endpoint the runtime names")
	runtimeProgram := flag.String("runtime", "", "absolute path of the OA runtime executable that may call this host")
	loaded := flag.String("loaded", "journey-chat-small", "comma-separated model names this host reports as loaded")
	owner := flag.String("provider", "journey-chat", "the provider name the host was declared under; it owns the host's chat history")
	flag.Parse()
	if *endpoint == "" || *runtimeProgram == "" {
		fmt.Fprintln(os.Stderr, "oa-journey-chat: -endpoint and -runtime are required")
		os.Exit(2)
	}
	names := strings.Split(*loaded, ",")
	engine, err := listenChatEngine(names)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oa-journey-chat:", err)
		os.Exit(1)
	}
	defer engine.Close()
	provider, err := newProvider(engine.Addr().String(), *owner, names)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oa-journey-chat:", err)
		os.Exit(1)
	}
	leaf, err := service.ListenDesignatedLeaf(provider, inference.ExecutionThisComputer, *runtimeProgram)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oa-journey-chat:", err)
		os.Exit(1)
	}
	leaf.Residents = func() []string { return append([]string(nil), names...) }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = leaf.Serve(ctx)
	provider.Close()
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "oa-journey-chat:", err)
		os.Exit(1)
	}
}

// newProvider is the host's provider over its engine at addr. The engine
// speaks OpenAI chat completions and serves names, and the router routes a
// request to a model it serves. The host runs its engine itself, so the
// engine's address is its verified local route.
func newProvider(addr, owner string, names []string) (*inference.Provider, error) {
	host := router.OpenAICompatible(owner, "http://"+addr, "/v1", names)
	provider, err := inference.New(inference.Config{Router: router.New(host),
		LocalHTTP: func(_ context.Context, h *router.Host) (*http.Client, error) {
			if h.Name != owner {
				return nil, fmt.Errorf("oa-journey-chat runs no engine for %s", h.Name)
			}
			return &http.Client{Transport: http.DefaultTransport}, nil
		},
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "applied"
		}})
	if err != nil {
		return nil, err
	}
	// A designated leaf binds its chat history to its declared provider name;
	// without it every chat request ends as remote:history.
	if err := provider.BindChatV3LogicalOwner(owner); err != nil {
		provider.Close()
		return nil, err
	}
	return provider, nil
}

// listenChatEngine serves an OpenAI-compatible engine on 127.0.0.1:
// /v1/models lists names, and every chat completion streams the one reply
// "journey reply" and stops.
func listenChatEngine(names []string) (net.Listener, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	// The engine's own list shape: {"data":[{"id":...}]}.
	models := []map[string]string{}
	for _, name := range names {
		models = append(models, map[string]string{"id": name})
	}
	listed := map[string]any{"data": models}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listed)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"journey reply\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	go http.Serve(l, mux)
	return l, nil
}
