package main

import (
	"fmt"
	"strings"
)

// The Python App Model binding (rulings 2026-11-24 appmodel-abi, 5): the five
// modules of py/appmodel. _native_core.py's layouts, constants and ctypes
// signature table are written from the abi block; the scheduling around them
// is template text (abi_python_templates.go). Every module-level name of the
// hand-written modules stays, and serve_owned is added.

func init() {
	abiEmitters["python"] = abiEmitter{files: []abiFile{
		{path: "py/appmodel/__init__.py", emit: pyAbiTemplate(pyAbiInitTemplate)},
		{path: "py/appmodel/core.py", emit: pyAbiTemplate(pyAbiCoreTemplate)},
		{path: "py/appmodel/mcp.py", emit: pyAbiTemplate(pyAbiMcpTemplate)},
		{path: "py/appmodel/_native_core.py", emit: pyAbiTemplate(pyAbiNativeCoreTemplate)},
		{path: "py/appmodel/_native_mcp.py", emit: pyAbiTemplate(pyAbiNativeMcpTemplate)},
	}}
}

func pyAbiConstant(enum, member string) string {
	return "_" + strings.ToUpper(abiSnake(enum)+"_"+member)
}

// pyAbiCtype is the ctypes spelling of one value of an abi type, using the
// signature table's aliases p (handle), u (uint64_t) and b (Bytes).
func pyAbiCtype(a *Abi, typ string) string {
	switch a.Kind(typ) {
	case "handle":
		return "p"
	case "enum":
		return "C.c_int"
	case "struct":
		return typ
	case "typedef":
		for _, td := range a.Typedefs {
			if td.Name == typ {
				return pyAbiCtype(a, td.Base)
			}
		}
	}
	switch typ {
	case "uint32_t":
		return "C.c_uint32"
	case "uint64_t":
		return "u"
	case "size_t":
		return "C.c_size_t"
	case "int":
		return "C.c_int"
	case "bytes":
		return "b"
	case "buffer":
		return "Buffer"
	case "error":
		return "Error"
	}
	return "?" + typ
}

func pyAbiParam(a *Abi, p AbiParam) string {
	switch {
	case p.Type == "error":
		return "err"
	case p.Type == "buffer" || p.Mode == "out" || p.Mode == "ref":
		return "C.POINTER(" + pyAbiCtype(a, p.Type) + ")"
	}
	return pyAbiCtype(a, p.Type)
}

func pyAbiTemplate(template string) func(*Definition) (string, error) {
	return func(def *Definition) (string, error) {
		a := def.Abi
		var constants, structures, signatures strings.Builder
		fmt.Fprintf(&constants, "# The abi block %s of appmodel.thrift: the version %sabi_version\n# returns and the C enum values.\n_ABI_VERSION = %d\n", a.Name, a.Prefix, a.Version)
		pairs := []string{}
		for _, en := range a.Enums {
			for _, m := range en.Members {
				name := pyAbiConstant(en.Name, m.Name)
				fmt.Fprintf(&constants, "%s = %d\n", name, m.Value)
				pairs = append(pairs, "{{"+en.Name+"."+m.Name+"}}", name)
			}
		}
		for _, st := range a.Structs {
			var fields []string
			for _, f := range st.Fields {
				fields = append(fields, fmt.Sprintf("(%q, %s)", f.Name, pyAbiField(a, f.Type)))
			}
			fmt.Fprintf(&structures, "\nclass %s(C.Structure):\n    _fields_ = [%s]\n\n", st.Name, strings.Join(fields, ", "))
		}
		for _, fn := range a.Funcs {
			var params []string
			for _, p := range fn.Params {
				params = append(params, pyAbiParam(a, p))
			}
			fmt.Fprintf(&signatures, "            %q: ([%s], %s),\n", fn.Name, strings.Join(params, ", "), pyAbiCtype(a, fn.Result))
		}
		pairs = append(pairs, "{{constants}}", constants.String(), "{{structures}}", structures.String(), "{{signatures}}", signatures.String())
		text := strings.NewReplacer(pairs...).Replace(template)
		if i := strings.Index(text, "{{"); i >= 0 {
			return "", fmt.Errorf("the Python App Model binding leaves token %.40s", text[i:])
		}
		return text, nil
	}
}

// pyAbiField is a layout field's ctypes spelling, without the signature
// table's aliases.
func pyAbiField(a *Abi, typ string) string {
	switch t := pyAbiCtype(a, typ); t {
	case "b":
		return "Bytes"
	case "u":
		return "C.c_uint64"
	default:
		return t
	}
}
