package main

import (
	"fmt"
	"go/format"
	"strings"
)

// abiX64Layout is the size and alignment of one abi type under the Windows x64
// C layout rules.
func abiX64Layout(a *Abi, typ string) (size, align int64) {
	switch a.Kind(typ) {
	case "handle":
		return 8, 8
	case "enum":
		return 4, 4
	case "typedef":
		for _, td := range a.Typedefs {
			if td.Name == typ {
				return abiX64Layout(a, td.Base)
			}
		}
	case "struct":
		var offset, most int64 = 0, 1
		for _, f := range a.Struct(typ).Fields {
			fs, fa := abiX64Layout(a, f.Type)
			offset = (offset+fa-1)/fa*fa + fs
			if fa > most {
				most = fa
			}
		}
		return (offset + most - 1) / most * most, most
	}
	switch typ {
	case "uint32_t", "int":
		return 4, 4
	case "uint64_t", "size_t":
		return 8, 8
	case "bytes", "error":
		return 16, 8
	case "buffer":
		return 24, 8
	}
	return 0, 1
}

// goAbiLayoutTest emits a windows/amd64 test that each Go layout has the size
// and the field offsets of its C layout, computed from the block.
func goAbiLayoutTest(def *Definition) (string, error) {
	a := def.Abi
	var b strings.Builder
	b.WriteString("//go:build windows && amd64\n\npackage appmodelhost\n\nimport (\n\t\"testing\"\n\t\"unsafe\"\n)\n\n")
	b.WriteString("// The Go layouts match the C layouts of the abi block under the Windows x64 rules.\nfunc TestAbiLayoutsMatchC(t *testing.T) {\n")
	size := func(goType, cName string, want int64) {
		fmt.Fprintf(&b, "\tif got := unsafe.Sizeof(%s{}); got != %d {\n\t\tt.Errorf(\"%s is %%d bytes; the C layout is %d\", got)\n\t}\n", goType, want, cName, want)
	}
	for _, name := range []string{"bytes", "buffer", "error"} {
		want, _ := abiX64Layout(a, name)
		size(goAbiValue(a, name), a.Prefix+name, want)
	}
	for _, st := range a.Structs {
		want, _ := abiX64Layout(a, st.Name)
		v := goAbiValue(a, st.Name)
		size(v, st.CName, want)
		var offset int64
		for _, f := range st.Fields {
			fs, fa := abiX64Layout(a, f.Type)
			offset = (offset + fa - 1) / fa * fa
			fmt.Fprintf(&b, "\tif got := unsafe.Offsetof(%s{}.%s); got != %d {\n\t\tt.Errorf(\"%s.%s is at %%d; the C layout puts it at %d\", got)\n\t}\n", v, goAbiLocal(f.Name), offset, st.CName, f.Name, offset)
			offset += fs
		}
	}
	b.WriteString("}\n")
	source, err := format.Source([]byte(b.String()))
	if err != nil {
		return "", fmt.Errorf("the Go App Model layout test does not format: %w", err)
	}
	return string(source), nil
}
