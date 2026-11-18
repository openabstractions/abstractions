package setup

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

// The starting states of a 0.9.1 core update, read from the published
// packages: which integration products of this account are installed.
func TestCoreUpdateUpdatesOnlyTheIntegrationsAlreadyInstalled(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("integration packages are Windows x64")
	}
	const comfyui, opencode = "{E850FD30-7D24-59C1-8625-AD2F515808B9}", "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
	states := []struct {
		name      string
		installed map[string]string
		want      []string
	}{
		{"0.8.1 with ComfyUI", map[string]string{comfyui: "0.8.1"}, []string{comfyui}},
		{"0.9.0 over 0.8.1 with ComfyUI and OpenCode", map[string]string{comfyui: "0.8.1", opencode: "0.9.0"}, []string{comfyui, opencode}},
		{"preview .4 with OpenCode", map[string]string{opencode: "0.9.0"}, []string{opencode}},
		{"no integration", map[string]string{}, nil},
	}
	restoreInstalled, restoreApply := installedIntegration, applyIntegrationUpdate
	t.Cleanup(func() { installedIntegration, applyIntegrationUpdate = restoreInstalled, restoreApply })
	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			catalog := NewCatalog()
			for _, code := range []string{comfyui, opencode} {
				catalog.IntegrationReleases = append(catalog.IntegrationReleases, IntegrationRelease{UpgradeCode: code, Version: "0.9.1",
					MinCore: "0.9.1", File: "integration-" + strings.Trim(code, "{}") + "-0.9.1.msi", SHA256: strings.Repeat("a", 64),
					Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"})
			}
			installedIntegration = func(code string) (string, string, bool, error) {
				version, ok := state.installed[code]
				return version, "OpenAbstractions for " + code, ok, nil
			}
			var applied []string
			applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
				applied = append(applied, p.UpgradeCode)
				return nil
			}
			results := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
			if strings.Join(applied, ",") != strings.Join(state.want, ",") {
				t.Fatalf("updated %v, want %v", applied, state.want)
			}
			for _, result := range results {
				if !result.Updated || result.Target == nil || result.Target.Version != "0.9.1" {
					t.Fatalf("result %+v", result)
				}
			}
		})
	}
}
