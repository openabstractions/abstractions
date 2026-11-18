package main

import (
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The App Model definition and headers are private-workspace input; a published
// checkout skips the checks that read them.
func appmodelHeaders(t *testing.T) []string {
	t.Helper()
	return []string{
		privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "cpp", "include", "abstraction", "facade", "appmodel.h"),
		privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "cpp", "include", "abstraction", "facade", "appmodel_mcp.h"),
	}
}

func appmodelAbi(t *testing.T) *Abi {
	t.Helper()
	def, err := loadDefinition(privateInput(t, "..", "..", "openabstractions-flat", "abstraction-facade", "appmodel.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Abi == nil {
		t.Fatal("appmodel.thrift declares no abi block")
	}
	return def.Abi
}

// The parser accepts appmodel.thrift's abi block (rulings 2026-11-24
// appmodel-abi, 1).
func TestAbiBlockOfAppModelParses(t *testing.T) {
	a := appmodelAbi(t)
	if a.Name != "Core" || a.Prefix != "oa_appmodel_" || a.Version != 3 {
		t.Fatalf("abi %s %s %d", a.Name, a.Prefix, a.Version)
	}
	if len(a.Funcs) != 59 {
		t.Fatalf("abi declares %d functions; the headers export 59", len(a.Funcs))
	}
	if got := a.CType("Model"); got != "oa_appmodel" {
		t.Fatalf("c.name ignored: %s", got)
	}
	if got := a.CType("EventKind"); got != "oa_appmodel_event_kind" {
		t.Fatalf("derived C spelling %s", got)
	}
}

// Each construct the ruling names is refused inside abi, and so is a second
// block and a C width outside one.
func TestAbiRefusals(t *testing.T) {
	block := func(body string) string {
		return head + doc + "abi Core {\n" + body + "\n  uint32_t abi_version()\n} (prefix = \"x_\", version = \"1\")\n"
	}
	cases := []struct{ name, src, want string }{
		{"service", block("service S {}"), "service is not legal inside abi"},
		{"const", block("const i32 n = 1"), "const is not legal inside abi"},
		{"list", block("uint32_t f(1: list<bytes> xs)"), "list is not legal inside abi"},
		{"map", block("uint32_t f(1: map<bytes,bytes> xs)"), "map is not legal inside abi"},
		{"optional", block("struct S { 1: optional bytes b }"), "optional is not legal inside abi"},
		{"binary", block("uint32_t f(1: binary b)"), "binary is not legal inside abi"},
		{"i32", block("uint32_t f(1: i32 n)"), "i32 is not legal inside abi"},
		{"i64", block("typedef i64 Context"), "aliases uint32_t, uint64_t, size_t or int"},
		{"second abi", block("") + "abi Other {\n  uint32_t abi_version()\n} (prefix = \"y_\", version = \"1\")\n", "second in this definition"},
		{"uint64_t outside", head + "struct S {\n  1: required uint64_t n\n} (unknown_fields = \"refuse\", document = \"true\")\n", "legal only inside an abi block"},
		{"undeclared type", block("uint32_t f(1: Thing t)"), "does not declare"},
		{"no prefix", head + doc + "abi Core {\n  uint32_t abi_version()\n} (version = \"1\")\n", "needs prefix"},
		{"modifier on field", block("struct S { 1: out bytes b }"), "belongs to a parameter"},
		{"record on scalar", block("uint32_t f(1: uint64_t n (record = \"json\"))"), "names what a span or buffer carries"},
		{"unknown record", block("uint32_t f(1: bytes b (record = \"Missing\"))"), "does not declare"},
		{"body", block("enum K { 1: a (body = \"json\") }"), "takes record and doc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parse(c.src)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error containing %q, got %v", c.want, err)
			}
		})
	}
	if _, err := parse(block("enum K { 0: ok 1: a (record = \"json\") }\n  handle H (c.name = \"x\")\n  K f(1: H h, 2: out uint64_t n, 3: ref bytes b, 4: buffer o, 5: out error e)")); err != nil {
		t.Fatal(err)
	}
}

// cHeader is what the drift check reads from a C header.
type cHeader struct {
	handles  map[string]bool
	scalars  map[string]string
	layouts  map[string][][2]string // type, name
	enums    map[string]map[string]int
	funcs    map[string]cFunc
	funcList []string
}

type cFunc struct {
	result string
	params [][2]string // normalized type, name ("" when unnamed)
}

var (
	cComment    = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	cPreproc    = regexp.MustCompile(`(?m)^\s*#.*$`)
	cHandle     = regexp.MustCompile(`typedef\s+struct\s+(\w+)\s+(\w+)\s*;`)
	cScalar     = regexp.MustCompile(`typedef\s+(uint32_t|uint64_t|size_t|int)\s+(\w+)\s*;`)
	cLayout     = regexp.MustCompile(`(?s)typedef\s+struct\s*\{([^}]*)\}\s*(\w+)\s*;`)
	cEnum       = regexp.MustCompile(`(?s)typedef\s+enum\s*\{([^}]*)\}\s*(\w+)\s*;`)
	cFunction   = regexp.MustCompile(`(?s)OA_APPMODEL_API\s+([\w\s\*]+?)\s*\b(oa_appmodel_\w+)\s*\(([^)]*)\)\s*;`)
	cStarSpaces = regexp.MustCompile(`\s*\*\s*`)
)

// cDeclaration splits "const oa_appmodel_bytes *name" into its normalized
// type "const oa_appmodel_bytes*" and its name.
func cDeclaration(text string) (string, string) {
	text = strings.TrimSpace(cStarSpaces.ReplaceAllString(text, "* "))
	words := strings.Fields(text)
	name := ""
	if n := len(words); n > 0 && !strings.HasSuffix(words[n-1], "*") {
		plain := 0
		for _, w := range words {
			if w != "const" {
				plain++
			}
		}
		if plain >= 2 {
			name, words = words[n-1], words[:n-1]
		}
	}
	return strings.Join(words, " "), name
}

func readHeaders(t *testing.T) cHeader {
	h := cHeader{handles: map[string]bool{}, scalars: map[string]string{}, layouts: map[string][][2]string{}, enums: map[string]map[string]int{}, funcs: map[string]cFunc{}}
	for _, path := range appmodelHeaders(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := cPreproc.ReplaceAllString(cComment.ReplaceAllString(string(raw), ""), "")
		for _, m := range cHandle.FindAllStringSubmatch(text, -1) {
			if m[1] != m[2] {
				t.Fatalf("handle typedef %s names %s", m[2], m[1])
			}
			h.handles[m[1]] = true
		}
		for _, m := range cScalar.FindAllStringSubmatch(text, -1) {
			h.scalars[m[2]] = m[1]
		}
		for _, m := range cLayout.FindAllStringSubmatch(text, -1) {
			var fields [][2]string
			for _, f := range strings.Split(m[1], ";") {
				if strings.TrimSpace(f) == "" {
					continue
				}
				typ, name := cDeclaration(f)
				fields = append(fields, [2]string{typ, name})
			}
			h.layouts[m[2]] = fields
		}
		for _, m := range cEnum.FindAllStringSubmatch(text, -1) {
			values := map[string]int{}
			for _, member := range strings.Split(m[1], ",") {
				name, value, ok := strings.Cut(member, "=")
				if !ok {
					t.Fatalf("enum %s member %q carries no explicit value", m[2], member)
				}
				n, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil {
					t.Fatal(err)
				}
				values[strings.TrimSpace(name)] = n
			}
			h.enums[m[2]] = values
		}
		for _, m := range cFunction.FindAllStringSubmatch(text, -1) {
			fn := cFunc{result: strings.Join(strings.Fields(m[1]), " ")}
			if params := strings.TrimSpace(m[3]); params != "void" && params != "" {
				for _, param := range strings.Split(params, ",") {
					typ, name := cDeclaration(param)
					fn.params = append(fn.params, [2]string{typ, name})
				}
			}
			if _, ok := h.funcs[m[2]]; ok {
				t.Fatalf("%s declared twice", m[2])
			}
			h.funcs[m[2]] = fn
			h.funcList = append(h.funcList, m[2])
		}
	}
	return h
}

// The headers and the abi block agree on every function, parameter, type,
// qualifier, layout field and enum value (rulings 2026-11-24 appmodel-abi, 3).
func TestAbiMatchesAppModelHeaders(t *testing.T) {
	a := appmodelAbi(t)
	h := readHeaders(t)
	var described []string
	for _, fn := range a.Funcs {
		described = append(described, a.Prefix+fn.Name)
	}
	exported := append([]string(nil), h.funcList...)
	sort.Strings(described)
	sort.Strings(exported)
	if strings.Join(described, " ") != strings.Join(exported, " ") {
		t.Fatalf("functions differ:\nabi     %v\nheaders %v", described, exported)
	}
	for _, fn := range a.Funcs {
		c := h.funcs[a.Prefix+fn.Name]
		if want := a.CType(fn.Result); c.result != want {
			t.Errorf("%s returns %s in the header and %s in the abi", fn.Name, c.result, want)
		}
		if len(c.params) != len(fn.Params) {
			t.Errorf("%s takes %d parameters in the header and %d in the abi", fn.Name, len(c.params), len(fn.Params))
			continue
		}
		for i, p := range fn.Params {
			want, _ := cDeclaration(a.CParam(p))
			if c.params[i][0] != want {
				t.Errorf("%s parameter %d is %s in the header and %s in the abi", fn.Name, i+1, c.params[i][0], want)
			}
			if c.params[i][1] != "" && c.params[i][1] != p.Name {
				t.Errorf("%s parameter %d is named %s in the header and %s in the abi", fn.Name, i+1, c.params[i][1], p.Name)
			}
		}
	}
	var handles []string
	for _, hd := range a.Handles {
		handles = append(handles, hd.CName)
		if !h.handles[hd.CName] {
			t.Errorf("handle %s is not an opaque struct typedef in the header", hd.CName)
		}
	}
	if len(handles) != len(h.handles) {
		t.Errorf("handles differ: abi %v, header %v", handles, h.handles)
	}
	for _, td := range a.Typedefs {
		if h.scalars[td.CName] != td.Base {
			t.Errorf("typedef %s is %q in the header and %s in the abi", td.CName, h.scalars[td.CName], td.Base)
		}
	}
	if len(a.Typedefs) != len(h.scalars) {
		t.Errorf("scalar typedefs differ: header %v", h.scalars)
	}
	layouts := map[string][][2]string{}
	for name, fields := range abiBuiltinLayouts {
		layouts[a.Prefix+name] = fields
	}
	for _, st := range a.Structs {
		var fields [][2]string
		for _, f := range st.Fields {
			fields = append(fields, [2]string{a.CParam(f), f.Name})
		}
		layouts[st.CName] = fields
	}
	if len(layouts) != len(h.layouts) {
		t.Errorf("layouts differ: abi %d, header %d", len(layouts), len(h.layouts))
	}
	for name, want := range layouts {
		got, ok := h.layouts[name]
		if !ok {
			t.Errorf("layout %s is absent from the header", name)
			continue
		}
		for i := range want {
			want[i][0], _ = cDeclaration(want[i][0])
		}
		if len(got) != len(want) {
			t.Errorf("layout %s: header %v, abi %v", name, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("layout %s field %d: header %v, abi %v", name, i+1, got[i], want[i])
			}
		}
	}
	if len(a.Enums) != len(h.enums) {
		t.Errorf("enums differ: header %v", h.enums)
	}
	for _, en := range a.Enums {
		got := h.enums[en.CName]
		if len(got) != len(en.Members) {
			t.Errorf("enum %s: header %v", en.CName, got)
		}
		for _, m := range en.Members {
			constant := strings.ToUpper(a.Prefix + m.Name)
			if value, ok := got[constant]; !ok || value != m.Value {
				t.Errorf("enum %s: %s is %d in the abi and %v in the header", en.CName, constant, m.Value, got[constant])
			}
		}
	}
}
