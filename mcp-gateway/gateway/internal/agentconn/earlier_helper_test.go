package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// installedHelper is the helper an integration installer placed, beside the
// earlier per-account one at self.
func installedHelper(t *testing.T, self string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(self), "installed helper.exe")
	if err := os.WriteFile(path, []byte("installed helper; never executed"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func onlyFile(t *testing.T, pattern string) string {
	t.Helper()
	found, err := filepath.Glob(pattern)
	if err != nil || len(found) != 1 {
		t.Fatalf("records %v %v", found, err)
	}
	return found[0]
}

// declareThenConnect is what the Panel runs: the declaration, then Connect.
func claudeDeclareThenConnect(t *testing.T, options claudeSetupOptions, helper string, run claudeSetupRunner) error {
	t.Helper()
	declare := options
	declare.action, declare.companionRequirement = "declare", "none"
	if err := applyClaudeSetup(t.Context(), declare, helper, nil, &bytes.Buffer{}); err != nil {
		return err
	}
	options.action = "connect"
	return applyClaudeSetup(t.Context(), options, helper, run, &bytes.Buffer{})
}

func TestClaudeConnectOverAnEarlierHelpersRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		// leave changes the record and settings the earlier helper saved.
		leave   func(t *testing.T, options claudeSetupOptions, old string, vendor *claudeVendorFixture)
		refused bool
	}{
		{name: "active"},
		{name: "inactive", leave: func(t *testing.T, options claudeSetupOptions, old string, vendor *claudeVendorFixture) {
			options.action = "disconnect"
			if err := applyClaudeSetup(t.Context(), options, old, vendor.run, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "entry changed by the person", refused: true, leave: func(_ *testing.T, options claudeSetupOptions, _ string, vendor *claudeVendorFixture) {
			document := vendor.document()
			document["mcpServers"].(map[string]any)[options.name] = map[string]any{"type": "stdio", "command": "the person's own", "args": []any{}}
			vendor.save(document)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, old, vendor := claudeSetupFixture(t)
			if err := applyClaudeSetup(t.Context(), options, old, vendor.run, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			if tc.leave != nil {
				tc.leave(t, options, old, vendor)
			}
			helper := installedHelper(t, old)
			before, _ := json.Marshal(vendor.document())
			err := claudeDeclareThenConnect(t, options, helper, vendor.run)
			if tc.refused {
				var refusal *setupRefusal
				if !errors.As(err, &refusal) || refusal.reason != "foreign_entry" {
					t.Fatalf("refusal %v", err)
				}
				if after, _ := json.Marshal(vendor.document()); !bytes.Equal(before, after) {
					t.Fatal("a refused Connect changed the settings")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			saved := vendor.document()["mcpServers"].(map[string]any)[options.name].(map[string]any)
			if saved["command"] != helper {
				t.Fatalf("settings start %v", saved["command"])
			}
			raw, err := os.ReadFile(onlyFile(t, filepath.Join(options.state, "claude-setup-*.json")))
			if err != nil {
				t.Fatal(err)
			}
			marker, err := decodeClaudeMarker(raw)
			if err != nil || !marker.Active || marker.Entry.Command != helper {
				t.Fatalf("record %+v %v", marker, err)
			}
			// The next Connect finds its own link and changes nothing.
			calls := len(vendor.calls)
			if err := claudeDeclareThenConnect(t, options, helper, vendor.run); err != nil || len(vendor.calls) != calls {
				t.Fatalf("second Connect: %v, %d vendor calls", err, len(vendor.calls)-calls)
			}
		})
	}
}

// A person added the prepared entry with the agent's own command and the
// record was marked active. Connect reads that as OpenAbstractions' link.
func TestClaudeConnectAcceptsTheEntrySavedByHand(t *testing.T) {
	options, helper, vendor := claudeSetupFixture(t)
	declare := options
	declare.action, declare.companionRequirement = "declare", "none"
	if err := applyClaudeSetup(t.Context(), declare, helper, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	path := onlyFile(t, filepath.Join(options.state, "claude-setup-*.json"))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["active"] = json.RawMessage("true")
	if raw, err = json.MarshalIndent(record, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal(record["entry"], &entry); err != nil {
		t.Fatal(err)
	}
	document := vendor.document()
	document["mcpServers"].(map[string]any)[options.name] = entry
	vendor.save(document)
	if err := claudeDeclareThenConnect(t, options, helper, vendor.run); err != nil || len(vendor.calls) != 0 {
		t.Fatalf("the hand-saved link: %v, vendor calls %v", err, vendor.calls)
	}
}

func TestClaudePluginOverAnEarlierHelpersRecord(t *testing.T) {
	for _, removed := range []bool{false, true} {
		o, old, vendor := pluginFixture(t)
		if err := applyClaudePlugin(t.Context(), o, old, vendor.run); err != nil {
			t.Fatal(err)
		}
		if removed {
			remove := o
			remove.action = "remove"
			if err := applyClaudePlugin(t.Context(), remove, old, vendor.run); err != nil {
				t.Fatal(err)
			}
		}
		helper := installedHelper(t, old)
		if err := applyClaudePlugin(t.Context(), o, helper, vendor.run); err != nil {
			t.Fatalf("removed=%t: %v", removed, err)
		}
		manifest, err := os.ReadFile(filepath.Join(vendor.root, "plugin", ".claude-plugin", "plugin.json"))
		quoted, _ := json.Marshal(helper)
		if err != nil || !bytes.Contains(manifest, quoted) || !vendor.installed {
			t.Fatalf("removed=%t: the plugin starts another helper: %s %v", removed, manifest, err)
		}
	}
}

func TestCodexConnectOverAnEarlierHelpersRecord(t *testing.T) {
	for _, removed := range []bool{false, true} {
		options, old, home, vendor := codexFixture(t)
		t.Setenv("CODEX_HOME", home)
		if _, err := applyCodexMCPSetup(t.Context(), options, old, home, vendor.run); err != nil {
			t.Fatal(err)
		}
		if removed {
			remove := options
			remove.action = "disconnect"
			if _, err := applyCodexMCPSetup(t.Context(), remove, old, home, vendor.run); err != nil {
				t.Fatal(err)
			}
		}
		helper := installedHelper(t, old)
		declare := options
		declare.action, declare.companionRequirement = "declare", "required"
		if _, err := applyCodexMCPSetup(t.Context(), declare, helper, home, nil); err != nil {
			t.Fatalf("removed=%t: declare: %v", removed, err)
		}
		page, err := applyCodexMCPSetup(t.Context(), options, helper, home, vendor.run)
		if err != nil || page.Registration != "saved" || !page.Owned || page.Program != helper || vendor.entry.Transport.Command != helper {
			t.Fatalf("removed=%t: %+v %v", removed, page, err)
		}
		// An entry another program changed stays.
		vendor.entry.Transport.Command = "the person's own"
		if _, err := applyCodexMCPSetup(t.Context(), options, helper, home, vendor.run); err == nil || vendor.entry.Transport.Command != "the person's own" {
			t.Fatalf("removed=%t: a changed entry was replaced: %v", removed, err)
		}
	}
}

// The setup command writes the helper it is given, and refuses a helper that
// is no longer the file the caller held.
func TestSetupHelperIsTheHeldFile(t *testing.T) {
	_, self, _ := claudeSetupFixture(t)
	image, _, err := setupIdentity(t.Context(), self, false)
	if err != nil {
		t.Fatal(err)
	}
	key := image.FileID().Key()
	if err := image.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := (setupHelper{self, key}).resolve(t.Context()); err != nil || got != self {
		t.Fatal(got, err)
	}
	if _, err := (setupHelper{self, "another file"}).resolve(t.Context()); err == nil {
		t.Fatal("a replaced helper was accepted")
	}
	if (setupHelper{program: self}).valid() || (setupHelper{key: key}).valid() || !(setupHelper{}).valid() {
		t.Fatal("a helper named by half was accepted")
	}
	if got := setupReason(context.Background(), refuseSetup("foreign_entry", "")); got != "foreign_entry" {
		t.Fatal(got)
	}
}
