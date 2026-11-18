//go:build oa_identitytest

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// One exchange with every native service the shipped runtime gates, each from
// the unsigned probe program after a grant: every decision about the probe
// carries the probe's proven peer. Accepted work decided again for the
// submitter its journal recorded carries no transport call and reads the file
// on disk.
func TestEveryNativeServiceDecisionCarriesThePeer(t *testing.T) {
	var (
		mu       sync.Mutex
		bin      string
		peerless = map[string]bool{}
		seen     int
	)
	rights.RightsTestDecisionPeers(t, func(ctx context.Context, s rwire.Subject, action string, peer bool) {
		mu.Lock()
		defer mu.Unlock()
		if bin == "" || !identity.SameSubjectProgram(s.Program, bin) {
			return
		}
		seen++
		service, method := identity.CallServiceMethod(ctx)
		if standing := acceptanceprovider.StandingCallOf(ctx); standing != "" {
			// A standing decision is made for the recorded submitter and
			// carries no transport call, so it reads the file on disk.
			if service != "" {
				peerless["standing "+standing+" with a transport call ("+service+" "+method+")"] = true
			}
			return
		}
		if peer {
			return
		}
		peerless[action+" ("+service+" "+method+")"] = true
	})
	options := gatedRuntime(t)
	turnDefault(t, options.endpoint, rights.DefaultDownload, false)
	probe := probeBinary(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("payload\n")) }))
	defer server.Close()
	for _, c := range shippedGates(server.URL + "/payload.bin") {
		reply, err := runRightsCommand(t, "grant", "--endpoint", options.endpoint, "--program", probe, "--action", c.action, "--resource", c.resource, "--why", "peer test")
		if err != nil || reply.Outcome != "applied" {
			t.Fatalf("grant %s: %v %+v", c.action, err, reply)
		}
	}
	mu.Lock()
	bin = probe
	mu.Unlock()
	for _, c := range shippedGates(server.URL + "/payload.bin") {
		if got, _ := probeAs(t, probe, options, c.args...); got.Outcome != c.allowed {
			t.Fatalf("%s: %+v", strings.Join(c.args[:2], " "), got)
		}
		if got, _ := probeAs(t, probe, options, "rights", "decide", c.action, c.resource); got.Outcome != "permitted" {
			t.Fatalf("rights decide %s: %+v", c.action, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if seen == 0 {
		t.Fatal("the rights witness saw no decision about the probe")
	}
	for decision := range peerless {
		t.Errorf("a decision about the probe carries no peer: %s", decision)
	}
}
