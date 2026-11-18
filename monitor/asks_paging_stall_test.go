package main

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	wire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
)

// pageServer is a fake asks frame server: every call answers with encoded.
func pageServer(t *testing.T, encoded []byte, calls *int) listen.FrameClient {
	t.Helper()
	return listen.FrameClient{Endpoint: "explicit-fixture", Dialer: func(context.Context, string) (net.Conn, error) {
		*calls++
		caller, server := net.Pipe()
		go func() {
			defer server.Close()
			frame, err := listen.ReadFrameFrom(server, 0)
			if err != nil {
				t.Error(err)
				return
			}
			var request struct {
				Service string `json:"service"`
				Method  string `json:"method"`
			}
			if err := json.Unmarshal(frame, &request); err != nil {
				t.Error(err)
				return
			}
			reply, err := json.Marshal(map[string]any{"version": 1, "service": request.Service, "method": request.Method, "ok": true, "payload": map[string]json.RawMessage{"value": encoded}})
			if err != nil {
				t.Error(err)
				return
			}
			if err := listen.WriteFrameTo(server, reply, 0); err != nil {
				t.Error(err)
			}
		}()
		return caller, nil
	}}
}

// An unavailable question book is an error to the tray after one call. The
// earlier tray reader re-read the first page 64 times and reported an
// available runtime with no pending questions.
func TestTrayObserveReportsUnavailableBook(t *testing.T) {
	for _, outcome := range []wire.OperatorPageOutcome{wire.OperatorPageOutcomeUnavailable, wire.OperatorPageOutcomeForbidden} {
		calls := 0
		transport := pageServer(t, wire.EncodeOccurrenceChangePage(&wire.OccurrenceChangePage{Outcome: outcome, Changes: []wire.OccurrenceChange{}}), &calls)
		operator := askclient.NewOperatorWithTransport(transport)
		observed, err := observeTray(t.Context(), operator, defaultPresenterPermissions, "", 0, newTrayAnnouncer())
		if err == nil || observed.fresh != nil || calls != 1 {
			t.Fatalf("%s: observed=%+v err=%v calls=%d", outcome, observed, err, calls)
		}
	}
}
