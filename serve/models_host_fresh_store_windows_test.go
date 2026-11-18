package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
)

// A person copies a model into LM Studio's folder and runs `models host`
// at once, naming the object by the id a store read reports now. The
// manifest id covers the GGUF header's descriptor, and the catalogue's last
// read may predate the finished copy. The command's fresh catalogue read
// reads the stores again before it answers, and finds the object. The 0.9.1 preview's Sandbox chat
// turn failed here with "unknown_object: no store called lmstudio holds".
func TestModelsHostFindsAModelPutInANewStoreFolder(t *testing.T) {
	requireNativeModelHostRegistration(t)
	options := gatedRuntimeWith(t, nil)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	inventoryd := buildLocalStoresInventoryd(t)
	const store = "lmstudio"
	root := filepath.Join(t.TempDir(), ".lmstudio", "models")
	folder := filepath.Join(root, "oa-check", "smollm2-135m")
	config := filepath.Join(t.TempDir(), "inventory.json")
	raw, err := json.Marshal(map[string]any{"extra_roots": []map[string]string{{"store": store, "path": root, "holder": "", "expected_file_key": ""}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("fresh-store-%d", time.Now().UnixNano()%1_000_000_000)
	if out, err := runProvider(t, append([]string{"add", name, "--program", inventoryd, "--provider-endpoint", name,
		"--contract", storageInventorySource, "--store", store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken, "--arg", "--config", "--arg", config,
		"--arg", "--config-roots-only", "--arg", "--ignore-environment-roots"}, endpoint...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	eventually(t, 60*time.Second, "the source's store being accepted", func() bool {
		return len(providerStates(t, endpoint)[name].Accepted) > 0
	})
	// The catalogue has read the empty store before the folder exists.
	routes, err := client.New(options.endpoint).ResolveRouter(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routes.ModelsContext(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	var diagnostics strings.Builder

	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	file := "smollm2-135m.gguf"
	// The file is written in parts, as a copy of a large model is: the
	// folder's first change arrives while the file is still being written.
	f, err := os.Create(filepath.Join(folder, file))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(ggufHeader(map[string]string{"general.architecture": "llama", "general.size_label": "135M", "general.finetune": "Instruct"})); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	for range 144 {
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// The check, and a person, name the object by the id a store read
	// reports now.
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := inventory.List(t.Context(), "", 64)
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, m := range page.Manifests {
		if m.Manifest.Store == store {
			id = m.Manifest.ID
		}
	}
	if id == "" {
		t.Fatalf("the store lists no object: %+v", page)
	}
	var out strings.Builder
	if err := modelsHostCommand("models host", append([]string{store + "/" + id, "--as", "smollm2-135m",
		"--engine", unpinnedEngine(t), "--program", recordingModelHost(t, t.TempDir())}, endpoint...), &out, &diagnostics); err != nil {
		t.Fatalf("models host right after the file arrived: %v\n%s%s", err, out.String(), diagnostics.String())
	}
}

// ggufHeader is a GGUF v3 header with no tensors and the string keys given.
func ggufHeader(keys map[string]string) []byte {
	out := []byte("GGUF")
	out = binary.LittleEndian.AppendUint32(out, 3)
	out = binary.LittleEndian.AppendUint64(out, 0)
	out = binary.LittleEndian.AppendUint64(out, uint64(len(keys)))
	str := func(v string) {
		out = binary.LittleEndian.AppendUint64(out, uint64(len(v)))
		out = append(out, v...)
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		str(k)
		out = binary.LittleEndian.AppendUint32(out, 8)
		str(keys[k])
	}
	return out
}
