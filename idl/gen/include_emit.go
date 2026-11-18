package main

import (
	"fmt"
	"html"
	"strconv"
	"strings"
)

func includeImports(b backend, s *Definition) []string {
	out := append([]string(nil), b.imports...)
	if b.lang == "python" {
		out = append(out, pyCrashHookImports(s)...)
		out = append(out, pyKeyImports(s)...)
		out = append(out, pyDispatchImports(s)...)
	}
	if b.lang == "javascript" {
		// A JavaScript client row returns its package's hand-written wrapper
		// (sdk_names.tsv): the one module typed resolution may import.
		out = append(out, jsResolveSpecifiers(s)...)
	}
	if b.lang == "go" {
		if s.GoTypeAliases.path != "" {
			out = append(out, "oa_type_alias")
		}
		for _, name := range goImports(serviceTypes(s, usesIntrinsicEndpoint(s, "go"))) {
			out = append(out, strconv.Quote(name))
		}
	}
	for _, imp := range s.Imports {
		switch b.lang {
		case "go":
			out = append(out, dependencyAlias(imp.Alias))
		case "c", "cpp":
			out = append(out, strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, b.lang), ".", "/")+"/rec.h")
		case "python":
			out = append(out, namespaceFor(imp.Def.Namespaces, "python"))
		case "javascript":
			out = append(out, jsInternalSpecifier(s.JSImports[imp.Alias]))
		}
	}
	return out
}
func importPrelude(s *Definition, lang string) string {
	return enumImportPrelude(s, lang) + recordImportPrelude(s, lang)
}
func enumImportPrelude(s *Definition, lang string) string {
	var b strings.Builder
	for _, n := range foreignEnumNames(s) {
		imp := s.ForeignEnums[n]
		switch lang {
		case "go":
			fmt.Fprintf(&b, "type %s = %s.%s\n", goName(n), dependencyAlias(imp.Alias), goName(imp.Name))
			fmt.Fprintf(&b, "func %sValues() []%s { return %s.%sValues() }\n", goName(n), goName(n), dependencyAlias(imp.Alias), goName(imp.Name))
			if imp.Def.Enum(imp.Name).Ann["unknown"] == "refuse" {
				fmt.Fprintf(&b, "func Parse%s(word string)(%s,bool){return %s.Parse%s(word)}\n", goName(n), goName(n), dependencyAlias(imp.Alias), goName(imp.Name))
			}
		case "cpp":
			if imp.Def.Enum(imp.Name).Ann["unknown"] != "refuse" {
				continue
			}
			ns := "::" + strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, lang), ".", "::") + "::"
			fmt.Fprintf(&b, "using %s = %s%s;\n", upperCamelName(n), ns, upperCamelName(imp.Name))
			if imp.Def.Enum(imp.Name).Ann["unknown"] == "refuse" {
				fmt.Fprintf(&b, "inline auto parse_%s(std::string_view word){return %sparse_%s(word);}\n", snakeName(n), ns, snakeName(imp.Name))
			}
		case "python":
			fmt.Fprintf(&b, "\n%s = %s.%s\n", pyClass(s, n), pyDependency(imp.Alias), pascalCase(imp.Name))
		}
	}
	return b.String()
}
func recordImportPrelude(s *Definition, lang string) string {
	var b strings.Builder
	for _, n := range foreignNames(s) {
		imp := s.Foreign[n]
		switch lang {
		case "go":
			fmt.Fprintf(&b, "type %s = %s.%s\n", n, dependencyAlias(imp.Alias), imp.Name)
		case "cpp":
			fmt.Fprintf(&b, "using %s = ::%s::%s;\nstruct Reader;\ninline void enc_%s(std::string&, const %s&, int);\ninline %s decode_%s(Reader&);\n", n, strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, lang), ".", "::"), imp.Name, cppFn(n), n, n, cppFn(n))
		case "python":
			fmt.Fprintf(&b, "\n%s = %s.%s\n", pyClass(s, n), pyDependency(imp.Alias), pascalCase(imp.Name))
		}
	}
	return b.String()
}
func emitIncluded(b backend, s *Definition) (string, error) {
	if err := validateObserveMethodRanges(s); err != nil {
		return "", err
	}
	if b.lang == "c" || len(s.Imports) == 0 && !s.NamedCodecs {
		return b.emit(s)
	}
	if b.lang == "docs" {
		body, err := b.emit(s)
		if err != nil {
			return "", err
		}
		var links strings.Builder
		links.WriteString("<section><h2>Included definitions</h2><ul>")
		for _, imp := range s.Imports {
			fmt.Fprintf(&links, "<li>%s: <code>%s</code>; qualified record types retain the included definition's codec policy.</li>", imp.Alias, html.EscapeString(imp.Path))
		}
		links.WriteString("</ul></section>")
		return strings.Replace(body, "</body>", links.String()+"</body>", 1), nil
	}
	if b.lang == "javascript" {
		return emitJSIncluded(b, s)
	}
	if b.lang == "rust" {
		return emitRustIncluded(b, s), nil
	}
	s = importCarriers(s)
	body, err := b.emit(s)
	if err != nil {
		return "", err
	}
	var imports strings.Builder
	used := usedIncludes(s)
	for _, imp := range s.Imports {
		if !used[imp.Alias] {
			continue
		}
		switch b.lang {
		case "go":
			fmt.Fprintf(&imports, "import %s %q\n", dependencyAlias(imp.Alias), s.GoImports[imp.Alias])
		case "cpp":
			fmt.Fprintf(&imports, "#include <%s/rec.h>\n", strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, b.lang), ".", "/"))
		case "python":
			fmt.Fprintf(&imports, "from %s import _codec as %s\n", namespaceFor(imp.Def.Namespaces, b.lang), pyDependency(imp.Alias))
		}
	}
	switch b.lang {
	case "go":
		body = strings.Replace(body, "package rec\n", "package rec\n"+imports.String(), 1)
	case "cpp":
		body = imports.String() + body
	case "python":
		body = strings.Replace(body, "import enum\n", "import enum\n\n"+imports.String(), 1)
		body = strings.Replace(body, `("buf", "pos", "depth", "proven", "proven_end")`, `("buf", "pos", "depth", "proven", "proven_end", "limit")`, 1)
		body = strings.Replace(body, "self.depth = 0", "self.depth = 0\n        self.limit = _DEPTH_LIMIT", 1)
		body = strings.ReplaceAll(body, "self.depth > _DEPTH_LIMIT", "self.depth > self.limit")
	}
	if b.lang == "python" && len(s.Foreign) > 0 {
		body = strings.Replace(body, "    else:\n        cls, fields = _SERVICE_RECORDS[kind]", "    elif kind in _NAMED_IMPORTED:\n        cls, check = _NAMED_IMPORTED[kind]\n        valid = isinstance(value, cls)\n        if valid:\n            check(value, depth, _DEPTH_LIMIT)\n    else:\n        cls, fields = _SERVICE_RECORDS[kind]", 1)
	}
	var tail strings.Builder
	for _, n := range foreignNames(s) {
		imp := s.Foreign[n]
		switch b.lang {
		case "go":
			fmt.Fprintf(&tail, "\nfunc enc%s(out []byte,v *%s,depth int)(result []byte){defer func(){if p:=recover();p!=nil{if e,ok:=p.(*%s.Refusal);ok{panic(&Refusal{Word:e.Word,Offset:e.Offset})};panic(p)}}();return append(out,%s.Encode%sAt(v,depth)...)}\nfunc(r *reader)decode%s()(*%s,error){v,n,e:=%s.Decode%sAt(r.buf[r.pos:],r.depth,r.depthLimit());if x,ok:=e.(*%s.Refusal);ok{e=&Refusal{Word:x.Word,Offset:r.pos+x.Offset}};r.pos+=n;return v,e}\n", n, n, dependencyAlias(imp.Alias), dependencyAlias(imp.Alias), imp.Name, n, n, dependencyAlias(imp.Alias), imp.Name, dependencyAlias(imp.Alias))
		case "cpp":
			ns := "::" + strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, b.lang), ".", "::") + "::"
			fmt.Fprintf(&tail, "\nnamespace detail {\ninline void enc_%s(std::string& out,const %s& v,int depth){try{out += %sdetail::encode_%s_at(v,depth);}catch(const %sRefusal& e){throw Refusal(e.word,e.offset);}}\ninline %s decode_%s(Reader& r){try{std::size_t n=0;auto v=%sdetail::decode_%s_at(r.buf.substr(r.pos),r.depth,r.depth_limit(),n);r.pos+=n;return v;}catch(const %sRefusal& e){throw Refusal(e.word,r.pos+e.offset);}}\n}  // namespace detail\n", cppFn(n), n, ns, cppFn(imp.Name), ns, n, cppFn(n), ns, cppFn(imp.Name), ns)
		case "python":
			dep := pyDependency(imp.Alias)
			fmt.Fprintf(&tail, "\n\ndef %s(out, v, depth):\n    try:\n        out += %s._encode_%s_at(v, depth)\n    except %s.Refusal as e:\n        raise Refusal(e.word, e.offset) from e\n\n\ndef %s(r):\n    try:\n        v, n = %s._decode_%s_at(r.buf[r.pos:], r.depth, r.limit)\n    except %s.Refusal as e:\n        raise Refusal(e.word, r.pos + e.offset) from e\n    r.pos += n\n    return v\n", pyWriter(n), dep, pyStem(imp.Name), dep, pyReader(n), dep, pyStem(imp.Name), dep)
		}
	}
	if b.lang == "python" {
		tail.WriteString(pyNamedChecks(s))
	}
	for _, st := range s.Structs {
		if s.Envelope(st.Name) {
			continue
		}
		if b.lang == "go" && s.GoTypeAliases.has(st.Name) {
			goNamedTypeAlias(&tail, st.Name)
			continue
		}
		emitNamed(&tail, s, st, b.lang)
	}
	if b.lang == "cpp" {
		if len(s.Imports) > 0 && s.Document != "" {
			fmt.Fprintf(&tail, "\ninline std::string encode(const %s& v){return encode_%s(v);}\n", s.Document, cppFn(s.Document))
		}
		return strings.Replace(body, "\n}  // namespace rec\n", tail.String()+"\n}  // namespace rec\n", 1), nil
	}
	if b.lang == "go" {
		return goUnexportCarriers(body+tail.String(), s), nil
	}
	return body + tail.String(), nil
}
func emitNamed(b *strings.Builder, s *Definition, st Struct, lang string) {
	n := st.Name
	ownerDepth := s.Encoding.DepthLimit
	if st.CodecDepthLimit > 0 {
		ownerDepth = st.CodecDepthLimit
	}
	l := lower(n)
	if lang == "cpp" {
		l = cppFn(n)
	}
	term := ""
	if s.Encoding.TrailingNewline() {
		term = "\n"
	}
	q := strconv.Quote(term)
	derive := ""
	if s.Vocab != nil && st.Name == s.Document && len(s.Services) == 0 {
		switch lang {
		case "go":
			derive = "if e==nil{e=r.derive(v)};"
		case "cpp":
			derive = "detail::derive(r,v);"
		case "python":
			derive = "    _derive(r, v)\n"
		}
	}
	switch lang {
	case "go":
		fmt.Fprintf(b, `
func Decode%[1]sAt(in []byte,depth,limit int)(*%[1]s,int,error){r:=&reader{buf:in,depth:depth,limit:limit};if depth<0||limit<1{return nil,0,r.refuse("depth_exceeded")};r.ws();v,e:=r.decode%[1]s();%[3]sreturn v,r.pos,e}
func Encode%[1]sAt(v *%[1]s,depth int)[]byte{if depth<0||depth>=%[4]d{panic(&Refusal{Word:"depth_exceeded"})};out:=enc%[1]s(nil,v,depth);if _,_,e:=Decode%[1]sAt(out,depth,%[4]d);e!=nil{panic(e)};return out}
func Encode%[1]s(v *%[1]s)[]byte{return append(Encode%[1]sAt(v,0),%[2]s...)}
func Decode%[1]s(in []byte)(*%[1]s,error){v,n,e:=Decode%[1]sAt(in,0,%[4]d);if e!=nil{return nil,e};r:=&reader{buf:in,pos:n};r.ws();if r.pos!=len(in){return nil,r.refuse("trailing_bytes")};%[5]sreturn v,nil}
`, n, q, derive, ownerDepth, membersOneNamed(s, st, "go"))
	case "cpp":
		fmt.Fprintf(b, `
namespace detail {
inline %[1]s decode_%[2]s_at(std::string_view in,int depth,int limit,std::size_t& consumed){detail::Reader r{in};if(depth<0||limit<1)r.refuse("depth_exceeded");r.depth=depth;r.limit=limit<%[5]d?limit:%[5]d;r.skip_ws();auto v=detail::decode_%[2]s(r);%[4]sconsumed=r.pos;return v;}
inline std::string encode_%[2]s_at(const %[1]s& v,int depth){detail::Reader r{""};if(depth<0||depth>=%[5]d)r.refuse("depth_exceeded");std::string out;detail::enc_%[2]s(out,v,depth);std::size_t n=0;decode_%[2]s_at(out,depth,%[5]d,n);return out;}
}  // namespace detail
inline std::string encode_%[2]s(const %[1]s& v){return detail::encode_%[2]s_at(v,0)+%[3]s;}
inline %[1]s decode_%[2]s(std::string_view in){std::size_t n=0;auto v=detail::decode_%[2]s_at(in,0,%[5]d,n);detail::Reader r{in};r.pos=n;r.skip_ws();if(r.pos!=in.size())r.refuse("trailing_bytes");%[6]sreturn v;}
`, n, l, q, derive, ownerDepth, membersOneNamed(s, st, "cpp"))
	case "python":
		fmt.Fprintf(b, `

def _decode_%[1]s_at(data, depth, limit):
    r = _Reader(bytes(data))
    if depth < 0 or limit < 1:
        raise r.refuse("depth_exceeded")
    r.depth = depth
    r.limit = min(limit, _DEPTH_LIMIT)
    r.ws()
    v = _read_%[1]s(r)
%[3]s    return v, r.pos


def _encode_%[1]s_at(v, depth):
    if depth < 0 or depth >= _DEPTH_LIMIT:
        raise _Reader(b"").refuse("depth_exceeded")
    _check_%[1]s(v, depth, _DEPTH_LIMIT)
    out = bytearray()
    _write_%[1]s(out, v, depth)
    return bytes(out)


def encode_%[1]s(v):
    return _encode_%[1]s_at(v, 0) + %[2]s.encode()


def decode_%[1]s(data):
    v, n = _decode_%[1]s_at(data, 0, _DEPTH_LIMIT)
    r = _Reader(bytes(data))
    r.pos = n
    r.ws()
    if r.pos != len(r.buf):
        raise r.refuse("trailing_bytes")
%[4]s    return v
`, pyStem(n), q, derive, membersOneNamed(s, st, "python"))
	}
}

// Reuse the service's strict Python value checker for standalone named records.
// Imported records delegate their fields to the owning module's generated check.
func pyNamedChecks(s *Definition) string {
	s = enumCarriers(s)
	var b strings.Builder
	b.WriteString("\n\n_NAMED_IMPORTED = {}\n")
	for _, n := range foreignNames(s) {
		imp := s.Foreign[n]
		dep := pyDependency(imp.Alias)
		fmt.Fprintf(&b, "\n\ndef _check_%s(v, depth, limit):\n    try:\n        %s._check_%s(v, depth, limit)\n    except %s.Refusal as e:\n        raise Refusal(e.word, e.offset) from e\n\n\n_NAMED_IMPORTED[%q] = (%s, _check_%s)\n", pyStem(n), dep, pyStem(imp.Name), dep, n, pyClass(s, n), pyStem(n))
	}
	b.WriteString("\n_NAMED_RECORDS = {\n")
	for _, st := range s.Structs {
		fmt.Fprintf(&b, "    %q: (%s, [", st.Name, pyClass(s, st.Name))
		for _, f := range st.Fields {
			fmt.Fprintf(&b, "(%q, %q, %q), ", f.Ident("python"), pyKind(f), f.Omit)
		}
		b.WriteString("]),\n")
	}
	b.WriteString("}\n\n\n")
	checker := pyServiceCommon[strings.Index(pyServiceCommon, "def _service_check"):]
	checker = strings.NewReplacer("_service_check", "_named_check", "_SERVICE_RECORDS", "_NAMED_RECORDS", "_DEPTH_LIMIT", "limit", "depth=0):", "depth=0, limit=_DEPTH_LIMIT):", "depth + 1)", "depth + 1, limit)").Replace(checker)
	checker = strings.Replace(checker, "    if kind == \"string\":", "    if kind == \"binary\":\n        valid = type(value) is bytes\n    elif kind == \"string\":", 1)
	checker = strings.Replace(checker, "    else:\n        cls, fields = _NAMED_RECORDS[kind]", "    elif kind in _NAMED_IMPORTED:\n        cls, check = _NAMED_IMPORTED[kind]\n        valid = isinstance(value, cls)\n        if valid:\n            check(value, depth, limit)\n    else:\n        cls, fields = _NAMED_RECORDS[kind]", 1)
	b.WriteString(checker)
	for _, st := range s.Structs {
		fmt.Fprintf(&b, "\n\ndef _check_%s(v, depth=0, limit=_DEPTH_LIMIT):\n    _named_check(%q, v, depth, min(limit, _DEPTH_LIMIT))\n", pyStem(st.Name), st.Name)
	}
	return b.String()
}

func dependencyAlias(alias string) string { return "oa_dependency_" + alias }
