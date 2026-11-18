package main

import (
	"fmt"
	"strings"
)

type goTypeAliases struct {
	path  string
	names []string
}

func parseGoTypeAliases(value string) (goTypeAliases, error) {
	list, path, ok := strings.Cut(value, "=")
	if !ok || path == "" || strings.ContainsAny(path, "\"\\= \t\r\n") {
		return goTypeAliases{}, fmt.Errorf("--go-alias requires Type,...=package-path")
	}
	var names []string
	for _, name := range strings.Split(list, ",") {
		if !serviceIdentifier(name) || contains(names, name) {
			return goTypeAliases{}, fmt.Errorf("--go-alias: invalid or repeated type %q", name)
		}
		names = append(names, name)
	}
	return goTypeAliases{path, names}, nil
}

func (a goTypeAliases) has(name string) bool { return contains(a.names, name) }

func (a goTypeAliases) validate(s *Definition) error {
	for _, name := range a.names {
		if s.Struct(name) == nil && s.Enum(name) == nil {
			return fmt.Errorf("--go-alias: %s is not an emitted record or enum", name)
		}
		if name == s.Document || s.Envelope(name) {
			return fmt.Errorf("--go-alias: %s owns the local document or protocol", name)
		}
	}
	if _, err := selected(s, a.names); err != nil {
		return fmt.Errorf("--go-alias: %w", err)
	}
	return nil
}

// Type and constant aliases preserve identity across packages. Preserve the
// existing package-level helpers as functions and let the type carry its methods.
func goEnumTypeAlias(b *strings.Builder, en Enum) {
	name := goName(en.Name)
	if en.Ann["unknown"] == "refuse" {
		fmt.Fprintf(b, "\n// %s aliases the canonical enum. Its text and JSON methods return\n// the leaf package's *Refusal. Named record codecs return this package's *Refusal.\n", name)
	}
	fmt.Fprintf(b, "type %s = oa_type_alias.%s\n\nconst (\n", name, name)
	for _, m := range en.Members {
		member := name + goName(m.Name)
		fmt.Fprintf(b, "\t%s %s = oa_type_alias.%s\n", member, name, member)
	}
	b.WriteString(")\n")
	fmt.Fprintf(b, "\nfunc %[1]sValues() []%[1]s { return oa_type_alias.%[1]sValues() }\n", name)
	if en.Ann["unknown"] == "refuse" {
		fmt.Fprintf(b, "\nfunc Parse%[1]s(word string) (%[1]s, bool) { return oa_type_alias.Parse%[1]s(word) }\n", name)
	}
	for _, key := range en.MemberAnn() {
		fmt.Fprintf(b, "\nvar %[1]s = oa_type_alias.%[1]s\n", name+goName(key))
	}
}

const goTypeAliasRefusals = `
func oaAliasRefusal(err error, offset int) error {
	if e, ok := err.(*oa_type_alias.Refusal); ok {
		return &Refusal{Word: e.Word, Offset: offset + e.Offset}
	}
	return err
}

func oaRecoverAliasRefusal() {
	if p := recover(); p != nil {
		if e, ok := p.(error); ok {
			panic(oaAliasRefusal(e, 0))
		}
		panic(p)
	}
}
`

func goNamedTypeAlias(b *strings.Builder, name string) {
	fmt.Fprintf(b, `
func Encode%[1]sAt(v *%[1]s, depth int) []byte {
	defer oaRecoverAliasRefusal()
	return oa_type_alias.Encode%[1]sAt(v, depth)
}

func Decode%[1]sAt(in []byte, depth, limit int) (*%[1]s, int, error) {
	v, n, err := oa_type_alias.Decode%[1]sAt(in, depth, limit)
	return v, n, oaAliasRefusal(err, 0)
}

func Encode%[1]s(v *%[1]s) []byte {
	defer oaRecoverAliasRefusal()
	return oa_type_alias.Encode%[1]s(v)
}

func Decode%[1]s(in []byte) (*%[1]s, error) {
	v, err := oa_type_alias.Decode%[1]s(in)
	return v, oaAliasRefusal(err, 0)
}

func (r *reader) decode%[1]s() (*%[1]s, error) {
	v, n, err := oa_type_alias.Decode%[1]sAt(r.buf[r.pos:], r.depth, r.depthLimit())
	err = oaAliasRefusal(err, r.pos)
	r.pos += n
	return v, err
}
`, name)
}
