package main

import (
	"fmt"
	"sort"
	"strings"
)

// genCompactCpp emits a thrift_compact definition's C++17 header: one type
// per enum and struct, append/encode/decode per struct, and the IPC-F1 frame
// helpers. Its bytes equal genCompactGo's for every value.
func genCompactCpp(s *Definition) (string, error) {
	var b strings.Builder
	b.WriteString("#pragma once\n\n")
	headers := []string{"cstddef", "cstdint", "optional", "stdexcept", "string", "string_view", "utility", "vector"}
	if len(s.Services) > 0 {
		headers = append(headers, "functional", "istream", "map", "memory", "mutex", "ostream")
		sort.Strings(headers)
	}
	for _, h := range headers {
		fmt.Fprintf(&b, "#include <%s>\n", h)
	}
	for _, alias := range compactForeignAliases(s) {
		fmt.Fprintf(&b, "#include <%s/rec.h>\n", strings.ReplaceAll(compactIncludeNamespace(s, alias), ".", "/"))
	}
	if servesBase(s) {
		b.WriteString(compactCppServeIncludes)
	}
	if len(s.Services) > 0 {
		b.WriteString("\n" + compactCppHandlerTypes)
	}
	b.WriteString("\nnamespace rec {\n\n")
	b.WriteString(compactCppRuntime)
	for _, c := range s.Consts {
		emitCompactCppConst(&b, c)
	}
	for _, en := range s.Enums {
		emitCompactCppEnum(&b, en)
	}
	structs := compactCppOrder(s)
	for _, st := range structs {
		b.WriteString(structDoc(st.Struct, "// "))
		fmt.Fprintf(&b, "struct %s {\n", st.Name)
		for _, f := range st.fields {
			fmt.Fprintf(&b, "    %s %s%s;\n", cppCompactFieldType(s, f), f.Ident("cpp"), cppCompactInit(f))
		}
		b.WriteString("};\n\n")
	}
	for _, st := range structs {
		fmt.Fprintf(&b, "inline void append(std::string& out, const %s& v);\n", st.Name)
		fmt.Fprintf(&b, "namespace detail { inline void read(Reader& r, %s& v, int depth); }\n", st.Name)
	}
	b.WriteString("\n")
	for _, st := range structs {
		emitCompactCppStruct(&b, s, st)
	}
	if len(s.Services) > 0 {
		emitCompactCppServices(&b, s)
	}
	if len(compactForeignAliases(s)) == 0 {
		b.WriteString(compactCppFrame)
	}
	if servesBase(s) {
		b.WriteString(compactCppServe)
	}
	b.WriteString("}  // namespace rec\n")
	return b.String(), nil
}

func compactIncludeNamespace(s *Definition, alias string) string {
	for _, imp := range s.Imports {
		if imp.Alias == alias {
			return namespaceFor(imp.Def.Namespaces, "cpp")
		}
	}
	return ""
}

// compactCppOrder places each struct after the local structs its fields
// hold, since std::optional needs a complete type.
func compactCppOrder(s *Definition) []compactStruct {
	all := compactStructs(s)
	index := map[string]int{}
	for i, st := range all {
		index[st.Name] = i
	}
	var out []compactStruct
	state := map[string]int{}
	var visit func(int)
	visit = func(i int) {
		name := all[i].Name
		if state[name] != 0 {
			return
		}
		state[name] = 1
		for _, f := range all[i].fields {
			if f.foreign == "" && f.typ != "" {
				if j, ok := index[f.typ]; ok {
					visit(j)
				}
			}
		}
		state[name] = 2
		out = append(out, all[i])
	}
	for i := range all {
		visit(i)
	}
	return out
}

func cppCompactType(s *Definition, kind, typ, foreign string) string {
	switch kind {
	case "bool":
		return "bool"
	case "i32":
		return "std::int32_t"
	case "i64":
		return "std::int64_t"
	case "string":
		return "std::string"
	case "binary":
		return "std::vector<std::uint8_t>"
	}
	if foreign != "" {
		return "::" + strings.ReplaceAll(compactIncludeNamespace(s, foreign), ".", "::") + "::" + typ
	}
	return typ
}

func cppCompactFieldType(s *Definition, f compactField) string {
	if f.kind == "list" {
		return "std::vector<" + cppCompactType(s, f.elem, f.typ, f.foreign) + ">"
	}
	t := cppCompactType(s, f.kind, f.typ, f.foreign)
	if f.optionalPointer() {
		return "std::optional<" + t + ">"
	}
	return t
}

func cppCompactInit(f compactField) string {
	if f.optionalPointer() || f.kind == "list" {
		return ""
	}
	switch f.kind {
	case "bool":
		return " = false"
	case "i32", "i64":
		return " = 0"
	case "enum":
		return "{}"
	}
	return ""
}

func emitCompactCppConst(b *strings.Builder, c Const) {
	name := cppConstant(c.Name)
	switch c.Type {
	case "i32", "i64":
		fmt.Fprintf(b, "inline constexpr std::%s_t %s = %d;\n\n", map[string]string{"i32": "int32", "i64": "int64"}[c.Type], name, c.Ints[0])
	case "string":
		fmt.Fprintf(b, "inline constexpr std::string_view %s = %s;\n\n", name, constantString(c.Strings[0], "cpp"))
	case "list<string>":
		quoted := make([]string, len(c.Strings))
		for i, v := range c.Strings {
			quoted[i] = constantString(v, "cpp")
		}
		fmt.Fprintf(b, "inline const std::vector<std::string> %s = {%s};\n\n", name, strings.Join(quoted, ", "))
	default:
		parts := make([]string, len(c.Ints))
		for i, v := range c.Ints {
			parts[i] = fmt.Sprint(v)
		}
		fmt.Fprintf(b, "inline const std::vector<std::int32_t> %s = {%s};\n\n", name, strings.Join(parts, ", "))
	}
}

func emitCompactCppEnum(b *strings.Builder, en Enum) {
	if doc := en.Ann["doc"]; doc != "" {
		b.WriteString(structDoc(Struct{Ann: map[string]string{"doc": doc}}, "// "))
	}
	fmt.Fprintf(b, "enum class %s : std::int32_t {\n", en.Name)
	for _, m := range en.Members {
		fmt.Fprintf(b, "    %s = %d,\n", upperCamelName(m.Name), m.ID)
	}
	b.WriteString("};\n\n")
	fmt.Fprintf(b, "inline constexpr bool known(%s v) {\n    switch (v) {\n", en.Name)
	for _, m := range en.Members {
		fmt.Fprintf(b, "    case %s::%s:\n", en.Name, upperCamelName(m.Name))
	}
	b.WriteString("        return true;\n    }\n    return false;\n}\n\n")
}

func emitCompactCppStruct(b *strings.Builder, s *Definition, st compactStruct) {
	fmt.Fprintf(b, "inline void append(std::string& out, const %s& v) {\n", st.Name)
	if len(st.fields) > 0 {
		b.WriteString("    int last = 0;\n")
	} else {
		b.WriteString("    (void)v;\n")
	}
	for _, f := range st.fields {
		emitCompactCppEncodeField(b, s, f)
	}
	b.WriteString("    out.push_back('\\0');\n}\n\n")

	fmt.Fprintf(b, "namespace detail {\ninline void read(Reader& r, %s& v, int depth) {\n", st.Name)
	b.WriteString("    if (depth > detail::kDepthLimit) r.fail(\"depth_exceeded\");\n")
	fmt.Fprintf(b, "    v = %s{};\n", st.Name)
	if len(st.fields) > 0 {
		fmt.Fprintf(b, "    bool seen[%d] = {};\n", len(st.fields))
	}
	b.WriteString("    int last = 0;\n    for (;;) {\n        const std::size_t at = r.pos;\n        int id = 0;\n        std::uint8_t type = 0;\n        if (!r.field(last, id, type)) break;\n        (void)at;\n        switch (id) {\n")
	for i, f := range st.fields {
		fmt.Fprintf(b, "        case %d: {\n            if (seen[%d]) detail::Reader::fail_at(at, \"duplicate_field\");\n            seen[%d] = true;\n", f.ID, i, i)
		emitCompactCppDecodeField(b, s, f)
		b.WriteString("            break;\n        }\n")
	}
	b.WriteString("        default:\n")
	if st.RefuseUnknown() {
		b.WriteString("            detail::Reader::fail_at(at, \"unknown_field\");\n")
	} else {
		b.WriteString("            r.skip(type, depth + 1);\n")
	}
	b.WriteString("        }\n    }\n")
	for i, f := range st.fields {
		if f.Omit == "never" {
			fmt.Fprintf(b, "    if (!seen[%d]) r.fail(\"missing_field\");\n", i)
		}
	}
	b.WriteString("}\n}  // namespace detail\n\n")
	fmt.Fprintf(b, "inline std::string encode(const %s& v) {\n    std::string out;\n    append(out, v);\n    return out;\n}\n\n", st.Name)
	fmt.Fprintf(b, "// decode reads one %s that fills data exactly.\ninline void decode(std::string_view data, %s& v) {\n    detail::Reader r{data};\n    detail::read(r, v, 1);\n    if (r.pos != data.size()) r.fail(\"trailing_bytes\");\n}\n\n", st.Name, st.Name)
	fmt.Fprintf(b, "// decode_prefix reads one %s from the front of data at nesting depth and\n// returns the bytes it read. A record that includes this definition calls it.\ninline std::size_t decode_prefix(std::string_view data, %s& v, int depth) {\n    detail::Reader r{data};\n    detail::read(r, v, depth);\n    return r.pos;\n}\n\n", st.Name, st.Name)
}

func emitCompactCppEncodeField(b *strings.Builder, s *Definition, f compactField) {
	v := "v." + f.Ident("cpp")
	value := v
	if f.optionalPointer() {
		value = "*" + v
	}
	cond := ""
	switch {
	case f.Omit == "absent":
		cond = v + ".has_value()"
	case f.Omit == "zero" && (f.kind == "list" || f.kind == "string" || f.kind == "binary"):
		cond = "!" + v + ".empty()"
	case f.Omit == "zero" && f.kind == "bool":
		cond = v
	case f.Omit == "zero" && f.kind == "enum":
		cond = "static_cast<std::int32_t>(" + v + ") != 0"
	case f.Omit == "zero":
		cond = v + " != 0"
	}
	ind := "    "
	if cond != "" {
		fmt.Fprintf(b, "    if (%s) {\n", cond)
		ind = "        "
	}
	if f.kind == "bool" {
		fmt.Fprintf(b, "%sdetail::put_field(out, last, %d, (%s) ? %d : %d);\n", ind, f.ID, value, ctBoolTrue, ctBoolFalse)
	} else {
		fmt.Fprintf(b, "%sdetail::put_field(out, last, %d, %d);\n", ind, f.ID, f.wire())
		if f.kind == "list" {
			fmt.Fprintf(b, "%sdetail::put_list(out, %s.size(), %d);\n", ind, v, compactElemWire(f.elem))
			fmt.Fprintf(b, "%sfor (const auto& item : %s) {\n", ind, v)
			b.WriteString(cppCompactEncodeValue(s, ind+"    ", f, f.elem, "item"))
			fmt.Fprintf(b, "%s}\n", ind)
		} else {
			b.WriteString(cppCompactEncodeValue(s, ind, f, f.kind, value))
		}
	}
	if cond != "" {
		b.WriteString("    }\n")
	}
}

func cppCompactEncodeValue(s *Definition, ind string, f compactField, kind, value string) string {
	switch kind {
	case "i32", "i64":
		return ind + "detail::put_zigzag(out, " + value + ");\n"
	case "enum":
		return ind + "detail::put_zigzag(out, static_cast<std::int32_t>(" + value + "));\n"
	case "string", "binary":
		return ind + "detail::put_bytes(out, " + value + ");\n"
	}
	if f.foreign != "" {
		return ind + "::" + strings.ReplaceAll(compactIncludeNamespace(s, f.foreign), ".", "::") + "::append(out, " + value + ");\n"
	}
	return ind + "append(out, " + value + ");\n"
}

func cppCompactBounds(ind string, f compactField, value string) string {
	var conds []string
	if f.min != "" {
		conds = append(conds, fmt.Sprintf("static_cast<std::int64_t>(%s) < %sLL", value, f.min))
	}
	if f.max != "" {
		conds = append(conds, fmt.Sprintf("static_cast<std::int64_t>(%s) > %sLL", value, f.max))
	}
	if len(conds) == 0 {
		return ""
	}
	return fmt.Sprintf("%sif (%s) detail::Reader::fail_at(at, \"bad_value\");\n", ind, strings.Join(conds, " || "))
}

func emitCompactCppDecodeField(b *strings.Builder, s *Definition, f compactField) {
	const ind = "            "
	target := "v." + f.Ident("cpp")
	if f.kind == "bool" {
		fmt.Fprintf(b, "%sif (type != %d && type != %d) detail::Reader::fail_at(at, \"wrong_type\");\n", ind, ctBoolTrue, ctBoolFalse)
		fmt.Fprintf(b, "%s%s = type == %d;\n", ind, target, ctBoolTrue)
		return
	}
	fmt.Fprintf(b, "%sif (type != %d) detail::Reader::fail_at(at, \"wrong_type\");\n", ind, f.wire())
	if f.kind == "list" {
		fmt.Fprintf(b, "%sconst std::size_t n = r.list(%d);\n", ind, compactElemWire(f.elem))
		b.WriteString(cppCompactBounds(ind, f, "n"))
		fmt.Fprintf(b, "%s%s.resize(n);\n%sfor (auto& item : %s) {\n", ind, target, ind, target)
		b.WriteString(cppCompactDecodeValue(s, ind+"    ", f, f.elem, "item", false))
		fmt.Fprintf(b, "%s}\n", ind)
		return
	}
	b.WriteString(cppCompactDecodeValue(s, ind, f, f.kind, target, f.optionalPointer()))
}

func cppCompactDecodeValue(s *Definition, ind string, f compactField, kind, target string, optional bool) string {
	var b strings.Builder
	scalarBounds := f.kind != "list"
	switch kind {
	case "i32", "i64", "enum":
		bits := 32
		if kind == "i64" {
			bits = 64
		}
		fmt.Fprintf(&b, "%sconst std::int64_t value = r.zigzag(%d);\n", ind, bits)
		if kind == "enum" {
			t := cppCompactType(s, kind, f.typ, f.foreign)
			if f.refuseUnknown {
				fmt.Fprintf(&b, "%sif (!known(static_cast<%s>(value))) detail::Reader::fail_at(at, \"bad_enum\");\n", ind, t)
			}
			fmt.Fprintf(&b, "%s%s = static_cast<%s>(value);\n", ind, target, t)
		} else {
			if scalarBounds {
				b.WriteString(cppCompactBounds(ind, f, "value"))
			}
			fmt.Fprintf(&b, "%s%s = static_cast<%s>(value);\n", ind, target, cppCompactType(s, kind, "", ""))
		}
	case "string", "binary":
		fmt.Fprintf(&b, "%sconst std::string_view raw = r.bytes();\n", ind)
		if scalarBounds {
			b.WriteString(cppCompactBounds(ind, f, "raw.size()"))
		} else {
			b.WriteString(cppCompactBounds(ind, compactField{min: f.elemMin, max: f.elemMax}, "raw.size()"))
		}
		fmt.Fprintf(&b, "%s%s = %s(raw.begin(), raw.end());\n", ind, target, cppCompactType(s, kind, "", ""))
	default:
		ref := target
		if optional {
			fmt.Fprintf(&b, "%s%s.emplace();\n", ind, target)
			ref = "*" + target
		}
		if f.foreign != "" {
			fmt.Fprintf(&b, "%sr.pos += ::%s::decode_prefix(r.data.substr(r.pos), %s, depth + 1);\n", ind, strings.ReplaceAll(compactIncludeNamespace(s, f.foreign), ".", "::"), ref)
		} else {
			fmt.Fprintf(&b, "%sread(r, %s, depth + 1);\n", ind, ref)
		}
	}
	return b.String()
}

const compactCppRuntime = `// Refusal is a frame this codec refuses: the word and the byte offset at
// which the reader refused it.
struct Refusal : std::runtime_error {
    Refusal(const char* refused, std::size_t at)
        : std::runtime_error(std::string("thrift_compact: ") + refused + " at byte " + std::to_string(at)), word(refused), offset(at) {}
    const char* word;
    std::size_t offset;
};

namespace detail {

inline constexpr int kDepthLimit = 64;

inline void put_uvarint(std::string& out, std::uint64_t v) {
    while (v >= 0x80) {
        out.push_back(static_cast<char>(static_cast<std::uint8_t>(v) | 0x80));
        v >>= 7;
    }
    out.push_back(static_cast<char>(v));
}

inline void put_zigzag(std::string& out, std::int64_t v) {
    put_uvarint(out, (static_cast<std::uint64_t>(v) << 1) ^ static_cast<std::uint64_t>(v >> 63));
}

inline void put_bytes(std::string& out, const std::string& v) {
    put_uvarint(out, v.size());
    out.append(v);
}

inline void put_bytes(std::string& out, const std::vector<std::uint8_t>& v) {
    put_uvarint(out, v.size());
    out.append(v.begin(), v.end());
}

inline void put_field(std::string& out, int& last, int id, int type) {
    const int delta = id - last;
    if (delta > 0 && delta <= 15) {
        out.push_back(static_cast<char>((delta << 4) | type));
    } else {
        out.push_back(static_cast<char>(type));
        put_zigzag(out, id);
    }
    last = id;
}

inline void put_list(std::string& out, std::size_t n, int elem) {
    if (n < 15) {
        out.push_back(static_cast<char>((n << 4) | static_cast<std::size_t>(elem)));
        return;
    }
    out.push_back(static_cast<char>(0xf0 | elem));
    put_uvarint(out, n);
}

struct Reader {
    std::string_view data;
    std::size_t pos = 0;

    [[noreturn]] void fail(const char* word) const { throw Refusal(word, pos); }
    [[noreturn]] static void fail_at(std::size_t at, const char* word) { throw Refusal(word, at); }

    std::uint8_t next() {
        if (pos >= data.size()) fail("malformed");
        return static_cast<std::uint8_t>(data[pos++]);
    }

    // uvarint reads an unsigned varint of at most bits significant bits.
    std::uint64_t uvarint(unsigned bits) {
        const std::size_t at = pos;
        std::uint64_t v = 0;
        for (unsigned shift = 0; shift < 70; shift += 7) {
            const std::uint8_t c = next();
            if (shift >= bits || (bits - shift < 7 && (static_cast<std::uint64_t>(c & 0x7f) >> (bits - shift)) != 0)) fail_at(at, "malformed");
            v |= static_cast<std::uint64_t>(c & 0x7f) << shift;
            if (c < 0x80) return v;
        }
        fail_at(at, "malformed");
    }

    std::int64_t zigzag(unsigned bits) {
        const std::uint64_t u = uvarint(bits);
        return static_cast<std::int64_t>(u >> 1) ^ -static_cast<std::int64_t>(u & 1);
    }

    std::string_view bytes() {
        const std::size_t at = pos;
        const std::uint64_t n = uvarint(32);
        if (n > data.size() - pos || n > 0x7fffffff) fail_at(at, "malformed");
        const std::string_view out = data.substr(pos, static_cast<std::size_t>(n));
        pos += static_cast<std::size_t>(n);
        return out;
    }

    // field reads one field header; it returns false at the struct's stop.
    bool field(int& last, int& id, std::uint8_t& type) {
        const std::uint8_t c = next();
        if (c == 0) return false;
        type = c & 0x0f;
        id = last + (c >> 4);
        if ((c >> 4) == 0) id = static_cast<int>(zigzag(16));
        last = id;
        return true;
    }

    std::pair<std::size_t, std::uint8_t> any_list() {
        const std::size_t at = pos;
        const std::uint8_t c = next();
        std::size_t n = c >> 4;
        if (n == 15) n = static_cast<std::size_t>(uvarint(31));
        if (n > data.size() - pos) fail_at(at, "malformed");
        return {n, static_cast<std::uint8_t>(c & 0x0f)};
    }

    // list reads a list header whose element type must be elem; every
    // element takes at least one byte, so a count is bounded by what remains.
    std::size_t list(std::uint8_t elem) {
        const std::size_t at = pos;
        const auto [n, type] = any_list();
        if (type != elem && n > 0) fail_at(at, "wrong_type");
        return n;
    }

    // skip passes over one value of compact type type, as a reader does
    // with a field it has never heard of.
    void skip(std::uint8_t type, int depth) {
        if (depth > kDepthLimit) fail("depth_exceeded");
        switch (type) {
        case 1:
        case 2:
            return;
        case 3:
            next();
            return;
        case 4:
        case 5:
        case 6:
            uvarint(64);
            return;
        case 7:
            if (data.size() - pos < 8) fail("malformed");
            pos += 8;
            return;
        case 8:
            bytes();
            return;
        case 9:
        case 10: {
            const auto [n, elem] = any_list();
            for (std::size_t i = 0; i < n; ++i) {
                if (elem == 1 || elem == 2) {
                    next();
                } else {
                    skip(elem, depth + 1);
                }
            }
            return;
        }
        case 11: {
            const std::size_t at = pos;
            const std::uint64_t n = uvarint(31);
            if (n == 0) return;
            const std::uint8_t kv = next();
            if (n > data.size() - pos) fail_at(at, "malformed");
            for (std::uint64_t i = 0; i < n; ++i) {
                for (const std::uint8_t t : {static_cast<std::uint8_t>(kv >> 4), static_cast<std::uint8_t>(kv & 0x0f)}) {
                    if (t == 1 || t == 2) {
                        next();
                    } else {
                        skip(t, depth + 1);
                    }
                }
            }
            return;
        }
        case 12: {
            int last = 0;
            int id = 0;
            std::uint8_t t = 0;
            while (field(last, id, t)) skip(t, depth + 1);
            return;
        }
        default:
            fail("malformed");
        }
    }
};

}  // namespace detail

`

const compactCppFrame = `// append_frame appends one IPC-F1 frame: the four-byte big-endian length of
// v's compact encoding, then the encoding.
template <class T>
inline void append_frame(std::string& out, const T& v) {
    const std::size_t at = out.size();
    out.append(4, '\0');
    append(out, v);
    const std::size_t n = out.size() - at - 4;
    out[at] = static_cast<char>((n >> 24) & 0xff);
    out[at + 1] = static_cast<char>((n >> 16) & 0xff);
    out[at + 2] = static_cast<char>((n >> 8) & 0xff);
    out[at + 3] = static_cast<char>(n & 0xff);
}

// frame_length reads an IPC-F1 frame's four-byte head and refuses a body
// longer than limit before any of it is read.
inline std::size_t frame_length(std::string_view head, std::size_t limit) {
    if (head.size() != 4) throw Refusal("malformed", 0);
    const std::size_t n = (static_cast<std::size_t>(static_cast<std::uint8_t>(head[0])) << 24) |
                          (static_cast<std::size_t>(static_cast<std::uint8_t>(head[1])) << 16) |
                          (static_cast<std::size_t>(static_cast<std::uint8_t>(head[2])) << 8) |
                          static_cast<std::size_t>(static_cast<std::uint8_t>(head[3]));
    if (n > limit) throw Refusal("frame_too_large", 0);
    return n;
}

`
