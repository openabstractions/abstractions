package setup

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestAdopterAssetsPassiveReleaseDeclaration(t *testing.T) {
	legacy := nativeJSON(t, nativeCatalogFixture(t))
	var document map[string]any
	if err := json.Unmarshal(legacy, &document); err != nil {
		t.Fatal(err)
	}
	document["release_admission"] = map[string]any{
		"schema": 1, "version": "0.8.0", "scope_sha256": strings.Repeat("d", 64),
		"delivery_accepted": false, "outcomes": map[string]any{
			"adopters": []any{map[string]any{"id": "lemonade", "target": "windows-x64", "state": "pending"}},
			"journeys": []any{map[string]any{"id": "W2-17a", "target": "web", "state": "pending"}}},
		"selections": []any{}, "capsule_sha256": strings.Repeat("e", 64),
	}
	current, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	base := Journal{}
	old, err := base.WithAdopterAssets(legacy)
	if err != nil {
		t.Fatalf("legacy catalogue: %v", err)
	}
	updated, err := base.WithAdopterAssets(current)
	if err != nil {
		t.Fatalf("catalogue with passive release declaration: %v", err)
	}
	if !reflect.DeepEqual(old.Catalog(), updated.Catalog()) {
		t.Fatal("passive release declaration changed Setup catalog behavior")
	}
	// Release metadata supplies no new artifact or installation authority.
	document["release_admission"] = map[string]any{"delivery_accepted": true, "install": "unreviewed-program"}
	claimed, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	ignored, err := base.WithAdopterAssets(claimed)
	if err != nil || !reflect.DeepEqual(old.Catalog(), ignored.Catalog()) {
		t.Fatalf("opaque release claim affected Setup catalog: %v", err)
	}
	document["linux_packages"] = []any{map[string]any{"app": "claude", "title": "Claude", "version": "0.9.1",
		"platform": "linux-x64", "file": "OpenAbstractions-for-Claude-0.9.1-linux-x64.tar.gz",
		"sha256": strings.Repeat("f", 64), "bytes": 1}}
	linux, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if listed, err := base.WithAdopterAssets(linux); err != nil || !reflect.DeepEqual(old.Catalog(), listed.Catalog()) {
		t.Fatalf("Linux app package rows affected Setup catalog: %v", err)
	}
	delete(document, "linux_packages")
	for _, field := range []string{"unexpected", "Release_Admission"} {
		t.Run(field, func(t *testing.T) {
			document[field] = true
			raw, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := base.WithAdopterAssets(raw); err == nil {
				t.Fatal("unknown top-level catalogue field was accepted")
			}
			delete(document, field)
		})
	}
}

// A release extension with a Windows Installer identity is an app's own
// desktop integration package: Setup leaves it out and offers none.
func TestDesktopIntegrationExtensionIsLeftOut(t *testing.T) {
	product := "{01234567-89AB-CDEF-0123-456789ABCDEF}"
	digest := strings.Repeat("a", 64)
	data := fmt.Sprintf(`{"schema":2,"release_tag":"v0.8.0","apps":[],"extensions":[{"id":"fixture-agent","file":"fixture-agent-0.8.0.msi","sha256":%q,"bytes":73435179,"version":"0.8.0","product_code":%q}]}`, digest, product)
	c := catalogForTarget("windows", "amd64")
	before := len(c.Components)
	if err := projectAdopterAssets(&c, "windows", "amd64", []byte(data)); err != nil {
		t.Fatal(err)
	}
	if len(c.Components) != before {
		t.Fatalf("the extension became a component: %+v", c.Components)
	}
	for _, choice := range c.Choices {
		if choice.Application {
			t.Fatalf("the catalog has an app choice: %+v", choice)
		}
	}
}

func assetFixtureJSON(t *testing.T, apps ...adopterAssetPin) []byte {
	t.Helper()
	rows := []json.RawMessage{}
	for _, app := range apps {
		row, err := json.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	encoded, err := json.Marshal(adopterAssetPins{Schema: 1, ReleaseTag: "v0.4.0", Apps: rows})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// An earlier release's ComfyUI integration row still reads and pins
// nothing: the app's own installer installs its integration. A malformed
// row refuses the document.
func TestTheComfyExtensionRowIsPassive(t *testing.T) {
	good := `{"schema":2,"release_tag":"v0.8.0","apps":[],"extensions":[{"id":"comfyui","file":"comfyui-0.8.0.msi","sha256":"` + strings.Repeat("a", 64) + `","bytes":10,"version":"0.8.0"}]}`
	connector := strings.Replace(good, `"version":"0.8.0"}`, `"version":"0.8.0","connector_sha256":"`+strings.Repeat("b", 64)+`","connector_bytes":4}`, 1)
	for _, document := range []string{good, connector} {
		c := catalogForTarget("windows", "amd64")
		before := catalogForTarget("windows", "amd64")
		// The document's integration entries replace the catalog's; this
		// one declares none.
		before.IntegrationReleases = nil
		if err := projectAdopterAssets(&c, "windows", "amd64", []byte(document)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c, before) {
			t.Fatalf("the integration row changed the install catalog: %s", document)
		}
	}
	for _, bad := range []string{
		strings.Replace(good, `comfyui-0.8.0.msi`, `comfyui-0.8.0.exe`, 1),
		strings.Replace(good, `"bytes":10`, `"bytes":0`, 1),
		strings.Replace(good, `"version":"0.8.0"`, `"version":""`, 1),
		strings.Replace(good, `"version":"0.8.0"}`, `"version":"0.8.0","url":"https://example.com"}`, 1),
		strings.Replace(good, `"version":"0.8.0"}`, `"version":"0.8.0","connector_sha256":"`+strings.Repeat("b", 64)+`"}`, 1),
		strings.Replace(good, `"version":"0.8.0"}`, `"version":"0.8.0","connector_sha256":"xyz","connector_bytes":4}`, 1),
		strings.Replace(good, `"version":"0.8.0"}`, `"version":"0.8.0","connector_sha256":"`+strings.Repeat("b", 64)+`","connector_bytes":67108864}`, 1),
	} {
		if _, err := parseAdopterAssets([]byte(bad)); err == nil {
			t.Fatalf("accepted a malformed extension pin: %s", bad)
		}
	}
}

func TestAdopterArchiveRolesKeepLegacyAndRetainedRowsDistinct(t *testing.T) {
	commit := strings.Repeat("a", 40)
	shared := adopterAssetPin{
		ID: "pytorch", BinaryZIP: "shared-engine.zip", BinaryBytes: 100, BinarySHA256: strings.Repeat("b", 64),
		SourceZIP: "shared-source.zip", SourceBytes: 50, SourceSHA256: strings.Repeat("c", 64),
		SourceCommit: commit, SourceURL: "https://github.com/example/engine/commit/" + commit,
		Signer: "unsigned", Version: "0.8.0", Platform: "windows/amd64", PeakBytes: 200,
		License: "MIT", Publisher: "fixture", Action: "archive_per_user", InstallIdentity: "pt",
	}
	encode := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var native struct{ Apps []json.RawMessage }
	if err := json.Unmarshal(nativeJSON(t, nativeCatalogFixture(t)), &native); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []int{1, 2} {
		t.Run(fmt.Sprint(schema), func(t *testing.T) {
			rows := []json.RawMessage{encode(shared)}
			if schema == 2 {
				rows = append(rows, native.Apps...)
			}
			data := encode(map[string]any{"schema": schema, "release_tag": "v0.4.0", "apps": rows})
			c := Catalog{Components: []Component{{ID: "PYTORCH-ENGINE", Pending: "waiting"}, {ID: "comfyui-app", Pending: "retired"}}}
			if err := projectAdopterAssets(&c, "windows", "amd64", data); err != nil {
				t.Fatal(err)
			}
			if c.Components[0].Artifact == nil || c.Components[0].Artifact.SHA256 != shared.BinarySHA256 ||
				c.Components[0].Pending != "" || c.Components[1].Artifact != nil || c.Components[1].Pending != "retired" {
				t.Fatalf("archive admission projected the wrong components: %+v", c.Components)
			}
		})
	}
	// An app's row in the archive's shape is the app package's own
	// metadata: Setup leaves it unread and pins nothing from it.
	shared.ID = "comfyui"
	for _, schema := range []int{1, 2} {
		data := encode(adopterAssetPins{Schema: schema, ReleaseTag: "v0.4.0", Apps: []json.RawMessage{encode(shared)}})
		c := Catalog{Components: []Component{{ID: "PYTORCH-ENGINE", Pending: "waiting"}, {ID: "comfyui-app", Pending: "retired"}}}
		if err := projectAdopterAssets(&c, "windows", "amd64", data); err != nil {
			t.Fatalf("schema %d: %v", schema, err)
		}
		if c.Components[0].Artifact != nil || c.Components[1].Artifact != nil {
			t.Fatalf("schema %d: an app's row pinned a component: %+v", schema, c.Components)
		}
	}
}

func TestAdopterPinsRejectMalformedAuthority(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{"schema":2,"schema":2,"release_tag":"v0.4.0","apps":[]}`),
		[]byte(`{"schema":2,"Schema":2,"release_tag":"v0.4.0","apps":[]}`),
		[]byte(`{"schema":2,"release_tag":"v0.4.0","apps":[],"unexpected":true}`),
		[]byte(`{"schema":3,"release_tag":"v0.4.0","apps":[]}`),
	} {
		if _, err := parseAdopterAssets(raw); err == nil {
			t.Fatalf("accepted malformed native app pins: %s", raw)
		}
	}
}

func nativeCatalogFixture(t *testing.T) map[string]any {
	t.Helper()
	pin := func(name string, size int64) map[string]any {
		return map[string]any{"name": name, "bytes": size, "sha256": strings.Repeat("a", 64)}
	}
	archive := func(name, format string) map[string]any {
		p := pin(name, 10)
		return map[string]any{"name": name, "bytes": int64(10), "sha256": p["sha256"], "format": format, "parts": []any{p}}
	}
	data := map[string]any{"repository": "openabstractions/comfy-data", "tag": "backend-0.8.0-fixture"}
	commit := strings.Repeat("b", 40)
	return map[string]any{"schema": 2, "release_tag": "v0.8.0", "apps": []any{map[string]any{
		"id": "comfyui", "variant": "oa-comfyui-desktop", "binary_zip": "ComfyUI-OA.zip", "binary_bytes": 100, "binary_sha256": strings.Repeat("c", 64), "source_commit": commit, "source_url": "https://github.com/openabstractions/adopter-comfyui/commit/" + commit, "version": "v0.8.0", "platform": "windows/amd64", "peak_bytes": 1000, "license": "AGPL-3.0-or-later", "publisher": "openabstractions",
		"corresponding_source": map[string]any{"archive": archive("Desktop-source.zip", "zip"), "data_release": data},
		"backend":              map[string]any{"schema": 2, "variant": "win-amd", "comfyui_ref": commit, "python_version": "3.12.10", "archive": archive("backend.7z", "7z"), "corresponding_source": archive("backend-source.zip", "zip"), "data_release": data, "provenance": map[string]any{"producer_receipt": pin("backend-producer.json", 10), "input_descriptor": pin("backend-inputs.json", 10), "manifest": pin("backend-manifest.json", 10), "backend_policy": pin("backend-amd-v1.json", 10)}},
	}}}
}
func nativeRow(doc map[string]any) map[string]any { return doc["apps"].([]any)[0].(map[string]any) }
func nativeJSON(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	b, e := json.Marshal(doc)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestNativeDesktopCatalogIsPassive(t *testing.T) {
	doc := nativeCatalogFixture(t)
	raw := nativeJSON(t, doc)
	pins, err := parseAdopterAssets(raw)
	if err != nil {
		t.Fatal(err)
	}
	if pins.shared != nil {
		t.Fatal("an app's row became the shared archive")
	}
	for _, target := range [][2]string{{"windows", "amd64"}, {"linux", "amd64"}, {"windows", "arm64"}} {
		c := catalogForTarget(target[0], target[1])
		before := catalogForTarget(target[0], target[1])
		if target == [2]string{"windows", "amd64"} {
			// The document's integration entries replace the catalog's;
			// this one declares none.
			before.IntegrationReleases = pins.Integrations
		}
		if err := projectAdopterAssets(&c, target[0], target[1], raw); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c, before) {
			t.Fatal("passive native metadata changed install catalog")
		}
	}
	// The declaration remains opaque even when its keys resemble resource fields.
	doc["release_admission"] = map[string]any{"archive": map[string]any{"claim": "opaque"}}
	if _, err := parseAdopterAssets(nativeJSON(t, doc)); err != nil {
		t.Fatal(err)
	}
}

// The embedded catalogue is empty: the core Panel builds without a generated
// catalogue, and every app and integration package reads as not offered.
func TestEmbeddedCatalogueOffersNoApp(t *testing.T) {
	pins, err := parseAdopterAssets(adopterAssetsJSON)
	if err != nil || len(pins.Apps) != 0 || len(pins.Extensions) != 0 {
		t.Fatalf("embedded catalogue: %+v %v", pins, err)
	}
	for _, target := range [][2]string{{"windows", "amd64"}, {"windows", "arm64"}, {"darwin", "arm64"}, {"linux", "amd64"}} {
		if c := catalogForTarget(target[0], target[1]); c.Validate() != nil {
			t.Fatalf("%v: the empty catalogue is invalid: %v", target, c.Validate())
		}
	}
}
