package main

// Generic compatibility for the remaining application/native-binding/causal
// fixtures. Adopter assertions live in adopters/opencode/test; shared support
// is generic and lives in mcp-gateway/gateway/connector/fixture.
import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/fixture"
)

func copyTree(t *testing.T, source, target string) { fixture.CopyTree(t, source, target) }
func fileURL(path string) string                   { return fixture.FileURL(path) }

type openCodeProviderSources struct {
	provider, facade, inference, ipc, router, asks, rights, storage, logging, download string
	packages                                                                           fixture.JavaScriptPackageSources
}

// errOpenCodeProviderAbsent marks a checkout without the OpenCode adopter;
// the tests that stage its provider skip.
var errOpenCodeProviderAbsent = errors.New("OpenCode adopter source adopters/opencode is absent")

func findOpenCodeProviderSources(root string) (openCodeProviderSources, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return openCodeProviderSources{}, err
	}
	provider := filepath.Join(root, "adopters", "opencode")
	if _, err := os.Stat(filepath.Join(provider, "index.js")); err != nil {
		return openCodeProviderSources{}, errors.Join(errOpenCodeProviderAbsent, err)
	}
	sources, err := findJavaScriptPackageSources(root)
	sources.provider = provider
	return sources, err
}

func findJavaScriptPackageSources(root string) (openCodeProviderSources, error) {
	v, err := fixture.FindJavaScriptPackageSources(root)
	return openCodeProviderSources{facade: v.Facade, inference: v.Inference, ipc: v.Ipc, router: v.Router, asks: v.Asks, rights: v.Rights, storage: v.Storage, logging: v.Logging, download: v.Download, packages: v}, err
}

// openCodeProviderAbsent reports a checkout without the OpenCode adopter.
func openCodeProviderAbsent(err error) bool { return errors.Is(err, errOpenCodeProviderAbsent) }

func stageOpenCodeProviderFrom(t *testing.T, root string) string {
	t.Helper()
	sources, err := findOpenCodeProviderSources(root)
	if openCodeProviderAbsent(err) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return fixture.StageJavaScriptProgram(t, filepath.Dir(filepath.Dir(sources.provider)), "adopters/opencode", sources.packages, "OA_AI_SDK_PROVIDER_MODULES",
		[]fixture.JavaScriptDependency{{Name: "@ai-sdk/provider", Required: true}, {Name: "@opencode-ai/plugin"}, {Name: "zod"}, {Name: "effect"}})
}
func stageOpenCodeProvider(t *testing.T) string {
	return stageOpenCodeProviderFrom(t, filepath.Clean(".."))
}
func environmentWithout(environment []string, names ...string) []string {
	return fixture.EnvironmentWithout(environment, names...)
}
