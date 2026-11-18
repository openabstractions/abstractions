//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// A reader's damage report never forgets a good file: the inventory's owner
// hashes the file itself and keeps the digest its bytes have. The runtime
// starts with its registry, the built inventoryd reads an LM Studio store in
// the test account's home, and every call goes through inventory@1.
func TestReportedDamageNeverForgetsAGoodFile(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	person := t.TempDir()
	if err := personfolders.Under(person, t.Setenv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OA_TEST_PERSON", person)
	// inventoryd hashes every file of the machine's ASUS stores under
	// ProgramData before the fixture's; the test's ProgramData holds none.
	t.Setenv("ProgramData", filepath.Join(person, "ProgramData"))
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".lmstudio", "models", "fixture", "damage", "damage.gguf")
	body := append(ggufHeader(map[string]string{"general.architecture": "llama", "general.name": "damage"}), bytes.Repeat([]byte{7}, 4096)...)
	writeStateFile(t, file, string(body))
	sum := sha256.Sum256(body)
	real := "sha256:" + hex.EncodeToString(sum[:])
	record := storeconfig.DigestRecordPath(runtime.GOOS, home, os.Getenv)

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	const name, store = "damage-local-stores", "lmstudio"
	if out, err := runProvider(t, append([]string{"add", name, "--program", buildLocalStoresInventoryd(t),
		"--provider-endpoint", "damage_local_stores", "--contract", storageInventorySource, "--store", store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken}, endpoint...)...); err != nil {
		t.Fatalf("declare inventoryd: %v\n%s", err, out)
	}
	eventuallyInTest(t, "inventoryd accepted for the LM Studio store", func() bool {
		state := providerStates(t, endpoint)[name]
		return state.Readiness == wire.DeclarationReadinessReady && slices.Equal(state.Accepted, []string{"store:" + store})
	})
	grant := func(action, resource string) {
		t.Helper()
		if reply, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", action,
			"--resource", resource, "--endpoint", options.endpoint); err != nil || reply.Outcome != "applied" {
			t.Fatalf("grant %s on %s: %+v %v", action, resource, reply, err)
		}
	}
	grant(inventoryReadAction, storageservice.InventoryResource)
	ctx := t.Context()
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	report := func(digest string) content.DamageReportOutcome {
		t.Helper()
		report, err := inventory.WithContext(ctx).ReportDamage(digest, "")
		if err != nil {
			t.Fatalf("report %s: %v", digest, err)
		}
		return report.Outcome
	}
	if got := report(real); got != content.DamageReportOutcomeNotFound {
		t.Fatalf("a caller without content.read reads %s, want not_found", got)
	}
	// content.read decides per digest: a listing shows a hashed file to a
	// caller that may read its digest.
	grant(contentReadAction, real)

	// The listing names the file; Holders on its manifest asks for its hash.
	id := ""
	eventuallyInTest(t, "the fixture model listed", func() bool {
		page, err := inventory.WithContext(ctx).ListStore(store, "", 64)
		if err != nil {
			return false
		}
		for _, m := range page.Manifests {
			for _, e := range m.Manifest.Entries {
				if filepath.Base(filepath.FromSlash(e.Locator)) == "damage.gguf" {
					id = m.Manifest.ID
				}
			}
		}
		return id != ""
	})
	// A manifest's id covers its entries' digests, so the fixture's model
	// is known by its file once its hash is recorded.
	namesFixture := func(m content.Manifest) bool {
		return slices.ContainsFunc(m.Entries, func(e content.Entry) bool {
			return filepath.Base(filepath.FromSlash(e.Locator)) == "damage.gguf"
		})
	}
	found := func(digest string) bool {
		t.Helper()
		page, err := inventory.WithContext(ctx).Find(digest)
		return err == nil && page.Outcome == content.InventoryOutcomePage && len(page.Manifests) == 1 && namesFixture(page.Manifests[0].Manifest)
	}
	eventuallyInTest(t, "the file hashed and found by its digest", func() bool {
		//unchecked: Holders only asks for the hash; Find below answers whether it ran
		_, _ = inventory.WithContext(ctx).Holders(id)
		return found(real)
	})

	// A report on a good file: the owner rechecks it and keeps its digest.
	if got := report(real); got != content.DamageReportOutcomeAccepted {
		t.Fatalf("report on a good file: %s", got)
	}
	eventuallyInTest(t, "the recheck recorded", func() bool {
		e, ok := recordEntry(t, record, file)
		return ok && e.Rechecked && "sha256:"+e.SHA256 == real
	})
	if !found(real) {
		t.Fatal("a report on a good file changed what Find answers")
	}
	before, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if got := report(real); got != content.DamageReportOutcomeAccepted {
		t.Fatalf("second report: %s", got)
	}
	if after, err := os.ReadFile(record); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a second report at the same stamp hashed the file again: %v", err)
	}

	// A record that names other bytes than the file holds: a report makes the
	// owner hash it, Find stops listing the wrong digest, and the file stays.
	wrongSum := sha256.Sum256([]byte("other bytes"))
	wrong := "sha256:" + hex.EncodeToString(wrongSum[:])
	grant(contentReadAction, wrong)
	rewriteRecord(t, record, file, wrong[len("sha256:"):])
	eventuallyInTest(t, "the wrong record listed", func() bool { return found(wrong) })
	if got := report(wrong); got != content.DamageReportOutcomeAccepted {
		t.Fatalf("report on a damaged record: %s", got)
	}
	eventuallyInTest(t, "the file listed under the digest its bytes have", func() bool { return !found(wrong) && found(real) })
	if kept, err := os.ReadFile(file); err != nil || !bytes.Equal(kept, body) {
		t.Fatalf("a damage report changed the file: %v", err)
	}
}

type damageRecordEntry struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Rechecked bool   `json:"rechecked"`
}

// recordEntry reads the digest record's entry for the file at path.
func recordEntry(t *testing.T, record, path string) (damageRecordEntry, bool) {
	t.Helper()
	b, err := os.ReadFile(record)
	if err != nil {
		return damageRecordEntry{}, false
	}
	var doc struct {
		Files []damageRecordEntry `json:"files"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return damageRecordEntry{}, false
	}
	for _, e := range doc.Files {
		if same, err := fileid.SameFile(e.Path, path); err == nil && same {
			return e, true
		}
	}
	return damageRecordEntry{}, false
}

// rewriteRecord sets the record's digest for the file at path to sum and
// clears its rechecked mark, keeping every other field.
func rewriteRecord(t *testing.T, record, path, sum string) {
	t.Helper()
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	files, _ := doc["files"].([]any)
	changed := false
	for _, f := range files {
		e, _ := f.(map[string]any)
		p, _ := e["path"].(string)
		if same, err := fileid.SameFile(p, path); err == nil && same {
			e["sha256"] = sum
			delete(e, "rechecked")
			changed = true
		}
	}
	if !changed {
		t.Fatal("the record names no entry for the fixture file")
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A file its store names by a digest, as Hugging Face and Ollama name their
// blobs, is listed under the digest its bytes have once a damage report's
// recheck found other bytes; a good file named by its digest stays as it is.
func TestReportedDamageOfANamedFileListsItsRealDigest(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	person := t.TempDir()
	if err := personfolders.Under(person, t.Setenv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OA_TEST_PERSON", person)
	// inventoryd hashes every file of the machine's ASUS stores under
	// ProgramData before the fixture's; the test's ProgramData holds none.
	t.Setenv("ProgramData", filepath.Join(person, "ProgramData"))
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ollama := filepath.Join(home, ".ollama", "models")
	hub := filepath.Join(home, ".cache", "huggingface", "hub")
	t.Setenv("OLLAMA_MODELS", ollama)
	t.Setenv("HF_HUB_CACHE", hub)
	t.Setenv("HUGGINGFACE_HUB_CACHE", "")
	t.Setenv("HF_HOME", "")
	digestOf := func(b []byte) string {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	type named struct {
		store, path, named, real string
		body                     []byte
	}
	var files []named
	place := func(store string, at func(hex string) string, body []byte, damaged bool) {
		name := digestOf(body)
		if damaged {
			body = append(slices.Clone(body), 1)
		}
		p := at(name)
		writeStateFile(t, p, string(body))
		files = append(files, named{store: store, path: p, named: "sha256:" + name, real: "sha256:" + digestOf(body), body: body})
	}
	ollamaBlob := func(h string) string { return filepath.Join(ollama, "blobs", "sha256-"+h) }
	hubBlob := func(h string) string { return filepath.Join(hub, "models--fixture--damage", "blobs", h) }
	place("ollama", ollamaBlob, bytes.Repeat([]byte("good ollama "), 64), false)
	place("ollama", ollamaBlob, bytes.Repeat([]byte("bad ollama "), 64), true)
	place("huggingface", hubBlob, bytes.Repeat([]byte("good hub "), 64), false)
	place("huggingface", hubBlob, bytes.Repeat([]byte("bad hub "), 64), true)

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	const name = "damage-named-stores"
	if out, err := runProvider(t, append([]string{"add", name, "--program", buildLocalStoresInventoryd(t),
		"--provider-endpoint", "damage_named_stores", "--contract", storageInventorySource, "--store", "ollama", "--store", "huggingface",
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken}, endpoint...)...); err != nil {
		t.Fatalf("declare inventoryd: %v\n%s", err, out)
	}
	eventuallyInTest(t, "inventoryd accepted for both stores", func() bool {
		state := providerStates(t, endpoint)[name]
		return state.Readiness == wire.DeclarationReadinessReady && len(state.Accepted) == 2
	})
	grant := func(action, resource string) {
		t.Helper()
		if reply, err := runRightsCommand(t, "grant", "--program", probeSelf().Program, "--action", action,
			"--resource", resource, "--endpoint", options.endpoint); err != nil || reply.Outcome != "applied" {
			t.Fatalf("grant %s on %s: %+v %v", action, resource, reply, err)
		}
	}
	grant(inventoryReadAction, storageservice.InventoryResource)
	// The inventory lists a record only to a caller that may read its
	// digest: an exact-digest rule for each name and each real digest.
	for _, f := range files {
		grant(contentReadAction, f.named)
		if f.real != f.named {
			grant(contentReadAction, f.real)
		}
	}
	ctx := t.Context()
	inventory, err := client.New(options.endpoint).ResolveStorageInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	listed := func(digest, path string) bool {
		t.Helper()
		page, err := inventory.WithContext(ctx).Find(digest)
		if err != nil || page.Outcome != content.InventoryOutcomePage {
			return false
		}
		for _, o := range page.Objects {
			if filepath.Base(filepath.FromSlash(o.Object.Locator)) == filepath.Base(path) {
				return true
			}
		}
		return false
	}
	for _, f := range files {
		eventuallyInTest(t, "the blob listed by its name", func() bool { return listed(f.named, f.path) })
	}
	for _, f := range files {
		report, err := inventory.WithContext(ctx).ReportDamage(f.named, "")
		if outcome := report.Outcome; err != nil || outcome != content.DamageReportOutcomeAccepted {
			t.Fatalf("report %s in %s: %s %v", f.named, f.store, outcome, err)
		}
	}
	for _, f := range files {
		if f.named == f.real {
			eventuallyInTest(t, "the good blob rechecked", func() bool {
				e, ok := recordEntry(t, storeconfig.DigestRecordPath(runtime.GOOS, home, os.Getenv), f.path)
				return ok && e.Rechecked
			})
			if !listed(f.named, f.path) {
				t.Fatalf("a report on a good %s blob changed what Find answers", f.store)
			}
			continue
		}
		eventuallyInTest(t, "the damaged blob listed under its real digest", func() bool {
			return !listed(f.named, f.path) && listed(f.real, f.path)
		})
	}
	for _, f := range files {
		if kept, err := os.ReadFile(f.path); err != nil || !bytes.Equal(kept, f.body) {
			t.Fatalf("a damage report changed %s: %v", f.path, err)
		}
	}
}
