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

func TestOpenCodeIntegrationPin(t *testing.T) {
	product := "{01234567-89AB-CDEF-0123-456789ABCDEF}"
	digest := strings.Repeat("a", 64)
	good := fmt.Sprintf(`{"schema":2,"release_tag":"v0.8.0","apps":[],"extensions":[{"id":"opencode","file":"opencode-0.8.0.msi","sha256":%q,"bytes":73435179,"version":"0.8.0","product_code":%q}]}`, digest, product)
	c := catalogForTarget("windows", "amd64")
	if err := projectAdopterAssets(&c, "windows", "amd64", []byte(good)); err != nil {
		t.Fatal(err)
	}
	want := DesktopIntegration{App: OpenCode, Title: "OpenCode", UpgradeCode: openCodeWatcherFixup.RepairUpgradeCode, File: "opencode-0.8.0.msi", URL: "https://github.com/openabstractions/redist/releases/download/v0.8.0/opencode-0.8.0.msi", SHA256: digest, Bytes: 73435179, ProductCode: product}
	if c.DesktopIntegration == nil || *c.DesktopIntegration != want {
		t.Fatalf("OpenCode pin = %+v, want %+v", c.DesktopIntegration, want)
	}
	signed := strings.Replace(good, `"product_code":`, `"upgrade_code":"`+want.UpgradeCode+`","product_code":`, 1)
	if err := projectAdopterAssets(&c, "windows", "amd64", []byte(signed)); err != nil || c.DesktopIntegration == nil || *c.DesktopIntegration != want {
		t.Fatalf("signed OpenCode pin = %+v (%v)", c.DesktopIntegration, err)
	}
	for _, bad := range []string{
		strings.Replace(signed, want.UpgradeCode, product, 1),
		strings.ReplaceAll(signed, "opencode", "other"),
		strings.ReplaceAll(signed, "opencode", "comfyui"),
		strings.Replace(good, `"product_code":`, `"upgrade_code":`, 1),
		strings.Replace(good, `"schema":2`, `"schema":1`, 1),
		strings.Replace(good, product, "invalid", 1),
		strings.Replace(good, "v0.8.0", "v0.8.1", 1),
		strings.Replace(good, "73435179", "134217729", 1),
		strings.Replace(good, "opencode-0.8.0.msi", "../opencode-0.8.0.msi", 1),
		strings.Replace(good, `"apps":[]`, `"apps":[],"external_url":"https://example.com"`, 1),
	} {
		if err := projectAdopterAssets(&c, "windows", "amd64", []byte(bad)); err == nil {
			t.Fatalf("accepted invalid package %s", bad)
		}
	}
	other := catalogForTarget("linux", "amd64")
	if err := projectAdopterAssets(&other, "linux", "amd64", []byte(good)); err != nil || other.DesktopIntegration != nil {
		t.Fatalf("unexpected non-Windows package: %+v (%v)", other.DesktopIntegration, err)
	}
}

func pinnedAppFixture() adopterAssetPin {
	commit := strings.Repeat("a", 40)
	return adopterAssetPin{
		ID: "comfyui", BinaryZIP: "ComfyUI-OA-windows-x64.zip",
		BinarySHA256: strings.Repeat("b", 64), BinaryBytes: 100,
		SourceZIP: "ComfyUI-OA-source.zip", SourceSHA256: strings.Repeat("c", 64), SourceBytes: 200,
		SourceCommit: commit, SourceURL: "https://github.com/openabstractions/abstractions/commit/" + commit,
		Signer: "unsigned", Version: "v0.4.0", Platform: "windows/amd64", PeakBytes: 1000,
		License: "GPL-3.0-only", Publisher: "openabstractions", InstallIdentity: "comfyui-oa",
		Action: "archive_per_user", RecordsSHA256: strings.Repeat("f", 64),
	}
}

func assetFixtureJSON(t *testing.T, apps ...adopterAssetPin) []byte {
	t.Helper()
	schema := 1
	if len(apps) > 0 && apps[0].Variant != "" {
		schema = 2
	}
	encoded, err := json.Marshal(adopterAssetPins{Schema: schema, ReleaseTag: "v0.4.0", Apps: apps})
	if err != nil {
		t.Fatal(err)
	}
	if schema == 2 {
		var document map[string]any
		if err := json.Unmarshal(encoded, &document); err != nil {
			t.Fatal(err)
		}
		for _, value := range document["apps"].([]any) {
			row := value.(map[string]any)
			for _, key := range []string{"source_zip", "source_sha256", "source_bytes", "signer", "records_sha256"} {
				delete(row, key)
			}
		}
		encoded, err = json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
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
	shared.ID = "comfyui"
	rows := []adopterAssetPin{shared}
	for _, schema := range []int{1, 2} {
		data := encode(adopterAssetPins{Schema: schema, ReleaseTag: "v0.4.0", Apps: rows})
		_, err := parseAdopterAssets(data)
		if err == nil {
			t.Fatalf("schema %d accepted the native row with shared archive fields", schema)
		}
		if schema == 1 && err.Error() != "comfyui requires the native application row" {
			t.Fatalf("schema 1 refusal changed: %v", err)
		}
	}
}

func TestAdopterPinsRejectMalformedAuthority(t *testing.T) {
	doc := nativeCatalogFixture(t)
	good := nativeJSON(t, doc)
	row := nativeRow(doc)
	twice := nativeCatalogFixture(t)
	twice["apps"] = append(twice["apps"].([]any), nativeRow(nativeCatalogFixture(t)))
	for _, raw := range [][]byte{
		[]byte(`{"schema":2,"schema":2,"release_tag":"v0.4.0","apps":[]}`),
		[]byte(`{"schema":2,"Schema":2,"release_tag":"v0.4.0","apps":[]}`),
		[]byte(`{"schema":2,"release_tag":"v0.4.0","apps":[],"unexpected":true}`),
		[]byte(`{"schema":3,"release_tag":"v0.4.0","apps":[]}`),
		[]byte(strings.Replace(string(good), `"binary_sha256":"`+row["binary_sha256"].(string)+`"`, `"binary_sha256":"bad"`, 1)),
		[]byte(strings.Replace(string(good), `"source_url":"`+row["source_url"].(string)+`"`, `"source_url":"https://example.com/source"`, 1)),
		[]byte(strings.Replace(string(good), `"binary_bytes":`, `"Binary_Bytes":`, 1)),
		nativeJSON(t, twice),
	} {
		if _, err := parseAdopterAssets(raw); err == nil {
			t.Fatalf("accepted malformed native app pins: %s", raw)
		}
	}
}

func TestComfyPortableRowRefusesBeforeCatalogProjection(t *testing.T) {
	c := catalogForTarget("windows", "amd64")
	before := c.Components[0]
	if err := projectAdopterAssets(&c, "windows", "amd64", assetFixtureJSON(t, pinnedAppFixture())); err == nil ||
		!strings.Contains(err.Error(), "native application row") {
		t.Fatalf("portable Comfy row accepted: %v", err)
	}
	if !reflect.DeepEqual(before, c.Components[0]) {
		t.Fatal("refused row changed the catalog")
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
	if pins.Apps[0].artifact(pins.ReleaseTag) != nil {
		t.Fatal("native row became a portable artifact")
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

// A backend's variant and Python version are the build's facts in its pin:
// another backend build's values validate with no code change.
func TestNativeBackendVersionsComeFromThePin(t *testing.T) {
	doc := nativeCatalogFixture(t)
	backend := nativeRow(doc)["backend"].(map[string]any)
	backend["variant"], backend["python_version"] = "linux-fixture", "3.13.17"
	if _, err := parseAdopterAssets(nativeJSON(t, doc)); err != nil {
		t.Fatalf("another backend build's declared versions: %v", err)
	}
}

func TestNativeDesktopCatalogRejectsMalformedBoundaries(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"legacy-schema":    func(d map[string]any) { d["schema"] = 1 },
		"portable-field":   func(d map[string]any) { nativeRow(d)["action"] = "" },
		"missing-resource": func(d map[string]any) { delete(nativeRow(d), "backend") },
		"wrong-variant":    func(d map[string]any) { nativeRow(d)["variant"] = "archive_per_user" },
		"wrong-source":     func(d map[string]any) { nativeRow(d)["source_url"] = "https://example.com/source" },
		"mutable-data": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["data_release"].(map[string]any)["tag"] = "LATEST"
		},
		"different-source-release": func(d map[string]any) {
			nativeRow(d)["corresponding_source"].(map[string]any)["data_release"] = map[string]any{"repository": "openabstractions/comfy-data", "tag": "other-valid-fixture"}
		},
		"foreign-data": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["data_release"].(map[string]any)["repository"] = "foreign/repo"
		},
		"short-python": func(d map[string]any) { nativeRow(d)["backend"].(map[string]any)["python_version"] = "3.12" },
		"named-python": func(d map[string]any) { nativeRow(d)["backend"].(map[string]any)["python_version"] = "latest" },
		"bad-variant":  func(d map[string]any) { nativeRow(d)["backend"].(map[string]any)["variant"] = "Win AMD" },
		"part-limit": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["archive"].(map[string]any)["parts"].([]any)[0].(map[string]any)["bytes"] = int64(maxReleaseAssetBytes)
		},
		"logical-limit": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["archive"].(map[string]any)["bytes"] = int64(8*1024*1024*1024 + 1)
		},
		"part-pin": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["archive"].(map[string]any)["parts"].([]any)[0].(map[string]any)["sha256"] = strings.Repeat("f", 64)
		},
		"bad-part-order": func(d map[string]any) {
			a := nativeRow(d)["backend"].(map[string]any)["archive"].(map[string]any)
			a["parts"].([]any)[0].(map[string]any)["name"] = "backend.7z.002"
		},
		"proof-name": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["provenance"].(map[string]any)["manifest"].(map[string]any)["name"] = "other.json"
		},
		"proof-size": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["provenance"].(map[string]any)["manifest"].(map[string]any)["bytes"] = 16*1024*1024 + 1
		},
		"unknown-nested": func(d map[string]any) {
			nativeRow(d)["backend"].(map[string]any)["data_release"].(map[string]any)["Tag"] = "v1"
		},
		"final-source-alias": func(d map[string]any) {
			a := nativeRow(d)["corresponding_source"].(map[string]any)["archive"].(map[string]any)
			a["name"] = "ComfyUI-OA.zip"
			a["parts"].([]any)[0].(map[string]any)["name"] = "ComfyUI-OA.zip"
		},
	} {
		t.Run(name, func(t *testing.T) {
			doc := nativeCatalogFixture(t)
			change(doc)
			if _, err := parseAdopterAssets(nativeJSON(t, doc)); err == nil {
				t.Fatal("accepted malformed native catalog")
			}
		})
	}
}
func TestNativeArchiveMultipartBoundaries(t *testing.T) {
	a := adopterArchiveSet{Name: "backend.7z", Format: "7z", Bytes: 2 * maxReleaseAssetBytes, SHA256: strings.Repeat("a", 64)}
	for i := 1; i <= 3; i++ {
		size := int64(maxReleaseAssetBytes - 1)
		if i == 3 {
			size = 2
		}
		a.Parts = append(a.Parts, adopterArchivePin{fmt.Sprintf("backend.7z.%03d", i), size, strings.Repeat("b", 64)})
	}
	if err := a.validate("7z", map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	a.Parts[1].Name = "backend.7z.001"
	if err := a.validate("7z", map[string]bool{}); err == nil {
		t.Fatal("accepted duplicate/noncontiguous parts")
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
		c := catalogForTarget(target[0], target[1])
		if c.DesktopIntegration != nil {
			t.Fatalf("%v: the empty catalogue offered a package: %+v", target, c.DesktopIntegration)
		}
	}
}
