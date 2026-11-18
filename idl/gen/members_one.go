package main

import (
	"fmt"
	"strings"
)

// One member present (RULINGS-2026-11-24-generated-only.md, 2; facade
// FAC-M33): a document struct annotated members = "one" is refused with the
// word member_count at offset 0 unless exactly one member is present. The
// codec accepts both shapes, since the definition language has no union
// (DEF-F2); every generated document decoder checks the count after it.

const memberCountWord = "member_count"

// indentLines prefixes every line of text with indent.
func indentLines(text, indent string) string {
	lines := strings.SplitAfter(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = indent + line
		}
	}
	return strings.Join(lines, "")
}

// membersOne is the definition's document struct when it carries members = "one".
func membersOne(s *Definition) *Struct {
	if s.Document == "" {
		return nil
	}
	st := s.Struct(s.Document)
	if st == nil || st.Ann["members"] != "one" {
		return nil
	}
	return st
}

// membersOneNamed is membersOneCheck for st's standalone document decoder
// (DecodeEnvelope, decode_envelope, decode_envelope_document, decodeEnvelope),
// empty for every other record. The depth-bounded _at decoders that read the
// record inside another record stay unchecked.
func membersOneNamed(s *Definition, st Struct, lang string) string {
	if one := membersOne(s); one == nil || one.Name != st.Name {
		return ""
	}
	return membersOneCheck(s, lang)
}

// membersOneCheck is the check each language's decode function runs on v
// after the trailing-bytes check, refusing at offset 0.
func membersOneCheck(s *Definition, lang string) string {
	st := membersOne(s)
	if st == nil {
		return ""
	}
	var terms []string
	for _, f := range st.Fields {
		switch lang {
		case "go":
			terms = append(terms, fmt.Sprintf("\tif v.%s != nil {\n\t\tpresent++\n\t}\n", exported(f.Ident("go"))))
		case "python":
			terms = append(terms, fmt.Sprintf("v.%s is not None", f.Ident("python")))
		case "cpp":
			terms = append(terms, fmt.Sprintf("(v.%s ? 1 : 0)", f.Ident("cpp")))
		case "rust":
			terms = append(terms, fmt.Sprintf("usize::from(v.%s.is_some())", rustIdent(f.Ident("rust"))))
		case "javascript":
			terms = append(terms, fmt.Sprintf("(v.%s != null ? 1 : 0)", f.Ident("javascript")))
		}
	}
	switch lang {
	case "go":
		return "\tpresent := 0\n" + strings.Join(terms, "") + "\tif present != 1 {\n\t\tr.pos = 0\n\t\treturn nil, r.refuse(\"" + memberCountWord + "\")\n\t}\n"
	case "python":
		return "    if sum((" + strings.Join(terms, ", ") + ")) != 1:\n        r.pos = 0\n        raise r.refuse(\"" + memberCountWord + "\")\n"
	case "cpp":
		return "    if (" + strings.Join(terms, " + ") + " != 1) { r.pos = 0; r.refuse(\"" + memberCountWord + "\"); }\n"
	case "rust":
		return "    if " + strings.Join(terms, " + ") + " != 1 {\n        r.pos = 0;\n        return r.refuse(\"" + memberCountWord + "\");\n    }\n"
	case "javascript":
		return "  if (" + strings.Join(terms, " + ") + " !== 1) { r.pos = 0; throw r.refuse(\"" + memberCountWord + "\"); }\n"
	}
	return ""
}
