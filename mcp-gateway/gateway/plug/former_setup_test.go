package plug

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// settingsHost is connected while its flag is set.
type settingsHost struct {
	turnHost
	connected bool
}

func (h *settingsHost) Connection(context.Context) (Connection, error) {
	return Connection{Connected: h.connected}, nil
}
func (h *settingsHost) UpdateConnection(context.Context) error { h.connected = true; return nil }
func (h *settingsHost) RemoveConnection(context.Context) error { h.connected = false; return nil }

// earlierPanelView is the Codex page of the 0.9.0 and preview 4 Panels
// (monitor/codex_connection.go@5cb45882b3 and
// monitor/codex_connection.go@7641e3c4e0), decoded as
// they decode it: unknown fields refused, outcome page, scope user.
type earlierPanelView struct {
	Previous          json.RawMessage `json:"previous,omitempty"`
	Supported         bool            `json:"supported"`
	Outcome           string          `json:"outcome"`
	Scope             string          `json:"scope"`
	Registration      string          `json:"registration"`
	Name              string          `json:"name"`
	Program           string          `json:"program"`
	Owned             bool            `json:"owned"`
	Revision          string          `json:"revision"`
	Available         bool            `json:"available"`
	Enrollment        string          `json:"enrollment,omitempty"`
	Reason            string          `json:"reason,omitempty"`
	Guidance          string          `json:"guidance,omitempty"`
	PermissionOutcome string          `json:"permission_outcome,omitempty"`
	PermissionReason  string          `json:"permission_reason,omitempty"`
	HelperState       string          `json:"helper_state,omitempty"`
	RestartHosts      []string        `json:"restart_hosts,omitempty"`
	Failure           string          `json:"update_failure,omitempty"`
	SessionStart      string          `json:"session_start,omitempty"`
}

func decodeAsEarlierPanel(t *testing.T, raw []byte) earlierPanelView {
	t.Helper()
	var view earlierPanelView
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&view); err != nil || d.Decode(new(any)) != io.EOF || view.Outcome != "page" || view.Scope != "user" {
		t.Fatalf("an earlier Panel cannot read %s: %v", raw, err)
	}
	return view
}

// An earlier Panel runs connections, connect and disconnect on the new
// Codex helper with --codex and reads the page it expects; a disconnect
// that names another file leaves the connection in place.
func TestEarlierPanelSetupCommandsReachTheHost(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state, cli := t.TempDir(), filepath.Join(t.TempDir(), "codex.exe")
	host := &settingsHost{}
	run := func(args ...string) earlierPanelView {
		t.Helper()
		s, ok := parseFormerSetup("oa-codex-integration", args)
		if !ok {
			t.Fatalf("command line %q not accepted", args)
		}
		var out, errs bytes.Buffer
		if code := runFormerSetup(t.Context(), host, s, &out, &errs); code != 0 {
			t.Fatalf("%q exited %d: %s", args, code, errs.String())
		}
		return decodeAsEarlierPanel(t, out.Bytes())
	}
	if v := run("connections", "codex", "--state-dir", state, "--codex", cli); v.Registration != "absent" || v.Owned {
		t.Fatalf("read before connect: %+v", v)
	}
	v := run("connect", "codex", "--state-dir", state, "--codex", cli)
	if v.Registration != "saved" || !v.Owned || v.Program != self || !host.connected {
		t.Fatalf("connect: %+v", v)
	}
	if v := run("disconnect", "codex", "--state-dir", state, "--codex", cli, "--registered-program", cli); v.Registration != "saved" || !host.connected {
		t.Fatalf("disconnect of another file removed the connection: %+v", v)
	}
	if v := run("disconnect", "codex", "--state-dir", state, "--codex", cli, "--registered-program", self); v.Registration != "absent" || host.connected {
		t.Fatalf("disconnect: %+v", v)
	}
	for _, args := range [][]string{
		{"connections", "claude", "--state-dir", state, "--claude", cli},
		{"connections", "codex", "--codex", cli},
		{"connect", "codex", "--state-dir", state, "--registered-program", self},
		{"connections", "codex", "--state-dir", "relative"},
	} {
		if _, ok := parseFormerSetup("oa-codex-integration", args); ok {
			t.Fatalf("command line %q accepted", args)
		}
	}
}
