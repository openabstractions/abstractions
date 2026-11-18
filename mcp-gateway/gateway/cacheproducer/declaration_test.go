package cacheproducer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

func declaredCarrier(t *testing.T, path, self string, raw []byte) {
	t.Helper()
	_, stored, err := setupIdentityClosed(t.Context(), self, false)
	if err != nil {
		t.Fatal(err)
	}
	body := PluginJSON(map[string]any{"Self": stored, "Entry": map[string]any{"type": "stdio", "command": self, "args": []string{}, "env": map[string]string{}}, CompanionDeclarationField: json.RawMessage(raw)})
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionExplicitNoneAndMissingDeclaration(t *testing.T) {
	o, self, _ := cachedClaudePlugin(t)
	config := t.TempDir()
	o.State = filepath.Join(config, "claude-connections")
	o.Scope = "local"
	if err := privatedir.Make(o.State); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	image, _, err := setupIdentityClosed(ctx, self, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCompanionDeclarationInConfig(ctx, config, self, image.Key()); err == nil {
		t.Fatal("absence became none")
	}
	carrier := filepath.Join(o.State, "claude-setup-declared.json")
	raw, err := DesiredCompanion(ctx, CompanionSelection{Host: "claude", Requirement: "none", State: o.State, CLI: o.CLI, Project: o.Project, Scope: o.Scope, Name: "fixture"}, carrier, self, image.Key())
	if err != nil {
		t.Fatal(err)
	}
	declaredCarrier(t, carrier, self, raw)
	aggregate, err := ReadCompanionDeclarationInConfig(ctx, config, self, image.Key())
	if err != nil {
		t.Fatal(err)
	}
	reading, err := observeCompanionDeclaration(ctx, aggregate, func(context.Context, string, string, []string) ([]byte, error) {
		t.Fatal("none invoked vendor")
		return nil, nil
	})
	if err != nil || reading.State != CopyCurrent {
		t.Fatal(reading, err)
	}
	legacy := filepath.Join(o.State, "claude-setup-legacy.json")
	_, stored, err := setupIdentityClosed(ctx, self, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, PluginJSON(map[string]string{"Self": stored}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCompanionDeclarationInConfig(ctx, config, self, image.Key()); err == nil {
		t.Fatal("legacy missing membership ignored")
	}
}

func TestCompanionRecordedClaudeVersionSurvivesNewTemplateAndRejectsDrift(t *testing.T) {
	for _, edge := range []string{"old-version", "source-drift", "cache-drift", "vendor-version", "extra-member"} {
		t.Run(edge, func(t *testing.T) {
			config, o, self, vendor := installedCopyFixture(t, true)
			image, _, err := setupIdentityClosed(t.Context(), self, false)
			if err != nil {
				t.Fatal(err)
			}
			current := claudePluginModule
			claudePluginModule = append(append([]byte(nil), current...), []byte("\n// predecessor\n")...)
			carrier := filepath.Join(o.State, "claude-setup-declared.json")
			raw, err := DesiredCompanion(t.Context(), CompanionSelection{Host: "claude", Requirement: "required", State: o.State, CLI: o.CLI, Project: o.Project, Scope: o.Scope, Name: "fixture"}, carrier, self, image.Key())
			claudePluginModule = current
			if err != nil {
				t.Fatal(err)
			}
			declaredCarrier(t, carrier, self, raw)
			aggregate, err := ReadCompanionDeclarationInConfig(t.Context(), config, self, image.Key())
			if err != nil {
				t.Fatal(err)
			}
			goal, err := SuccessorCompanionDeclaration(t.Context(), aggregate, self, "future-staged-key")
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(goal, aggregate) {
				t.Fatal("future goal did not capture new version and key")
			}
			if _, err := ObserveCompanionDeclaration(t.Context(), goal); err == nil {
				t.Fatal("prospective goal became ready before publication")
			}
			d, _ := parseCompanion(aggregate)
			member := d.Members[0]
			switch edge {
			case "source-drift":
				err = os.WriteFile(filepath.Join(member.Root, "plugin", "hooks", "register.js"), []byte("person edit"), 0600)
			case "cache-drift":
				err = os.WriteFile(filepath.Join(vendor.folder(), "hooks", "register.js"), []byte("person edit"), 0600)
			case "vendor-version":
				vendor.v.version = "oa-cache-" + string(bytes.Repeat([]byte("a"), 64))
			case "extra-member":
				other := member
				other.Name = "other"
				other.Binding = PluginHash([]byte(other.Owner + "\x00" + other.State + "\x00" + other.Project + "\x00" + other.Scope + "\x00" + other.Name))
				other.Receipt = filepath.Join(o.State, "claude-setup-other.json")
				extra, _ := canonicalCompanion(companionDeclaration{Version: 1, Program: self, FileKey: image.Key(), Members: []companionMember{other}})
				declaredCarrier(t, other.Receipt, self, extra)
			}
			if err != nil {
				t.Fatal(err)
			}
			reading, err := observeCompanionDeclaration(t.Context(), aggregate, vendor.run)
			if edge == "old-version" {
				if err != nil || reading.State != CopyCurrent {
					t.Fatal(reading, err)
				}
			} else if err == nil || reading.State == CopyCurrent {
				t.Fatal("drift became ready", reading, err)
			}
		})
	}
}

// A declaration with a member of Codex's owner, as 0.9.0 and 0.9.1 preview 4
// recorded, is refused by the parser; the same member under Claude's owner
// is read.
func TestCompanionDeclarationRefusesTheCodexOwner(t *testing.T) {
	o, self, _ := cachedClaudePlugin(t)
	o.State = filepath.Join(t.TempDir(), "claude-connections")
	if err := privatedir.Make(o.State); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	image, _, err := setupIdentityClosed(ctx, self, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := DesiredCompanion(ctx, CompanionSelection{Host: "claude", Requirement: "none", State: o.State, CLI: o.CLI, Scope: "user", Name: "OpenAbstractions"}, filepath.Join(o.State, "claude-setup-declared.json"), self, image.Key())
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCompanionDeclaration(raw); err != nil {
		t.Fatal(err)
	}
	d, err := parseCompanion(raw)
	if err != nil {
		t.Fatal(err)
	}
	m := &d.Members[0]
	m.Owner = "mcp-gateway/codex"
	m.Binding = PluginHash([]byte(m.Owner + "\x00" + m.State + "\x00" + m.Project + "\x00" + m.Scope + "\x00" + m.Name))
	codex, err := canonicalCompanion(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCompanionDeclaration(codex); err == nil {
		t.Fatal("a Codex member is read")
	}
}
