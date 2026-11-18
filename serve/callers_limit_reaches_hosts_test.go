package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// limitProbe is a generated client's transport that records the remaining
// time each request carried to the host.
type limitProbe struct {
	client listen.FrameClient
	ctx    context.Context
	mu     sync.Mutex
	sent   []int64
}

func (p *limitProbe) ExchangeFrame(frame []byte) ([]byte, error) {
	return p.client.ExchangeFrameContext(p.ctx, frame)
}

func (p *limitProbe) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	return p.client.ExchangeFrameTimedContext(p.ctx, frame, func(ms int64) ([]byte, error) {
		p.mu.Lock()
		p.sent = append(p.sent, ms)
		p.mu.Unlock()
		return timed(ms)
	})
}

func (p *limitProbe) carried() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int64(nil), p.sent...)
}

func probeOf(ctx context.Context, endpoint string) *limitProbe {
	return &limitProbe{client: listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), Sessions: true, MaxFrame: listen.DefaultMaxFrame}, ctx: ctx}
}

// The credentials and rights hosts of a real start receive a caller's 20 s
// limit, and a Store whose limit runs out on the way leaves a record whole
// or absent: every listed record has its one item file.
func TestCallersLimitReachesTheRuntimeHosts(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := credentialsRuntime(t)
	credentials, rights, _, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second) // product wait: the caller's limit the hosts must see
	defer cancel()
	for name, call := range map[string]func(*limitProbe) error{
		"credentials": func(p *limitProbe) error { _, err := cwire.NewHolderClient(p).List("", 1); return err },
		"rights":      func(p *limitProbe) error { _, err := rwire.NewAuthorizationClient(p).ListActionDescriptions("", 1); return err },
	} {
		endpoint := credentials
		if name == "rights" {
			endpoint = rights
		}
		p := probeOf(ctx, endpoint)
		if err := call(p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sent := p.carried()
		if len(sent) != 1 || sent[0] <= 15000 || sent[0] > 20000 {
			t.Fatalf("%s received %v ms of the caller's 20 s", name, sent)
		}
	}
	for i := range 40 {
		cut, stop := context.WithTimeout(t.Context(), time.Duration(i)*time.Millisecond) // product wait: a limit that ends during the Store
		p := probeOf(cut, credentials)
		//unchecked: a Store whose limit ends reads no reply; the list below checks what it left
		cwire.NewHolderClient(p).Store("", cwire.Registration{Name: fmt.Sprintf("cut-%d", i), Kind: "bearer",
			Scope: cwire.Scope{Targets: []string{"127.0.0.1"}, Consumers: []string{"abstraction.download/http-execution@1"}}, Secret: []byte("cut fixture value")})
		stop()
	}
	page, err := cwire.NewHolderClient(probeOf(ctx, credentials)).List("", 64)
	if err != nil || page.Outcome != cwire.PageOutcomePage {
		t.Fatalf("list after the cut Stores: %v %v", page.Outcome, err)
	}
	listed := 0
	for _, r := range page.Records {
		if !strings.HasPrefix(r.Name, "cut-") {
			continue
		}
		listed++
		if r.State != cwire.StateActive {
			t.Fatalf("%s reads %s after its Store's limit ran out", r.Name, r.State)
		}
	}
	if files := heldItemFiles(t, options); files >= 0 && files != listed {
		t.Fatalf("%d records listed and %d item files: a Store stopped half-way", listed, files)
	}
	t.Logf("%d of 40 cut Stores completed", listed)
}
