package main

import (
	"encoding/json"
	"fmt"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// The Setup step asks the person's Keep through the directory's
// AskConfirmation, one exchange per app.
func TestContextApplicationsAsksKeepThroughApplicationsV2(t *testing.T) {
	const service = "abstraction.facade/applications@2"
	exchanges := 0
	client := fwire.NewApplicationsClient(nativeApplicationExchange(func(raw []byte) ([]byte, error) {
		exchanges++
		var call struct {
			Service, Method string
			Arguments       struct{ Application string }
		}
		if err := json.Unmarshal(raw, &call); err != nil || call.Service != service ||
			call.Method != "AskConfirmation" || call.Arguments.Application != "app.example" {
			return nil, fmt.Errorf("unexpected confirmation frame: %s (%v)", raw, err)
		}
		change := fwire.EncodeApplicationChange(&fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied})
		return json.Marshal(map[string]any{"version": 1, "service": service, "method": call.Method, "ok": true,
			"payload": map[string]any{"value": json.RawMessage(change)}})
	}))
	var apps confirmingApplications = contextApplications{c: client}
	if result, err := apps.AskConfirmation(t.Context(), "app.example"); err != nil ||
		result.Outcome != fwire.ApplicationOutcomeApplied || exchanges != 1 {
		t.Fatalf("directory did not request the person's Keep: %+v, %v, %d exchanges", result, err, exchanges)
	}
}
