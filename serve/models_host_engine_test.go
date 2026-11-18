package main

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// recordingModelHost builds a program that answers `engine check` the way
// modelhostd does for its arguments alone: it appends its argument list, one
// per line, to the file $STANDIN_ARGS names, refuses an --engine-arg of --rpc
// with exit 2 and modelhostd's own words, and can refuse STANDIN_REFUSE_SET.
var recordingModelHostImage compiledFixtureImage

func recordingModelHost(t *testing.T, dir string) string {
	t.Helper()
	return trustedpathtest.PlaceFile(t, stagedRecordingModelHost(t, dir))
}

// stagedRecordingModelHost writes the recording model host into dir,
// unplaced.
func stagedRecordingModelHost(t *testing.T, dir string) string {
	t.Helper()
	name := modelHostProgram
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(dir, name)
	recordingModelHostImage.write(t, target, buildRecordingModelHost)
	return target
}

func buildRecordingModelHost(target string) error {
	src := filepath.Dir(target)
	main := `package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	if record := os.Getenv("STANDIN_ARGS"); record != "" {
		f, err := os.OpenFile(record, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintln(f, strings.Join(os.Args[1:], "\n"))
			fmt.Fprintln(f, "--end--")
			f.Close()
		}
	}
	if len(os.Args) > 4 && os.Args[1] == "engine" && os.Args[2] == "check" &&
		os.Args[3] == "--set" && os.Args[4] == os.Getenv("STANDIN_REFUSE_SET") {
		fmt.Fprintln(os.Stderr, "pytorchd engine check: fixture refused "+os.Args[4])
		os.Exit(1)
	}
	for i, a := range os.Args {
		if a == "--engine-arg" && i+1 < len(os.Args) && os.Args[i+1] == "--rpc" {
			fmt.Fprintln(os.Stderr, "modelhostd engine check: modelhost: engine argument outside the reviewed list: --rpc is not on the reviewed llama-server list")
			os.Exit(2)
		}
	}
}
`
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(main), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module recording\n\ngo 1.26\n"), 0o600); err != nil {
		return err
	}
	build := exec.Command("go", "-C", src, "build", "-buildvcs=false", "-o", target, ".")
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("build recording stand-in: %w\n%s", err, out)
	}
	return xpcSignProgram(target)
}

// The declaration carries --state, and reading it back gives the same folder,
// so the declared serve reads the record engine install wrote there.
func TestModelsHostDeclarationCarriesState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "modelhost state")
	settings := hostSettings{program: "modelhostd", endpoint: "modelhost", engine: "llama-server", resource: "resource-endpoint",
		state: state, extra: []string{"--pooling", "mean"}}
	arguments := hostArguments(settings, []hostedModel{{Name: "tiny", Store: "fake", Object: "tiny"}}, []string{"runtime"})
	found := false
	for i := 0; i+1 < len(arguments); i++ {
		if arguments[i] == argState && arguments[i+1] == state {
			found = true
		}
	}
	if !found {
		t.Fatalf("the declared serve arguments %q carry no --state %s", arguments, state)
	}
	list := wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: wire.Declaration{Name: modelHostName, Arguments: arguments}}}}
	read, _ := readHostDeclaration(list)
	if read.state != state || strings.Join(read.extra, " ") != "--pooling mean" {
		t.Fatalf("read back state %q extra %q", read.state, read.extra)
	}
}

// Owner's preview, 2026-11-01: native:object:unknown:oa-chat-…. A hosted
// model in a store only an inventory source's own --config names (Setup's
// model folder) brings that configuration onto modelhostd's serve line, so
// the provider's own store reading resolves the object. A hand-written
// configuration stays; a source's configuration leaves with its last
// hosted model; a line read back keeps the configurations it carried.
func TestModelsHostDeclarationCarriesTheStoreSourcesConfig(t *testing.T) {
	setupConfig := filepath.Join(t.TempDir(), "setup", "inventoryd.json")
	handConfig := filepath.Join(t.TempDir(), "hand.json")
	list := wire.DeclarationList{Declarations: []wire.DeclarationState{
		{Declaration: wire.Declaration{Name: "oa-modelhost-chat-1", Contracts: []string{inventorySourceContract}, Resources: []string{"store:oa-chat-1"},
			Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", setupConfig, "--config-roots-only"}}},
		{Declaration: wire.Declaration{Name: "ambient", Contracts: []string{inventorySourceContract}, Resources: []string{"store:huggingface"},
			Arguments: []string{"serve", "--endpoint", "{endpoint}"}}},
	}}
	setupModel := hostedModel{Name: "qwen3.6-35b-a3b", Store: "oa-chat-1", Object: "sha256:945bbf"}
	hubModel := hostedModel{Name: "smol", Store: "huggingface", Object: "smol"}
	if got := hostStoreConfigs(list, []string{handConfig}, []hostedModel{setupModel, hubModel}); !slices.Equal(got, []string{handConfig, setupConfig}) {
		t.Fatalf("configs %q", got)
	}
	if got := hostStoreConfigs(list, []string{handConfig, setupConfig}, []hostedModel{hubModel}); !slices.Equal(got, []string{handConfig}) {
		t.Fatalf("configs after the Setup model left %q", got)
	}
	settings := hostSettings{program: "modelhostd", endpoint: "modelhost", engine: "llama-server", configs: hostStoreConfigs(list, nil, []hostedModel{setupModel})}
	arguments := hostArguments(settings, []hostedModel{setupModel}, []string{"runtime"})
	if i := slices.Index(arguments, argConfig); i < 0 || i+1 >= len(arguments) || arguments[i+1] != setupConfig {
		t.Fatalf("the serve line %q carries no --config %s", arguments, setupConfig)
	}
	read, models := readServeArguments(arguments)
	if !slices.Equal(read.configs, []string{setupConfig}) || len(read.passthrough) != 0 || len(models) != 1 || models[0] != setupModel {
		t.Fatalf("read back configs %q passthrough %q models %+v", read.configs, read.passthrough, models)
	}
}

// The model-label digest guard at the owner of hosted names (owner,
// 2026-11-01: OpenCode listed a model by its SHA-256). A store name that is a
// file digest gives way to the family the store's descriptor states, else its
// architecture with size label; a digest that remains, or one --as names, is
// refused, so no hosted name a client lists is a digest.
func TestModelsHostDigestLabelGuard(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	for _, c := range []struct {
		name       string
		descriptor map[string]string
		want       string
	}{
		{"qwen3:8b", nil, "qwen3:8b"},
		{digest + ".gguf", map[string]string{"family": "qwen3.6-35b-a3b"}, "qwen3.6-35b-a3b"},
		{digest + ".gguf", map[string]string{"family": digest, "architecture": "qwen35moe", "size_label": "35B-A3B"}, "qwen35moe-35B-A3B"},
		{digest + ".gguf", map[string]string{"family": digest}, digest + ".gguf"},
	} {
		if got := plainHostedName(c.name, c.descriptor); got != c.want {
			t.Errorf("plainHostedName(%q, %v) = %q, want %q", c.name, c.descriptor, got, c.want)
		}
	}
	var out, diag bytes.Buffer
	err := modelsHostCommand("models host", []string{"store/object", "--as", digest, "--endpoint", "modelhost-digest-label-no-runtime", "--timeout", "2s"}, &out, &diag)
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitUsage || !strings.Contains(diag.String(), "never by a file digest") {
		t.Fatalf("--as a digest: %v, diagnostics %q", err, diag.String())
	}
}

func unpinnedEngine(t *testing.T) string {
	t.Helper()
	engine := filepath.Join(t.TempDir(), "llama-server.exe")
	if err := os.WriteFile(engine, []byte("not the pinned release"), 0o700); err != nil {
		t.Fatal(err)
	}
	return engine
}

// A --program that is no absolute path is a flag mistake before anything
// runs: exec would otherwise look the bare name up on PATH.
func TestModelsHostRefusesARelativeProgramWithoutRunningIt(t *testing.T) {
	var output, diagnostics bytes.Buffer
	err := modelsHostCommand("models host", []string{"store/object", "--engine", unpinnedEngine(t), "--program", modelHostProgram,
		"--endpoint", "modelhost-relative-program-no-runtime", "--timeout", "2s"}, &output, &diagnostics)
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitUsage || !strings.Contains(diagnostics.String(), "--program") {
		t.Fatalf("a bare --program: %v, diagnostics %q; wanted a --program flag mistake", err, diagnostics.String())
	}
}
