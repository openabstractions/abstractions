package main

import (
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func mono(s string) string { return "<code>" + html.EscapeString(s) + "</code>" }

// Schema prose supports only canonical public-definition links. All other
// source text remains escaped, including HTML and unsupported link syntax.
var definitionDocLink = regexp.MustCompile(`\[([^\[\]\r\n]+)\]\((https://openabstractions\.github\.io/reference\.html#concept-[a-z][a-z0-9]*(?:[.-][a-z0-9]+)*)\)`)

func docHTML(text string) string {
	var b strings.Builder
	end := 0
	for _, match := range definitionDocLink.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString(html.EscapeString(text[end:match[0]]))
		b.WriteString(`<a href="` + html.EscapeString(text[match[4]:match[5]]) + `">`)
		b.WriteString(html.EscapeString(text[match[2]:match[3]]))
		b.WriteString(`</a>`)
		end = match[1]
	}
	b.WriteString(html.EscapeString(text[end:]))
	return b.String()
}

// A declaration's heading can reuse its own exact-name canonical link. Links
// about other symbols do not define this one; conflicting targets stay plain.
func symbolDocHTML(name, doc string) string {
	target := ""
	for _, match := range definitionDocLink.FindAllStringSubmatch(doc, -1) {
		if match[1] != name {
			continue
		}
		if target != "" && target != match[2] {
			return mono(name)
		}
		target = match[2]
	}
	if target == "" {
		return mono(name)
	}
	return `<a href="` + html.EscapeString(target) + `">` + mono(name) + `</a>`
}

func rule(tag string) string { return `<span class="tag">[` + tag + `]</span>` }

func heading(b *strings.Builder, level int, id, title, tag string) {
	if tag != "" {
		title += " " + rule(tag)
	}
	fmt.Fprintf(b, "<h%d id=%q>%s</h%d>\n", level, id, title, level)
}

func table(b *strings.Builder, head []string, rows [][]string) {
	b.WriteString(`<div class="wrap"><table>` + "\n<thead><tr>")
	for _, h := range head {
		fmt.Fprintf(b, "<th>%s</th>", html.EscapeString(h))
	}
	b.WriteString("</tr></thead>\n<tbody>\n")
	for _, r := range rows {
		b.WriteString("<tr>")
		for _, c := range r {
			fmt.Fprintf(b, "<td>%s</td>", c)
		}
		b.WriteString("</tr>\n")
	}
	b.WriteString("</tbody></table></div>\n")
}

func genDocs(s *Definition) string {
	b := &strings.Builder{}
	docsOpen(b, s)
	docsServices(b, s)
	docsEncoding(b, s)
	docsTypes(b, s)
	docsStructs(b, s)
	docsEnums(b, s)
	docsConsts(b, s)
	docsVocabulary(b, s)
	docsRefusals(b, s)
	if !s.NoIPC {
		docsProtocol(b, s)
	}
	docsClose(b)
	return b.String()
}

func docsOpen(b *strings.Builder, s *Definition) {
	b.WriteString(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenAbstractions — schema</title>
<link rel="stylesheet" href="style.css">

<main>
<nav class="site" aria-label="Primary navigation"><a class="name" href="index.html">OpenAbstractions</a>
<a href="adopt.html">Adopt</a><a href="cases.html">Cases</a><a href="whats-new.html">What's new</a><span class="nav-devs-label">for developers</span><a href="reference.html">Reference</a><a href="coverage.html">Coverage</a><a href="catalogue.html">Catalogue</a><a href="https://github.com/openabstractions">GitHub</a></nav>


<h1>Schema</h1>
<p class="lead">Use this reference to inspect fields, methods, accepted values and failure outcomes. For setup and working examples, start with the <a href="reference.html">API guide</a>.</p>
`)
	if ns := namespaceFor(s.Namespaces, "docs"); ns != "" {
		fmt.Fprintf(b, "<p>Definition: %s</p>\n", mono(ns))
	}
	var sections []string
	add := func(id, name string) {
		sections = append(sections, "<a href=\"#"+html.EscapeString(id)+"\">"+html.EscapeString(name)+"</a>")
	}
	for _, svc := range s.Services {
		add("service-"+svc.Name, svc.Name)
	}
	add("types", "Types")
	add("structs", "Fields")
	if len(s.Enums) > 0 {
		add("enums", "Enumerations")
	}
	if len(s.Consts) > 0 {
		add("constants", "Constants")
	}
	add("encoding", "Encoding")
	if s.Vocab != nil {
		add("vocabulary", "Vocabulary")
	}
	if len(s.Refusals) > 0 {
		add("refusals", "Refusals")
	}
	if !s.NoIPC && s.Proto != nil {
		add("protocol", "Protocol")
	}
	fmt.Fprintf(b, "<nav aria-label=\"Schema sections\" class=\"meta\">%s</nav>\n", strings.Join(sections, " · "))
}

func docsClose(b *strings.Builder) {
	b.WriteString(`
<footer>
<p><a href="index.html">Overview</a> · <a href="cases.html">Cases</a> · <a href="reference.html">Reference</a> · <a href="evidence.html">Evidence</a> · <a href="coverage.html">Coverage</a> · <a href="adopt.html">Adopt</a> ·
<a href="https://github.com/openabstractions">github.com/openabstractions</a></p>
<a href="threat-model.html">Security</a></footer>
</main>
</html>
`)
}

func docsEncoding(b *strings.Builder, s *Definition) {
	heading(b, 2, "encoding", "Encoding", "DEF-E1")
	e := s.Encoding
	if e.Compact() {
		table(b, []string{"setting", "value", "rule"}, [][]string{
			{mono("encoding"), mono("thrift_compact"), rule("DEF-E10")},
			{mono("frame"), mono("IPC-F1"), rule("DEF-E10")},
			{mono("depth_limit"), mono(strconv.Itoa(e.DepthLimit)), rule("DEF-E10")},
		})
		return
	}
	settings := [][3]string{
		{"escape", e.Escape, "DEF-E2"},
		{"indent", strconv.Itoa(e.Indent), "DEF-E3"},
		{"map_keys", e.MapKeys, "DEF-E4"},
		{"numbers", e.Numbers, "DEF-E5"},
		{"opaque", e.Opaque, "DEF-E6"},
		{"terminator", e.Terminator, "DEF-E7"},
		{"duplicate_keys", e.DuplicateKeys, "DEF-E8"},
		{"depth_limit", strconv.Itoa(e.DepthLimit), "DEF-E9"},
	}
	rows := make([][]string, 0, len(settings))
	for _, x := range settings {
		rows = append(rows, []string{mono(x[0]), mono(x[1]), rule(x[2])})
	}
	table(b, []string{"setting", "value", "rule"}, rows)
}

func isContainer(t string) bool {
	return strings.HasPrefix(t, "list<") || strings.HasPrefix(t, "map<")
}

func fieldTypes(s *Definition) []string {
	seen := map[string]bool{}
	var names []string
	for _, st := range s.Structs {
		for _, f := range st.Fields {
			if !seen[f.Type] {
				seen[f.Type] = true
				names = append(names, f.Type)
			}
		}
	}
	sort.Strings(names)
	return names
}

func docsTypes(b *strings.Builder, s *Definition) {
	heading(b, 2, "types", "Types", "")
	var builtIn, declared, containers, repeated, strMaps, opaque []string
	for _, n := range fieldTypes(s) {
		switch {
		case n == "json":
			opaque = append(opaque, mono(n))
		case s.Repeated(n) != "":
			repeated = append(repeated, mono(n))
		case n == "map<string,string>":
			strMaps = append(strMaps, mono(n))
		case isContainer(n):
			containers = append(containers, mono(n))
		case s.IsStruct(n):
			declared = append(declared, mono(n))
		default:
			builtIn = append(builtIn, mono(n))
		}
	}
	kinds := []struct {
		label   string
		members []string
	}{
		{"built in", builtIn},
		{"declared below", declared},
		{"container " + rule("DEF-T3"), containers},
		{"repeated record " + rule("DEF-A9"), repeated},
		{"string map " + rule("DEF-A10"), strMaps},
		{"opaque " + rule("DEF-A3"), opaque},
	}
	rows := make([][]string, 0, len(kinds))
	for _, kind := range kinds {
		if len(kind.members) > 0 {
			rows = append(rows, []string{kind.label, strings.Join(kind.members, " ")})
		}
	}
	table(b, []string{"kind", "types"}, rows)
	if len(s.Typedefs) == 0 {
		return
	}
	heading(b, 3, "named-types", "Named types", "DEF-T2")
	fmt.Fprintf(b, "<p class=\"meta\">One spelling is written %s and a wider set is read %s; the width between them is the interoperability guarantee.</p>\n",
		rule("DEF-G2"), rule("DEF-G1"))
	rows = make([][]string, 0, len(s.Typedefs))
	namedBounds := false
	for _, td := range s.Typedefs {
		if _, ok := td.Ann["length"]; ok {
			namedBounds = true
		}
		if _, ok := td.Ann["pattern"]; ok {
			namedBounds = true
		}
	}
	for _, td := range s.Typedefs {
		w, r := "—", "—"
		if td.Grammar.Write != "" {
			w = mono(td.Grammar.Write)
		}
		if td.Grammar.Read != "" {
			r = mono(td.Grammar.Read)
		}
		row := []string{mono(td.Alias), mono(td.Base), w, r}
		if namedBounds {
			var bounds []string
			if spec, ok := td.Ann["length"]; ok {
				bounds = append(bounds, "length "+spec+" UTF-8 bytes")
			}
			if spec, ok := td.Ann["pattern"]; ok {
				bounds = append(bounds, "pattern "+spec)
			}
			row = append(row, mono(strings.Join(bounds, "; ")))
		}
		rows = append(rows, row)
	}
	columns := []string{"name", "is", "written", "read"}
	if namedBounds {
		columns = append(columns, "constraints")
	}
	table(b, columns, rows)
}

func presence(f Field) string {
	bound := ""
	if text := constraintText(f); text != "" {
		bound = "; " + html.EscapeString(text) + "; refusal " + mono(boundWord)
	}
	switch f.Omit {
	case "never":
		if value, ok := f.Ann["equals"]; ok {
			return "required; equals " + mono(value) + "; refusal " + mono(f.Ann["equals_refusal"]) + bound
		}
		return "required" + bound
	default:
		return "optional · omitted when " + html.EscapeString(f.Omit) + bound
	}
}

func otherNames(f Field) string {
	var keys []string
	for k := range f.Ann {
		if strings.HasSuffix(k, ".name") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "—"
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, mono(strings.TrimSuffix(k, ".name"))+" "+mono(f.Ann[k]))
	}
	return strings.Join(out, ", ")
}

func structNotes(s *Definition, st Struct, citeSize bool) []string {
	var notes []string
	if st.Document {
		notes = append(notes, "the document "+rule("DEF-A1"))
	}
	if s.Proto != nil && s.Proto.Request == st.Name {
		notes = append(notes, `the <a href="#protocol">protocol request</a>`)
	}
	if s.Proto != nil && s.Proto.Response == st.Name {
		notes = append(notes, `the <a href="#protocol">protocol response</a>`)
	}
	notes = append(notes, "unknown fields "+mono(st.UnknownFields))
	sizeRule := ""
	if citeSize {
		sizeRule = " " + rule("DEF-A12")
	}
	if st.Ann["chunk"] == "true" {
		notes = append(notes, "one chunk of a stream"+sizeRule)
	}
	if n := st.maxEncoded(); n > 0 {
		notes = append(notes, fmt.Sprintf("compact value span at most %d bytes; raw value span at most %d bytes%s", n, max(n, recordCeiling), sizeRule))
	}
	return notes
}

func docsStructs(b *strings.Builder, s *Definition) {
	heading(b, 2, "structs", "Structs", "DEF-T1")
	fmt.Fprintf(b, "<p class=\"meta\">A field is required, or says when it is omitted %s. Each struct says on its own what it does with a field name it has never heard of %s. A wire name never moves; where a language must spell it differently the field says so %s.</p>\n",
		rule("DEF-A4"), rule("DEF-A7"), rule("DEF-A2"))
	sizeCited := false
	for _, st := range s.Structs {
		fmt.Fprintf(b, "<h3 id=%q>%s</h3>\n", "struct-"+st.Name, symbolDocHTML(st.Name, st.Ann["doc"]))
		fmt.Fprintf(b, "<p class=\"meta\">%s</p>\n", strings.Join(structNotes(s, st, !sizeCited), " · "))
		sizeCited = sizeCited || st.Ann["chunk"] == "true" || st.maxEncoded() > 0
		rows := make([][]string, 0, len(st.Fields))
		for _, f := range st.Fields {
			t := f.Type
			if f.Alias != "" {
				t = f.Alias
			}
			rows = append(rows, []string{
				strconv.Itoa(f.ID), mono(f.Name), mono(t), presence(f), otherNames(f),
			})
		}
		table(b, []string{"id", "field", "type", "presence", "named elsewhere"}, rows)
	}
}

func docsEnums(b *strings.Builder, s *Definition) {
	if len(s.Enums) == 0 {
		return
	}
	heading(b, 2, "enums", "Enumerations", "DEF-T5")
	if hasEnumFields(s) {
		b.WriteString("<p>Enum fields carry JSON strings containing exact member wire spellings, never numeric IDs. Unknown names are preserved with grant and refused as bad_enum with refuse on read and write. Optional absent fields preserve presence separately from an empty string.</p>\n")
	}
	fmt.Fprintf(b, "<p class=\"meta\">An enumeration is a closed vocabulary of wire names, and each one says on its own what a reader does with a member it has never heard of %s.</p>\n", rule("DEF-A5"))
	for _, en := range s.Enums {
		fmt.Fprintf(b, "<h3 id=%q>%s</h3>\n", "enum-"+en.Name, symbolDocHTML(en.Name, en.Ann["doc"]))
		fmt.Fprintf(b, "<p class=\"meta\">a member this reader does not know is %s</p>\n",
			mono(en.Ann["unknown"]))
		keys := en.MemberAnn()
		head := append([]string{"id", "member", "wire"}, keys...)
		rows := make([][]string, 0, len(en.Members))
		for _, m := range en.Members {
			wire := mono(m.WireName())
			r := []string{strconv.Itoa(m.ID), mono(m.Name), wire}
			for _, k := range keys {
				if v, ok := m.Ann[k]; ok {
					r = append(r, mono(v))
				} else {
					r = append(r, "—")
				}
			}
			rows = append(rows, r)
		}
		table(b, head, rows)
	}
}

func docsConsts(b *strings.Builder, s *Definition) {
	if len(s.Consts) == 0 {
		return
	}
	heading(b, 2, "constants", "Constants", "DEF-A6")
	rows := make([][]string, 0, len(s.Consts))
	for _, c := range s.Consts {
		var vals []string
		for _, n := range c.Ints {
			vals = append(vals, strconv.FormatInt(n, 10))
		}
		vals = append(vals, c.Strings...)
		rows = append(rows, []string{mono(c.Name), mono(c.Type), mono(strings.Join(vals, ", "))})
	}
	table(b, []string{"name", "type", "value"}, rows)
}

func docsVocabulary(b *strings.Builder, s *Definition) {
	if s.Vocab == nil {
		return
	}
	v := s.Vocab
	heading(b, 2, "vocabulary", "Vocabulary "+mono(v.Name), "DEF-A8")
	fmt.Fprintf(b, "<p class=\"meta\">declared of %s · carried in %s · the subset a reader must know in %s</p>\n",
		mono(v.Of), mono(v.Names), mono(v.Critical))
	rows := make([][]string, 0, len(v.Terms))
	for _, t := range v.Terms {
		strip := "—"
		if t.StripCritical {
			strip = mono("true")
		}
		rows = append(rows, []string{strconv.Itoa(t.ID), mono(t.Name), docsPredicate(t), strip})
	}
	table(b, []string{"id", "term", "present when", "critical marking stripped"}, rows)
}

func docsPredicate(t Term) string {
	switch {
	case t.Always():
		return "always"
	case t.Member != "":
		return mono(t.When) + " is a member of the opaque value, and not null"
	case t.Membership():
		words := make([]string, len(t.Is))
		for i, w := range t.Is {
			words[i] = mono(w)
		}
		return mono(t.When) + " is one of " + strings.Join(words, ", ")
	}
	return mono(t.When) + " is present"
}

func docsRefusals(b *strings.Builder, s *Definition) {
	if len(s.Refusals) == 0 {
		return
	}
	heading(b, 2, "refusals", "Refusal words", "DEF-R1")
	rows := make([][]string, 0, len(s.Refusals))
	for _, r := range s.Refusals {
		rows = append(rows, []string{strconv.Itoa(r.ID), mono(r.Word), mono(r.Stage)})
	}
	table(b, []string{"order", "word", "stage"}, rows)
}

func docsProtocol(b *strings.Builder, s *Definition) {
	if s.Proto == nil {
		return
	}
	p := s.Proto
	heading(b, 2, "protocol", "Protocol "+mono(p.Name), "DEF-P1")
	fmt.Fprintf(b, "<p class=\"meta\">request %s · response %s · the operation in %s · the verdict in %s from %s · an operation this peer does not know is %s</p>\n",
		mono(p.Request), mono(p.Response), mono(p.OpField), mono(p.Verdict), mono(p.Verdicts), mono(p.Unknown))
	rows := make([][]string, 0, len(p.Operations))
	for _, op := range p.Operations {
		rows = append(rows, []string{strconv.Itoa(op.ID), mono(op.Name)})
	}
	table(b, []string{"id", "operation"}, rows)
}

func docsServices(b *strings.Builder, s *Definition) {
	for _, svc := range s.Services {
		label := "Service "
		if s.NoIPC {
			label = "Interface "
		}
		heading(b, 2, "service-"+svc.Name, label+symbolDocHTML(svc.Name, svc.Doc), "DEF-S1")
		fmt.Fprintf(b, "<p>%s</p>\n", docHTML(svc.Doc))
		if s.NoIPC {
			b.WriteString("<p>Interface-only output: implement these methods directly. No IPC client, dispatcher, message envelope or transport binding is emitted. Record codecs remain available. Method return/error signatures are retained; oneway marks the schema declaration, not a delivery or persistence guarantee for a direct call.</p>\n")
		} else {
			fmt.Fprintf(b, "<p>Wire identity: %s</p>\n", mono(svc.WireName))
			if len(svc.ErrorCodes) > 0 {
				codes := make([]string, len(svc.ErrorCodes))
				for i, w := range svc.ErrorCodes {
					codes[i] = mono(w)
				}
				fmt.Fprintf(b, "<p>Handler error codes, declared by %s: %s. Generated bindings name each as a ServiceErrorCode member beside the dispatcher's own codes.</p>\n", mono(svc.ErrorCodesConst), strings.Join(codes, ", "))
			}
			if len(s.Services) > 1 {
				b.WriteString("<p>Multiple services share this namespace. Generated ServiceName (Go) and service_name (C++/Python) validate the request envelope and version before returning its service identity for routing. Go ServiceMethod returns the service and method routing pair through the same strict decoder, exposing no arguments. The selected generated dispatcher validates the method and typed arguments; these selectors do not authorize callers or establish a handler outcome.</p>\n")
			}
			b.WriteString("<p>Frames carry version, service, method and typed arguments. Transport owns framing, associated exchanges, deadlines and connections. Unknown version/service/method and malformed arguments are rejected before invoking a handler. One-way WriteFrame success means local submission, not remote acceptance or persistence.</p>\n")
			if svcReplies(svc) {
				b.WriteString("<p>Request-response methods use ExchangeFrame. Replies carry version, service, method, ok and payload; success payload contains typed value (or an empty object for void). Error payload contains nonempty code and message, which may be empty. ServiceError preserves unknown codes. Unexpected handler failures become internal without private details; invalid results become invalid_result. Clients validate reply identity and result before exposing it. A malformed frame or transport failure remains a local error; the transport must associate each response with its exchange. C++ dispatchers are pure protocol bindings, not listening servers.</p>\n")
			}
		}
		traitCited := false
		for _, m := range svc.Methods {
			fmt.Fprintf(b, "<p>%s</p>\n", docHTML(m.Doc))
			mode := "request-response"
			result := m.Result.Type
			if m.Oneway {
				mode = "oneway"
				result = "void"
			}
			trait := ""
			if text := traitText(m); text != "" {
				trait = " · " + html.EscapeString(text)
				if !traitCited {
					trait += " " + rule("DEF-S3")
					traitCited = true
				}
			}
			fmt.Fprintf(b, "<h3>%s</h3><p>%s %s%s</p><ul>\n", mono(m.Name), mono(mode), mono(result), trait)
			for _, f := range m.Args {
				mode := presence(f)
				if f.Omit == "never" {
					mode += ", including zero/false/empty"
				}
				fmt.Fprintf(b, "<li>Argument %d: %s %s (%s)</li>\n", f.ID, mono(f.Type), mono(f.Name), mode)
			}
			b.WriteString("</ul>\n")
			if p := m.ResultPostcondition; p != nil {
				fmt.Fprintf(b, "<p>Service result postcondition: %s is present exactly when %s is %s. Clients validate before return; dispatchers validate before reply. Standalone record codecs remain structural.</p>\n", mono(p.Payload.Name), mono(p.Discriminator.Name), mono(strings.Join(p.Members, " or ")))
			}
		}
	}
}
