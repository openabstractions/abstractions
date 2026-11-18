package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// OpenCode's older plugin asks the Panel whether it is connected: the
// answer is the runtime's state of the integration's helper, whatever a
// helper file or enrollment on disk says.
func TestTheReadFormPassesOnTheRuntimesAnswer(t *testing.T) {
	base := integrations.HelperOf(string(setup.AgentParty("opencode")))
	program := `C:\OA\integrations\` + base + `\` + base + `.exe`
	for _, c := range []struct {
		state   applications.ConnectionState
		program string
		want    string
	}{
		{applications.ConnectionStateConnected, program, `{"outcome":"connected","hostRegistered":true,"helperEnrolled":true,"helperProgram":` + strings.ReplaceAll(`"`+program+`"`, `\`, `\\`) + `}`},
		{applications.ConnectionStateConnected, "", `{"outcome":"not_connected","hostRegistered":false,"helperEnrolled":false}`},
		{applications.ConnectionStateConnecting, program, `{"outcome":"connect_pending","hostRegistered":false,"helperEnrolled":false}`},
		{applications.ConnectionStateFailed, program, `{"outcome":"not_connected","hostRegistered":false,"helperEnrolled":false}`},
		{applications.ConnectionStateNeedsRestart, program, `{"outcome":"connected","hostRegistered":true,"helperEnrolled":true,"helperProgram":` + strings.ReplaceAll(`"`+program+`"`, `\`, `\\`) + `}`},
		{applications.ConnectionStateCouldntCheck, program, `{"outcome":"connected","hostRegistered":true,"helperEnrolled":true,"helperProgram":` + strings.ReplaceAll(`"`+program+`"`, `\`, `\\`) + `}`},
		{applications.ConnectionStateCouldntCheck, "", `{"outcome":"not_connected","hostRegistered":false,"helperEnrolled":false}`},
	} {
		var out bytes.Buffer
		states := []applications.ApplicationConnection{{Application: base, State: c.state}}
		if err := writeInstalledConnectionAnswer(&out, states, setup.AgentParty("opencode"), c.program); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(out.String()); got != c.want {
			t.Errorf("%s: %s, want %s", c.state, got, c.want)
		}
	}
	var out bytes.Buffer
	if err := writeInstalledConnectionAnswer(&out, nil, setup.AgentParty("opencode"), program); err != nil || !strings.Contains(out.String(), "not_connected") {
		t.Fatalf("no runtime row reads %s", out.String())
	}
}
