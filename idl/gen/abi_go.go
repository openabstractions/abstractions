package main

import (
	"fmt"
	"go/format"
	"path/filepath"
	"strings"
)

// The Go App Model binding (rulings 2026-11-24 appmodel-abi, 4 and 5):
// go/appmodelhost, generated output only. abi.go is written from the abi
// block: the layouts, the enum constants, the symbol table and one typed
// wrapper per function. The other files are template text over those
// wrappers. The binding runs on windows/amd64; a by-value layout over 8 bytes
// is passed as x64 passes it, by pointer to a copy.

// abiGoImports are the only imports the Go binding's files may carry
// (abi_test.go checks every emitted file against this list).
var abiGoImports = map[string]bool{
	"bufio": true, "context": true, "encoding/json": true, "errors": true, "fmt": true,
	"io": true, "os": true, "path/filepath": true, "runtime": true, "sync": true,
	"syscall": true, "time": true, "unsafe": true, "golang.org/x/sys/windows": true,
	"github.com/openabstractions/abstraction-facade/go":                                 true,
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade":              true,
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications": true,
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel":     true,
	"github.com/openabstractions/abstraction-identity/listen":                           true,
}

func init() {
	abiEmitters["go"] = abiEmitter{files: []abiFile{
		{path: "go/appmodelhost/abi.go", emit: goAbiDescription},
		{path: "go/appmodelhost/abi_windows.go", emit: goAbiTemplate(goAbiWindowsTemplate)},
		{path: "go/appmodelhost/abi_other.go", emit: goAbiTemplate(goAbiOtherTemplate)},
		{path: "go/appmodelhost/registry.go", emit: goAbiTemplate(goAbiRegistryTemplate)},
		{path: "go/appmodelhost/host.go", emit: goAbiTemplate(goAbiHostTemplate)},
		{path: "go/appmodelhost/presence.go", emit: goAbiTemplate(goAbiPresenceTemplate)},
		{path: "go/appmodelhost/abi_layout_test.go", emit: goAbiLayoutTest},
	}}
}

// goAbiNames replaces the templates' tokens with the block's Go spellings.
func goAbiNames(def *Definition) (*strings.Replacer, error) {
	module, err := goModule(filepath.Join(filepath.Dir(adoptDefinitionPath), "go"))
	if err != nil {
		return nil, err
	}
	path, _ := namespacedOutput(backends[0], def.Namespaces, "")
	records := module + "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "go/")
	a := def.Abi
	pairs := []string{"{{records}}", records, "{{module}}", module, "{{version}}", fmt.Sprint(a.Version)}
	for _, en := range a.Enums {
		for _, m := range en.Members {
			pairs = append(pairs, "{{"+en.Name+"."+m.Name+"}}", goAbiConstant(en.Name, m.Name))
		}
	}
	return strings.NewReplacer(pairs...), nil
}

func goAbiTemplate(template string) func(*Definition) (string, error) {
	return func(def *Definition) (string, error) {
		names, err := goAbiNames(def)
		if err != nil {
			return "", err
		}
		text := names.Replace(template)
		if i := strings.Index(text, "{{"); i >= 0 {
			return "", fmt.Errorf("the Go App Model binding leaves token %.40s", text[i:])
		}
		source, err := format.Source([]byte(text))
		if err != nil {
			return "", fmt.Errorf("the Go App Model binding does not format: %w", err)
		}
		return string(source), nil
	}
}

func goAbiConstant(enum, member string) string { return "abi" + enum + abiCamel(member) }

var goAbiReserved = map[string]bool{
	"break": true, "case": true, "chan": true, "const": true, "continue": true, "default": true,
	"defer": true, "else": true, "fallthrough": true, "for": true, "func": true, "go": true,
	"goto": true, "if": true, "import": true, "interface": true, "map": true, "package": true,
	"range": true, "return": true, "select": true, "struct": true, "switch": true, "type": true,
	"var": true, "error": true, "len": true, "cap": true, "copy": true, "new": true, "make": true,
	"string": true, "byte": true, "int": true, "uintptr": true, "pin": true, "r": true, "l": true,
}

func goAbiLocal(name string) string {
	parts := abiCamel(name)
	local := strings.ToLower(parts[:1]) + parts[1:]
	if goAbiReserved[local] {
		local += "Arg"
	}
	return local
}

// goAbiValue is the Go type holding one value of an abi type.
func goAbiValue(a *Abi, typ string) string {
	switch a.Kind(typ) {
	case "handle":
		return "uintptr"
	case "enum", "struct":
		return "abi" + typ
	case "typedef":
		for _, td := range a.Typedefs {
			if td.Name == typ {
				return goAbiValue(a, td.Base)
			}
		}
	}
	switch typ {
	case "uint32_t":
		return "uint32"
	case "uint64_t":
		return "uint64"
	case "size_t":
		return "uintptr"
	case "int":
		return "int32"
	case "bytes":
		return "abiBytes"
	case "buffer":
		return "abiBuffer"
	case "error":
		return "abiError"
	}
	return "?" + typ
}

// goAbiParam is a wrapper parameter's Go type and the expression that lowers
// it to one call word.
func goAbiParam(a *Abi, p AbiParam) (string, string) {
	local := goAbiLocal(p.Name)
	switch {
	case p.Type == "bytes":
		return "[]byte", "abiSpan(&pin, " + local + ")"
	case p.Type == "buffer":
		return "*abiBuffer", local + ".arg(&pin)"
	case p.Mode == "out":
		return "*" + goAbiValue(a, p.Type), "abiPin(&pin, " + local + ")"
	case p.Mode == "ref":
		return "*" + goAbiValue(a, p.Type), local + ".arg(&pin)"
	case a.Kind(p.Type) == "struct":
		return goAbiValue(a, p.Type), local + ".arg(&pin)"
	}
	return goAbiValue(a, p.Type), "uintptr(" + local + ")"
}

func goAbiDescription(def *Definition) (string, error) {
	a := def.Abi
	var b strings.Builder
	fmt.Fprintf(&b, `package appmodelhost

import (
	"runtime"
	"unsafe"
)

// The C ABI of the App Model core, from the abi block %s of appmodel.thrift.

// abiPrefix is the C symbol prefix, and abiVersion the value abi_version returns.
const (
	abiPrefix  = %q
	abiVersion = %d
)
`, a.Name, a.Prefix, a.Version)
	for _, en := range a.Enums {
		fmt.Fprintf(&b, "\n// abi%s is the C enum %s.\ntype abi%s int32\n\nconst (\n", en.Name, en.CName, en.Name)
		for _, m := range en.Members {
			fmt.Fprintf(&b, "\t%s abi%s = %d // %s\n", goAbiConstant(en.Name, m.Name), en.Name, m.Value, strings.ToUpper(a.Prefix+m.Name))
		}
		b.WriteString(")\n")
	}
	b.WriteString(`
// abiBytes is the library's borrowed span.
type abiBytes struct {
	data unsafe.Pointer
	size uintptr
}

// abiBuffer is caller-owned output storage the library fills.
type abiBuffer struct {
	data     unsafe.Pointer
	capacity uintptr
	size     uintptr
}

// abiError is the refusal word the library writes, with its byte offset.
type abiError struct {
	word   *byte
	offset uintptr
}

func (s *abiBytes) pin(p *runtime.Pinner) {
	if s.data != nil {
		p.Pin(s.data)
	}
}

func (s *abiBytes) arg(p *runtime.Pinner) uintptr {
	p.Pin(s)
	s.pin(p)
	return uintptr(unsafe.Pointer(s))
}

func (s *abiBuffer) arg(p *runtime.Pinner) uintptr {
	if s == nil {
		return 0
	}
	p.Pin(s)
	if s.data != nil {
		p.Pin(s.data)
	}
	return uintptr(unsafe.Pointer(s))
}

// abiBytesOf borrows raw for one call.
func abiBytesOf(raw []byte) abiBytes {
	if len(raw) == 0 {
		return abiBytes{}
	}
	return abiBytes{unsafe.Pointer(&raw[0]), uintptr(len(raw))}
}

// abiSpan passes raw as x64 passes a 16-byte span: by pointer to a copy.
func abiSpan(p *runtime.Pinner, raw []byte) uintptr {
	s := abiBytesOf(raw)
	return s.arg(p)
}

// abiPin passes v's address, pinned for the call.
func abiPin[T any](p *runtime.Pinner, v *T) uintptr {
	if v == nil {
		return 0
	}
	p.Pin(v)
	return uintptr(unsafe.Pointer(v))
}

// abiWord reads the library's refusal word.
func abiWord(e *abiError) string {
	if e == nil || e.word == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(e.word), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(e.word, n))
}
`)
	for _, st := range a.Structs {
		fmt.Fprintf(&b, "\n// abi%s is the C layout %s.\ntype abi%s struct {\n", st.Name, st.CName, st.Name)
		for _, f := range st.Fields {
			fmt.Fprintf(&b, "\t%s %s\n", goAbiLocal(f.Name), goAbiValue(a, f.Type))
		}
		b.WriteString("}\n")
		fmt.Fprintf(&b, "\nfunc (v *abi%s) pin(p *runtime.Pinner) {\n", st.Name)
		for _, f := range st.Fields {
			if f.Type == "bytes" || a.Kind(f.Type) == "struct" {
				fmt.Fprintf(&b, "\tv.%s.pin(p)\n", goAbiLocal(f.Name))
			}
		}
		fmt.Fprintf(&b, "}\n\n// arg passes the layout by pointer to a pinned copy.\nfunc (v *abi%s) arg(p *runtime.Pinner) uintptr {\n\tp.Pin(v)\n\tv.pin(p)\n\treturn uintptr(unsafe.Pointer(v))\n}\n", st.Name)
	}
	b.WriteString("\n// abiProcs are the library's exported functions, without the prefix.\nvar abiProcs = [...]string{\n")
	for _, fn := range a.Funcs {
		fmt.Fprintf(&b, "\t%q,\n", fn.Name)
	}
	b.WriteString("}\n")
	for i, fn := range a.Funcs {
		var params, words []string
		for _, p := range fn.Params {
			typ, word := goAbiParam(a, p)
			params = append(params, goAbiLocal(p.Name)+" "+typ)
			words = append(words, word)
		}
		result := goAbiValue(a, fn.Result)
		fmt.Fprintf(&b, "\n// %s calls %s%s.\nfunc (l *abiLibrary) %s(%s) %s {\n", "fn"+abiCamel(fn.Name), a.Prefix, fn.Name, "fn"+abiCamel(fn.Name), strings.Join(params, ", "), result)
		b.WriteString("\tvar pin runtime.Pinner\n\tdefer pin.Unpin()\n")
		call := fmt.Sprintf("l.call(%d", i)
		if len(words) > 0 {
			call += ", " + strings.Join(words, ", ")
		}
		call += ")"
		switch result {
		case "uintptr", "uint64":
			fmt.Fprintf(&b, "\treturn %s(%s)\n}\n", result, call)
		default:
			fmt.Fprintf(&b, "\treturn %s(%s(%s))\n}\n", result, map[bool]string{true: "uint32", false: "int32"}[result == "uint32"], call)
		}
	}
	source, err := format.Source([]byte(b.String()))
	if err != nil {
		return "", fmt.Errorf("the Go App Model ABI does not format: %w\n%s", err, b.String())
	}
	return string(source), nil
}
