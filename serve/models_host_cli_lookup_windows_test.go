package main

import (
	"context"
	"encoding/json"
	"fmt"
	storageapi "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
)

// The second process of the runtime's image in TestModelsHostFromARuntimeImageCLI.
const cliLookupEnv = "OA_TEST_CLI_MODEL_LOOKUP"

type cliLookupProbe struct {
	Inventory string
	Content   string
	Host      string
	Unhost    string
}

// `models host` and `models unhost`, run from the installed CLI, find their
// object through the machine's model catalogue and edit the installed engine
// package's registration. The CLI is a process of the
// runtime's own image that is not the serving runtime, holding the
// installation rules alone. Both commands succeed, and the same process
// still reads the storage inventory and opens content as refused: both
// stay the serving runtime's. The 0.9.1 preview's Sandbox chat turn failed here with
// "models host: inventory forbidden".
func TestModelsHostFromARuntimeImageCLI(t *testing.T) {
	pkg, options := installInventedPackage(t)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	source := copyTestBinary(t, "oa-fixture-inventory")
	name := fmt.Sprintf("gguf-cli-%d", time.Now().UnixNano()%1_000_000_000)
	if out, err := runProvider(t, append([]string{"add", name, "--program", source, "--provider-endpoint", name,
		"--contract", storageInventorySource, "--store", ggufFixtureStore,
		"--arg", providerFixtureArg, "--arg", "inventory-gguf", "--arg", providerEndpointToken, "--arg", t.TempDir()}, endpoint...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	eventually(t, 60*time.Second, "the source's store being accepted", func() bool {
		return len(providerStates(t, endpoint)[name].Accepted) > 0
	})

	args, err := json.Marshal(map[string]string{"Endpoint": options.endpoint})
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "-test.run=^TestModelsHostFromARuntimeImageCLISecondProcess$", "-test.v")
	cmd.Env = append(os.Environ(), cliLookupEnv+"="+string(args))
	printed, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the CLI process: %v\n%s", err, printed)
	}
	_, line, ok := strings.Cut(string(printed), "CLI-LOOKUP ")
	if !ok {
		t.Fatalf("the CLI process reported nothing:\n%s", printed)
	}
	line, _, _ = strings.Cut(line, "\n")
	var got cliLookupProbe
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &got); err != nil {
		t.Fatalf("%v: %s", err, line)
	}
	if got.Inventory != "forbidden" {
		t.Errorf("the CLI's storage inventory List: %q, want forbidden", got.Inventory)
	}
	if got.Content != "forbidden" {
		t.Errorf("the CLI's content Open: %q, want forbidden", got.Content)
	}
	if got.Host != "ok" || got.Unhost != "ok" {
		t.Errorf("the CLI's models host: %q; models unhost: %q", got.Host, got.Unhost)
	}
	if after := inventedFacet(t, options.endpoint, pkg.program); len(after.Recipes) != 0 || len(after.Models) != 0 {
		t.Errorf("the package after the CLI's host and unhost: %+v", after)
	}
}

func TestModelsHostFromARuntimeImageCLISecondProcess(t *testing.T) {
	raw := os.Getenv(cliLookupEnv)
	if raw == "" {
		t.Skip("runs as the CLI process of TestModelsHostFromARuntimeImageCLI")
	}
	var in struct{ Endpoint string }
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	var out cliLookupProbe
	if inventory, err := client.New(in.Endpoint).ResolveStorageInventory(ctx, local); err != nil {
		out.Inventory = "unresolved: " + err.Error()
	} else if page, err := inventory.WithContext(ctx).List("", 16); err != nil {
		out.Inventory = "error: " + err.Error()
	} else {
		out.Inventory = page.Outcome.String()
	}
	// content.read is the same serving-only right; the CLI opens no bytes.
	if reader, err := client.New(in.Endpoint).ResolveStorage(ctx, local); err != nil {
		out.Content = "unresolved: " + err.Error()
	} else if opened, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Open("sha256:" + ggufFixtureDigest); err != nil {
		out.Content = "error: " + err.Error()
	} else {
		out.Content = opened.Outcome.String()
	}
	run := func(command string, args ...string) string {
		var output, diagnostics strings.Builder
		if err := modelsHostCommand(command, append(args, "--endpoint", in.Endpoint, "--timeout", "30s"), &output, &diagnostics); err != nil {
			return fmt.Sprintf("%v %s%s", err, output.String(), diagnostics.String())
		}
		return "ok"
	}
	// Hosted by the store's name for the file; unhosted by the same name,
	// which the declaration's manifest id must be found from again.
	out.Host = run("models host", ggufFixtureStore+"/"+ggufFixtureFile, "--as", "qwen3.6-35b-a3b")
	out.Unhost = run("models unhost", ggufFixtureStore+"/"+ggufFixtureFile)
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("CLI-LOOKUP %s\n", encoded)
}
