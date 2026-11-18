package main

import (
	"fmt"
	"strings"
)

// The Rust App Model binding: rust-appmodel-core's library. Its ffi module,
// the enum constants, the layouts and one extern "C" declaration per
// function, is written from the abi block; the safe Registry around it is
// template text (abi_rust/lib.rs.tmpl) with the same calls as the Go and
// Python bindings.

func init() {
	abiEmitters["rust"] = abiEmitter{files: []abiFile{
		{path: "rust-appmodel-core/src/lib.rs", emit: rustAbiLibrary},
	}}
}

// rustAbiType is the Rust spelling of one value of an abi type.
func rustAbiType(a *Abi, typ string) string {
	switch a.Kind(typ) {
	case "handle":
		return "*mut " + typ
	case "enum":
		return "i32"
	case "struct":
		return typ
	case "typedef":
		for _, td := range a.Typedefs {
			if td.Name == typ {
				return rustAbiType(a, td.Base)
			}
		}
	}
	switch typ {
	case "uint32_t":
		return "u32"
	case "uint64_t":
		return "u64"
	case "size_t":
		return "usize"
	case "int":
		return "i32"
	case "bytes":
		return "Bytes"
	case "buffer":
		return "*mut Buffer"
	case "error":
		return "*mut Error"
	}
	return "?" + typ
}

func rustAbiParam(a *Abi, p AbiParam) string {
	t := rustAbiType(a, p.Type)
	switch {
	case p.Type == "buffer" || p.Type == "error":
		return t
	case p.Mode == "out":
		return "*mut " + t
	case p.Mode == "ref":
		return "*const " + t
	}
	return t
}

func rustAbiLibrary(def *Definition) (string, error) {
	raw, err := abiTemplates.ReadFile("abi_rust/lib.rs.tmpl")
	if err != nil {
		return "", err
	}
	a := def.Abi
	var ffi strings.Builder
	pairs := []string{"{{version}}", fmt.Sprint(a.Version)}
	for _, en := range a.Enums {
		for _, m := range en.Members {
			fmt.Fprintf(&ffi, "    pub const %s: i32 = %d;\n", strings.ToUpper(abiSnake(en.Name)+"_"+m.Name), m.Value)
			pairs = append(pairs, "{{"+en.Name+"."+m.Name+"}}", fmt.Sprint(m.Value))
		}
	}
	for _, h := range a.Handles {
		fmt.Fprintf(&ffi, "    #[repr(C)]\n    pub struct %s {\n        _opaque: [u8; 0],\n    }\n", h.Name)
	}
	for _, st := range a.Structs {
		fmt.Fprintf(&ffi, "    #[repr(C)]\n    #[derive(Clone, Copy)]\n    pub struct %s {\n", st.Name)
		for _, f := range st.Fields {
			fmt.Fprintf(&ffi, "        pub %s: %s,\n", f.Name, rustAbiType(a, f.Type))
		}
		ffi.WriteString("    }\n")
	}
	ffi.WriteString("    #[link(name = \"abstraction_facade_appmodel\")]\n    extern \"C\" {\n")
	for _, fn := range a.Funcs {
		var params []string
		for _, p := range fn.Params {
			name := p.Name
			if name == "type" || name == "ref" || name == "out" || name == "match" {
				name += "_"
			}
			params = append(params, name+": "+rustAbiParam(a, p))
		}
		result := rustAbiType(a, fn.Result)
		fmt.Fprintf(&ffi, "        pub fn %s%s(%s) -> %s;\n", a.Prefix, fn.Name, strings.Join(params, ", "), result)
	}
	ffi.WriteString("    }")
	pairs = append(pairs, "{{ffi}}", ffi.String())
	text := strings.NewReplacer(pairs...).Replace(string(raw))
	if t := abiToken.FindString(text); t != "" {
		return "", fmt.Errorf("the Rust App Model binding leaves token %s", t)
	}
	if strings.Contains(text, "?") && strings.Contains(text, ": ?") {
		return "", fmt.Errorf("the Rust App Model binding has a type the abi block does not map")
	}
	return text, nil
}
