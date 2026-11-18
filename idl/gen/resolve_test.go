package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// resolveTargetDefinitions are the definitions the Go aggregate line of
// scripts/generate.targets covers, the widest set of any language.
func resolveTargetDefinitions(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(privateInput(t, "..", "..", "scripts", "generate.targets"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) > 3 && f[2] == "go" && f[3] == "--resolve-only" {
			defs := []string{f[0]}
			for _, a := range f[4:] {
				if strings.HasPrefix(a, "--resolve-from=") {
					defs = append(defs, strings.TrimPrefix(a, "--resolve-from="))
				}
			}
			return defs
		}
	}
	t.Fatal("scripts/generate.targets declares no Go resolve line")
	return nil
}

// The derived names of every covered service, in five languages, match the
// committed table testdata/resolve_names.tsv (rulings 2026-11-24
// generated-only-2, 1). OA_UPDATE_RESOLVE_NAMES=1 rewrites the table.
func TestResolveNamesMatchCommittedTable(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	names, err := readSDKNames(filepath.Join(root, "idl", "sdk_names.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, rel := range resolveTargetDefinitions(t) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		def, err := loadDefinition(path)
		if err != nil {
			t.Fatal(err)
		}
		rs, err := resolveServices(def, path, names)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			row := []string{r.Svc.WireName}
			for _, lang := range []string{"go", "python", "cpp", "rust", "javascript"} {
				row = append(row, resolverName(lang, r), contractName(lang, r))
			}
			rows = append(rows, strings.Join(row, "\t"))
		}
	}
	sort.Strings(rows)
	got := "# wire name, then resolver and contract constant in go, python, cpp, rust, javascript\n" + strings.Join(rows, "\n") + "\n"
	table := filepath.Join("testdata", "resolve_names.tsv")
	if os.Getenv("OA_UPDATE_RESOLVE_NAMES") == "1" {
		if err := os.WriteFile(table, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(table)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Fatalf("derived names differ from %s; rerun with OA_UPDATE_RESOLVE_NAMES=1 and review the diff", table)
	}
	for _, lang := range []string{"go", "python", "cpp", "rust", "javascript"} {
		var all []resolved
		for _, rel := range resolveTargetDefinitions(t) {
			path := filepath.Join(root, filepath.FromSlash(rel))
			def, _ := loadDefinition(path)
			rs, _ := resolveServices(def, path, names)
			all = append(all, rs...)
		}
		if err := checkResolveNames(lang, all); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
	}
}

// S1 writes a profile equal to the capability once, S2 drops facade, a
// version above 1 adds v<n>, and a name row replaces the words.
func TestResolveDerivation(t *testing.T) {
	for wire, want := range map[string]string{
		"abstraction.router/router@1":                "Router",
		"abstraction.facade/registry@2":              "RegistryV2",
		"abstraction.logging/sink@1":                 "LoggingSink",
		"abstraction.asks/application@2":             "AsksApplicationV2",
		"abstraction.credentials/holder@2":           "CredentialsHolderV2",
		"abstraction.storage/content-reader@1":       "StorageContentReader",
		"abstraction.applications/operator@1":        "ApplicationsOperator",
		"abstraction.inference/selection-operator@2": "InferenceSelectionOperatorV2",
	} {
		words, err := derivedWords(wire)
		if err != nil {
			t.Fatal(err)
		}
		if got := pascalWords(words); got != want {
			t.Errorf("%s: %s, want %s", wire, got, want)
		}
	}
	names := &sdkNames{rows: []sdkNameRow{{1, "abstraction.storage/content-writer@1", "python", "name", "StorageWriter", ""}}}
	def := &Definition{Services: []Service{{Name: "ContentWriter", WireName: "abstraction.storage/content-writer@1"}}}
	rs, err := resolveServices(def, "", names)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolverName("python", rs[0]); got != "resolve_storage_writer" {
		t.Errorf("name row: %s", got)
	}
	if got := resolverName("go", rs[0]); got != "ResolveStorageContentWriter" {
		t.Errorf("a row of another language applied: %s", got)
	}
	if got := contractName("cpp", rs[0]); got != "kStorageContentWriterContract" {
		t.Errorf("cpp constant: %s", got)
	}
	if got := contractName("javascript", rs[0]); got != "storageContentWriterContract" {
		t.Errorf("javascript constant: %s", got)
	}
}

// Two services whose names differ only in case are refused, and so is a
// row with an unknown wire name or language.
func TestResolveRefusals(t *testing.T) {
	def := &Definition{Services: []Service{
		{Name: "A", WireName: "abstraction.x/a-b@1"},
		{Name: "B", WireName: "abstraction.x/ab@1"},
	}}
	names := &sdkNames{rows: []sdkNameRow{{1, "abstraction.x/ab@1", "go", "name", "XAB", ""}}}
	rs, err := resolveServices(def, "", names)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkResolveNames("go", rs); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("case-insensitive collision accepted: %v", err)
	}
	dir := t.TempDir()
	for _, row := range []string{"abstraction.x/a@1\tperl\tname\tX\n", "nonsense\tgo\tname\tX\n", "abstraction.x/a@1\tgo\tlabel\tX\n"} {
		p := filepath.Join(dir, "names.tsv")
		if err := os.WriteFile(p, []byte(row), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readSDKNames(p); err == nil {
			t.Errorf("row %q accepted", row)
		}
	}
	known := &sdkNames{path: "t", rows: []sdkNameRow{{1, "abstraction.x/gone@1", "go", "name", "Gone", ""}}}
	if err := known.checkKnown("go", map[string]bool{"abstraction.x/a@1": true}); err == nil {
		t.Fatal("a row naming no covered service was accepted")
	}
}

// A key of each form meets every keyed argument's bounds, a form that does
// not is refused, and a caller-formed method is named and not served
// (rulings 2026-11-24 generated-only-2, 2).
func TestIdempotencyKeyForms(t *testing.T) {
	svc := func(form, method string, bound string) string {
		ann := ""
		if form != "" {
			ann = `, idempotency_key_form = "` + form + `"`
		}
		return "struct R {\n 1: required string id\n} (unknown_fields = \"refuse\")\nservice S {\n R Call(1: string key (length = \"" + bound + "\", pattern = \"no_control\")) (idempotency_key = \"key\")" + method + "\n} (wire_name = \"abstraction.test/apply@3\"" + ann + ")\n"
	}
	for _, c := range []struct {
		form, method, bound string
		want                string
		err                 bool
	}{
		{"", "", "1..128", "32 base64url", false},
		{"timed", "", "1..128", "a3.<unix ms>", false},
		{"timed", "", "1..48", "", true},
		{"", "", "1..16", "", true},
		{"timed", "\n R Report(1: string key (length = \"0..48\")) (idempotency_key = \"key\", idempotency_key_from = \"caller\")", "1..128", "S.Report", false},
		{"timed", "\n R Report(1: string key (length = \"0..48\")) (idempotency_key = \"key\")", "1..128", "", true},
	} {
		def, err := parse(boundHead + doc + svc(c.form, c.method, c.bound))
		if err != nil {
			t.Fatal(err)
		}
		key, err := definitionKey(def)
		if c.err {
			if err == nil {
				t.Errorf("%+v: accepted", c)
			}
			continue
		}
		if err != nil || key == nil || !strings.Contains(key.describe(), c.want) {
			t.Errorf("%+v: %v %v", c, key, err)
		}
	}
	if _, err := parse(boundHead + doc + "struct R {\n 1: required string id\n} (unknown_fields = \"refuse\")\nservice S {\n R Read(1: string id) (readonly = \"true\", idempotency_key_from = \"caller\")\n} (wire_name = \"abstraction.test/read@1\")\n"); err == nil {
		t.Error("idempotency_key_from on an unkeyed method accepted")
	}
}

// members = "one" belongs to the document, whose members are all optional
// and absent, and every backend's document decoder checks it.
func TestMembersOne(t *testing.T) {
	src := boundHead + "struct A {\n 1: required string id\n} (unknown_fields = \"refuse\")\nstruct Doc {\n 1: optional A a (omit = \"absent\")\n 2: optional A b (omit = \"absent\")\n} (document = \"true\", members = \"one\", unknown_fields = \"refuse\")\n"
	def, err := parse(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"go", "python", "cpp", "rust", "javascript"} {
		if check := membersOneCheck(def, lang); !strings.Contains(check, "member_count") {
			t.Errorf("%s emits no member_count check", lang)
		}
	}
	for _, bad := range []string{
		strings.Replace(src, `document = "true", members = "one"`, `document = "true", members = "two"`, 1),
		strings.Replace(src, `(omit = "absent")`+"\n 2:", `(omit = "zero")`+"\n 2:", 1),
	} {
		if _, err := parse(bad); err == nil {
			t.Error("an invalid members declaration was accepted")
		}
	}
}

// boundHead is head with the refusals a constraint and a one-member check need.
var boundHead = strings.Replace(head, refusals, `refusal {
   1: malformed        (stage = "grammar")
   2: bad_string       (stage = "grammar")
   3: number_spelling  (stage = "grammar")
   4: wrong_type       (stage = "grammar")
   5: bad_timestamp    (stage = "grammar")
   6: depth_exceeded   (stage = "grammar")
   7: duplicate_key    (stage = "grammar")
   8: duplicate_field  (stage = "structure")
   9: unknown_field    (stage = "structure")
  10: missing_field    (stage = "structure")
  11: bad_value        (stage = "structure")
  12: trailing_bytes   (stage = "document")
  13: member_count     (stage = "document")
}
`, 1)

// A resolver returning a service's generated client binds each call with the
// call budget plus the service's longest wait_ms, in every language
// (RULINGS-2026-11-24-generated-only-2.md, 1, "Transport budgets").
func TestResolveWaitBudgets(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	names, err := readSDKNames(filepath.Join(root, "idl", "sdk_names.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var all []resolved
	defs := map[string]*Definition{}
	for _, rel := range resolveTargetDefinitions(t) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		def, err := loadDefinition(path)
		if err != nil {
			t.Fatal(err)
		}
		rs, err := resolveServices(def, path, names)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, rs...)
		defs[rel] = def
	}
	py, err := genPyResolve(all, names)
	if err != nil {
		t.Fatal(err)
	}
	cpp, err := genCppResolve(all, names)
	if err != nil {
		t.Fatal(err)
	}
	_, _, rust, err := rustResolveItems(all, names, "wire", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"binding = self.resolve_service(CONFIG_OBSERVER_CONTRACT, guarantees=guarantees, scope=scope, wait_ms=30000)",
		"binding = self.resolve_service(LOGGING_OBSERVER_CONTRACT, guarantees=guarantees, scope=scope, wait_ms=30000)",
		"binding = self.resolve_service(LOGGING_SINK_CONTRACT, guarantees=guarantees, scope=scope)\n",
	} {
		if !strings.Contains(py, want) {
			t.Errorf("python lacks %q", want)
		}
	}
	if !strings.Contains(cpp, "return resolve_service<::abstraction::facade::RegistryService>(resolver, guarantees, scope, std::uint32_t{30000});") {
		t.Error("cpp registry@1 resolver lacks the wait budget")
	}
	if !strings.Contains(rust, "Ok(wire::ChatClient::new(self.resolve_service(INFERENCE_CHAT_CONTRACT, guarantees, scope)?))") {
		t.Error("rust chat@1 resolver must bind without a generated call budget")
	}
	inference := defs["openabstractions-flat/abstraction-inference/inference.thrift"]
	if inference == nil {
		t.Fatal("inference.thrift is not a resolve definition")
	}
	inference.Resolve, inference.SDKNames = true, names
	var js strings.Builder
	jsResolve(&js, inference)
	if strings.Contains(js.String(), "import {") {
		t.Error("javascript resolvers import the package root statically; the codec module must load alone")
	}
	for _, want := range []string{
		"const binding = await machine.resolveService(inferenceChatContract, {guarantees, scope, waitMs: 30000});\n  return new ChatClient(binding);",
		"const binding = await machine.resolveService(inferenceChatV2Contract, {guarantees, scope, waitMs: 30000});\n  return new ChatV2Client(binding);",
		"const binding = await machine.resolveService(inferenceChatV3Contract, {guarantees, scope, waitMs: 30000});\n  return new ChatV3Client(binding);",
		"const binding = await machine.resolveService(inferenceImageContract, {guarantees, scope, waitMs: ",
	} {
		if !strings.Contains(js.String(), want) {
			t.Errorf("javascript lacks %q", want)
		}
	}
}

// Every standalone decoder of appmodel's Envelope document refuses a count
// other than one, in five languages, and the depth-bounded _at decoders that
// read an envelope inside another record leave the count to their caller.
func TestMembersOneInEveryStandaloneDecoder(t *testing.T) {
	files := map[string]string{
		"go/abstraction/facade/appmodel/rec.go":                  privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "go", "abstraction", "facade", "appmodel", "rec.go"),
		"cpp/abstraction/facade/appmodel/rec.h":                  privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "cpp", "abstraction", "facade", "appmodel", "rec.h"),
		"rs/abstraction/facade/appmodel/rec.rs":                  privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "rs", "abstraction", "facade", "appmodel", "rec.rs"),
		"py/abstraction/facade/appmodel/_codec.py":               privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "py", "abstraction", "facade", "appmodel", "_codec.py"),
		"javascript/js/abstraction/facade/appmodel/internal.mjs": privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "javascript", "js", "abstraction", "facade", "appmodel", "internal.mjs"),
	}
	body := func(rel, start string) string {
		t.Helper()
		raw, err := os.ReadFile(files[rel])
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		i := strings.Index(text, start)
		if i < 0 {
			t.Fatalf("%s has no %q", rel, start)
		}
		rest := text[i+len(start):]
		if j := strings.Index(rest, "\n}\n"); j >= 0 {
			rest = rest[:j]
		}
		if j := strings.Index(rest, "\nfunc "); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	const word = `refuse("member_count")`
	for _, c := range []struct {
		rel, start string
		checked    bool
	}{
		{"go/abstraction/facade/appmodel/rec.go", "func Decode(in []byte)", true},
		{"go/abstraction/facade/appmodel/rec.go", "func DecodeEnvelope(in []byte)", true},
		{"go/abstraction/facade/appmodel/rec.go", "func FromJSON(data []byte, v any) error {", true},
		{"go/abstraction/facade/appmodel/rec.go", "func DecodeEnvelopeAt(", false},
		{"cpp/abstraction/facade/appmodel/rec.h", "inline Envelope decode_envelope(std::string_view in)", true},
		{"cpp/abstraction/facade/appmodel/rec.h", "template <> inline Envelope from_json<Envelope>(", true},
		{"cpp/abstraction/facade/appmodel/rec.h", "inline Envelope decode_envelope_at(", false},
		{"rs/abstraction/facade/appmodel/rec.rs", "pub fn decode_envelope_document(", true},
		{"rs/abstraction/facade/appmodel/rec.rs", "impl JsonRecord for Envelope {", true},
		{"rs/abstraction/facade/appmodel/rec.rs", "fn decode_envelope_at(", false},
		{"py/abstraction/facade/appmodel/_codec.py", "def decode_envelope(data):", true},
		{"py/abstraction/facade/appmodel/_codec.py", "def from_json(kind, data):", true},
		{"py/abstraction/facade/appmodel/_codec.py", "def _decode_envelope_at(", false},
		{"javascript/js/abstraction/facade/appmodel/internal.mjs", "export function decodeEnvelope(data)", true},
		{"javascript/js/abstraction/facade/appmodel/internal.mjs", "export function fromJson(kind, data)", true},
		{"javascript/js/abstraction/facade/appmodel/internal.mjs", "export function decodeEnvelopeAt(", false},
	} {
		got := body(c.rel, c.start)
		if strings.HasPrefix(c.start, "inline Envelope decode_envelope") {
			got = strings.SplitN(got, "\n", 2)[0] // a one-line C++ codec
		}
		if c.start == "def decode_envelope(data):" || c.start == "def from_json(kind, data):" || c.start == "def _decode_envelope_at(" {
			if j := strings.Index(got, "\n\n\ndef "); j >= 0 {
				got = got[:j]
			}
		}
		if strings.Contains(got, word) != c.checked {
			t.Errorf("%s %s: member_count check present %v, want %v", c.rel, c.start, !c.checked, c.checked)
		}
	}
}

// Each generated Machine restores a saved binding through its shared core's
// restore alone, so the trust rules stay in one place.
func TestResolveRestoresThroughTheCore(t *testing.T) {
	out, err := genGoResolve("", nil, &sdkNames{})
	if err != nil {
		t.Fatal(err)
	}
	want := "func (m *Machine) RestoreBinding(ctx context.Context, contract string, saved ServiceReference) (Binding, error) {\n\treturn m.core().RestoreBinding(ctx, contract, saved)\n}\n"
	if !strings.Contains(out, want) {
		t.Fatalf("no pass-through RestoreBinding in\n%s", out)
	}
	py, err := genPyResolve(nil, &sdkNames{})
	if err != nil || !strings.Contains(py, "    def restore_binding(self, contract, saved):\n") || !strings.Contains(py, "        return self._restore(contract, saved)\n") {
		t.Fatalf("Python restore_binding: %v\n%s", err, py)
	}
	cpp, err := genCppResolve(nil, &sdkNames{})
	if err != nil || !strings.Contains(cpp, "        return restore_service<Service>(resolver(), saved, guarantees);\n") {
		t.Fatalf("C++ restore_binding: %v\n%s", err, cpp)
	}
	if !strings.Contains(rustRestoreBinding, "        self.restore_service(contract, saved)\n") {
		t.Fatalf("Rust restore_binding:\n%s", rustRestoreBinding)
	}
}
