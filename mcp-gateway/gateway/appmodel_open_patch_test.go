package gateway

import (
	"encoding/json"
	"testing"
)

// The open follow applies FAC-M6 patches to the startup projection.
func TestApplyJSONPatchFollowsRFC6902(t *testing.T) {
	for _, c := range []struct{ doc, patch, want string }{
		{`{"entities":{"backend":{"properties":{"phase":"launching"}}}}`,
			`[{"op":"replace","path":"/entities/backend/properties/phase","value":"running"}]`,
			`{"entities":{"backend":{"properties":{"phase":"running"}}}}`},
		{`{"entities":{}}`, `[{"op":"add","path":"/entities/a~1b","value":{"properties":{"phase":"listening"}}}]`,
			`{"entities":{"a/b":{"properties":{"phase":"listening"}}}}`},
		{`{"collections":{"":{"node":["a","b"]}}}`,
			`[{"op":"add","path":"/collections//node/1","value":"c"},{"op":"remove","path":"/collections//node/0"},{"op":"add","path":"/collections//node/-","value":"d"}]`,
			`{"collections":{"":{"node":["c","b","d"]}}}`},
		{`{"a":{"x":1},"b":{}}`, `[{"op":"move","from":"/a/x","path":"/b/y"},{"op":"copy","from":"/b","path":"/c"},{"op":"test","path":"/c/y","value":1}]`,
			`{"a":{},"b":{"y":1},"c":{"y":1}}`},
	} {
		var doc any
		if err := json.Unmarshal([]byte(c.doc), &doc); err != nil {
			t.Fatal(err)
		}
		out, err := applyJSONPatch(doc, []byte(c.patch))
		if err != nil {
			t.Fatalf("%s: %v", c.patch, err)
		}
		raw, _ := json.Marshal(out)
		var got, want any
		_ = json.Unmarshal(raw, &got)
		_ = json.Unmarshal([]byte(c.want), &want)
		if gotRaw, _ := json.Marshal(got); string(gotRaw) != string(mustJSON(want)) {
			t.Fatalf("%s: %s, want %s", c.patch, gotRaw, c.want)
		}
	}
	var doc any = map[string]any{"a": 1.0}
	for _, bad := range []string{`[{"op":"remove","path":"/b"}]`, `[{"op":"test","path":"/a","value":2}]`, `[{"op":"add","path":"a","value":1}]`} {
		if _, err := applyJSONPatch(doc, []byte(bad)); err == nil {
			t.Fatalf("%s applied", bad)
		}
	}
	if doc.(map[string]any)["a"] != 1.0 {
		t.Fatal("a failed patch changed the document")
	}
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
