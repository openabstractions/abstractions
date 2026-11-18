package main

import (
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// A host add records "operator" only for the Panel or an exempt caller; an
// app's add, applied on the person's Allow, records the app's program.
func TestHostAddRecordsTheCallersProgram(t *testing.T) {
	app := `C:\Apps\Editor\editor.exe`
	for _, c := range []struct {
		gated, deliberate bool
		program, want     string
	}{
		{true, true, app, declaredByOperator},
		{true, false, app, app},
		{true, false, "", "app"},
		{false, false, app, declaredByOperator},
	} {
		if got := hostAddDeclarer(c.gated, c.deliberate, c.program); got != c.want {
			t.Errorf("hostAddDeclarer(%v, %v, %q) = %q, want %q", c.gated, c.deliberate, c.program, got, c.want)
		}
	}
}

// An app's `inference server add` waits for the person; once the person
// allows it through the asks receiver, the server is listed as declared by
// the app's own program, never by the person.
func TestAppHostAddAllowedByThePersonRecordsTheAppsProgram(t *testing.T) {
	shortPendingEditWait(t)
	g := startChangeGate(t, 0)
	endpoint := []string{"--endpoint", g.options.endpoint}
	_, err := runInference(t, append([]string{"server", "add", "app-added", "--base", "https://app-added.fixture.invalid/v1",
		"--api", "fixture/test@1", "--modalities", "image"}, endpoint...)...)
	id := pendingID(t, err)
	g.asPanel(t, id, "allow")
	if _, err := g.rights(t, "requests", "--follow", id, "--wait", testWaitFlag(t)); err != nil {
		t.Fatalf("the allowed host add: %v", err)
	}
	out, err := runInference(t, append([]string{"server", "list", "--json"}, endpoint...)...)
	var hosts iwire.HostList
	if err != nil || json.Unmarshal([]byte(out), &hosts) != nil {
		t.Fatalf("server list: %v\n%s", err, out)
	}
	for _, state := range hosts.Hosts {
		if state.Entry.Name == "app-added" {
			if !oasetup.SamePrograms(state.Entry.DeclaredBy, probeSelf().Program) {
				t.Fatalf("the allowed add is declared by %q, want the app %q", state.Entry.DeclaredBy, probeSelf().Program)
			}
			return
		}
	}
	t.Fatalf("the allowed add is not listed: %+v", hosts)
}
