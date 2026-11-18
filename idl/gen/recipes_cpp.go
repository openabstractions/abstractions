package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The C++ backend of short calls. Each workflow becomes one function
// template in a header
//
//	template <class Transport>
//	<Workflow>Output <Workflow>(Transport& <service>, ..., const <Workflow>Input& in)
//
// that runs its steps through the generated clients of the source headers.
// A step that fails throws StepError naming the workflow, the step, the
// operation and the step's own cause, with the call's exception when the
// call itself failed. A binary input is a Reader that fills a buffer and
// returns how many bytes it wrote, zero at the end. The steps of an
// x-oa-each workflow step run one after another.

type recipeCpp struct {
	g  *recipeGo
	ns string
	// texts and outTypes hold each workflow once generated; order is the
	// order they were finished in, callees first; busy marks the workflows
	// being generated.
	texts    map[string]string
	order    []string
	outTypes map[string]map[string]rtype
	busy     map[string]bool
	objText  map[string]string
	objOrder []string
	includes map[string]bool
	// subNs is the C++ namespace of each source that is another recipes file.
	subNs map[string]string
	// clientNs holds the C++ namespaces whose generated clients a step calls.
	clientNs map[string]bool
}

// cppRecipesNamespace is the namespace of a recipes file's header: its first
// Thrift source's C++ namespace with the last part read as recipes.
func cppRecipesNamespace(doc *recipeDoc, srcs map[string]*recipeSrc) string {
	for _, s := range doc.SourceDescriptions {
		src := srcs[s.Name]
		if src == nil || src.def == nil {
			continue
		}
		parts := strings.Split(namespaceFor(src.def.Namespaces, "cpp"), ".")
		parts[len(parts)-1] = "recipes"
		return strings.Join(parts, ".")
	}
	return ""
}

func cppNs(dotted string) string { return "::" + strings.ReplaceAll(dotted, ".", "::") }

var cppTypeToken = regexp.MustCompile(`(^|[^:A-Za-z0-9_])([A-Z][A-Za-z0-9_]*)`)

// cppT is the type's C++ spelling in the generated header.
func (c *recipeCpp) cppT(t rtype) (string, error) {
	if t.list != nil {
		e, err := c.cppT(*t.list)
		return "std::vector<" + e + ">", err
	}
	if t.obj != nil {
		if src, name, ok := strings.Cut(t.obj.name, "."); ok {
			return cppNs(c.subNs[src]) + "::" + name, nil
		}
		return t.obj.name, c.objStruct(t.obj)
	}
	if t.src == nil {
		switch t.f.Type {
		case "string":
			return "std::string", nil
		case "i64":
			return "std::int64_t", nil
		case "bool":
			return "bool", nil
		case "binary":
			return "std::vector<std::uint8_t>", nil
		case "stream":
			return "Reader", nil
		case "sink":
			return "Writer", nil
		}
		return "", fmt.Errorf("no C++ type for %s", t.f.Type)
	}
	ns := namespaceFor(t.src.def.Namespaces, "cpp")
	c.includes[strings.ReplaceAll(ns, ".", "/")+"/rec.h"] = true
	raw := cppType(t.src.def, t.f)
	return cppTypeToken.ReplaceAllString(raw, "${1}"+cppNs(ns)+"::${2}"), nil
}

// optional reports a value C++ holds in std::optional.
func (c *recipeCpp) optional(t rtype) bool {
	s, err := c.cppT(t)
	return err == nil && strings.HasPrefix(s, "std::optional<")
}

// objStruct writes the struct of an object an array input holds, once.
func (c *recipeCpp) objStruct(o *recipeObj) error {
	if _, done := c.objText[o.name]; done {
		return nil
	}
	c.objText[o.name] = ""
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is one object of an array input.\nstruct %s {\n", o.name, o.name)
	for _, n := range o.names {
		ct, err := c.cppT(o.props[n])
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "    %s %s%s;\n", ct, cppIdent(n), cppZero(ct))
	}
	b.WriteString("};\n\n")
	c.objText[o.name] = b.String()
	c.objOrder = append(c.objOrder, o.name)
	return nil
}

func cppZero(ct string) string {
	switch ct {
	case "std::int64_t", "std::int32_t":
		return " = 0"
	case "bool":
		return " = false"
	}
	return "{}"
}

func (c *recipeCpp) walk(v rval, pointer string) (rval, error) {
	if pointer == "" {
		return v, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return rval{}, fmt.Errorf("JSON pointer %q must start with /", pointer)
	}
	for _, seg := range strings.Split(pointer[1:], "/") {
		if v.t.obj != nil {
			p, ok := v.t.obj.props[seg]
			if !ok {
				return rval{}, fmt.Errorf("%s: the object has no property %s", pointer, seg)
			}
			v = rval{expr: v.expr + "." + cppIdent(seg), guards: v.guards, t: p, pointer: v.pointer + "/" + seg}
			continue
		}
		if v.t.src == nil || v.t.list != nil {
			return rval{}, fmt.Errorf("%s: %s is not a record", pointer, v.expr)
		}
		st := v.t.src.def.Struct(v.t.f.Type)
		if st == nil || len(st.Fields) == 0 {
			return rval{}, fmt.Errorf("%s: %s is not a record of its source", pointer, v.t.f.Type)
		}
		var field *Field
		for i := range st.Fields {
			if st.Fields[i].Name == seg {
				field = &st.Fields[i]
			}
		}
		if field == nil {
			return rval{}, fmt.Errorf("%s: record %s has no field %s", pointer, st.Name, seg)
		}
		guards := append([]string(nil), v.guards...)
		access := v.expr + "." + field.Ident("cpp")
		if c.optional(v.t) {
			guards = append(guards, v.expr+".has_value()")
			access = v.expr + "->" + field.Ident("cpp")
		}
		v = rval{expr: access, guards: guards, t: rtype{src: v.t.src, f: *field}, parent: v.expr, parentT: v.t, pointer: v.pointer + "/" + seg}
	}
	return v, nil
}

func (c *recipeCpp) value(e string, sc *recipeScope) (rval, error) {
	if base, member, ok := splitStar(e); ok {
		list, err := c.value(base, sc)
		if err != nil {
			return rval{}, err
		}
		elem, ok := element(list.t)
		if !ok || len(list.guards) > 0 {
			return rval{}, fmt.Errorf("%s: %s is not a present list", e, base)
		}
		et, err := c.cppT(elem)
		if err != nil {
			return rval{}, err
		}
		m, err := c.walk(rval{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return rval{}, err
		}
		if len(m.guards) > 0 || c.optional(m.t) {
			return rval{}, fmt.Errorf("%s: member %s may be absent", e, member)
		}
		mt, err := c.cppT(m.t)
		if err != nil {
			return rval{}, err
		}
		expr := fmt.Sprintf("[&] { std::vector<%s> out; out.reserve(%s.size()); for (const %s& x : %s) out.push_back(%s); return out; }()", mt, list.expr, et, list.expr, m.expr)
		return rval{expr: expr, t: rtype{list: &m.t}, pointer: e}, nil
	}
	head, pointer, _ := strings.Cut(e, "#")
	var v rval
	switch {
	case strings.HasPrefix(head, "$inputs."):
		name := strings.TrimPrefix(head, "$inputs.")
		if n, fields, ok := strings.Cut(name, "."); ok {
			name = n
			pointer = "/" + strings.ReplaceAll(fields, ".", "/") + pointer
			head = "$inputs." + n
		}
		t, ok := sc.inputs[name]
		if !ok {
			return rval{}, fmt.Errorf("%s: workflow %s has no input %s", e, sc.flow.WorkflowID, name)
		}
		v = rval{expr: "in." + cppIdent(name), t: t}
	case strings.HasPrefix(head, "$steps."):
		step, out, ok := strings.Cut(strings.TrimPrefix(head, "$steps."), ".outputs.")
		if !ok {
			return rval{}, fmt.Errorf("%s: write $steps.<stepId>.outputs.<name>", e)
		}
		outs, known := sc.steps[step]
		if !known {
			return rval{}, fmt.Errorf("%s: step %s comes later or does not exist", e, step)
		}
		o, known := outs[out]
		if !known {
			return rval{}, fmt.Errorf("%s: step %s has no output %s", e, step, out)
		}
		v = o
	case strings.HasPrefix(head, "$outputs."):
		o, ok := sc.outputs[strings.TrimPrefix(head, "$outputs.")]
		if !ok {
			return rval{}, fmt.Errorf("%s: only a workflow step reads the outputs of the workflow it calls, and only those it declares", e)
		}
		v = o
	case head == "$response.body":
		if sc.response == nil {
			return rval{}, fmt.Errorf("%s: no response here", e)
		}
		v = *sc.response
	case head == "$x-oa-item":
		if sc.item == nil {
			return rval{}, fmt.Errorf("%s: only x-oa-each, and x-oa-paginate's until, collect and outputs, read the item", e)
		}
		v = *sc.item
	case head == "$x-oa-offset":
		if sc.offset == nil {
			return rval{}, fmt.Errorf("%s: only an x-oa-each step reads the offset", e)
		}
		v = *sc.offset
	case head == "$x-oa-collected":
		if sc.collected == nil {
			return rval{}, fmt.Errorf("%s: only a step with x-oa-paginate collect reads it", e)
		}
		v = *sc.collected
	case head == "$x-oa-written":
		if sc.written == nil {
			return rval{}, fmt.Errorf("%s: only an x-oa-copy step reads the bytes written", e)
		}
		v = *sc.written
	default:
		return rval{}, fmt.Errorf("%s is not a runtime expression this generator reads", e)
	}
	v.pointer = head
	return c.walk(v, pointer)
}

// literal is a literal of type t in C++. An enum compares with its wire
// name, as the generated enums and open vocabularies both allow.
func (c *recipeCpp) literal(t rtype, raw string) (string, error) {
	if t.src != nil && t.f.EnumType != nil && !t.f.EnumList {
		word := strings.Trim(raw, "'")
		for _, m := range t.f.EnumType.Members {
			if m.Name == word {
				return "std::string_view(" + strconv.Quote(word) + ")", nil
			}
		}
		return "", fmt.Errorf("%s has no member %s", t.f.EnumType.Name, raw)
	}
	switch t.f.Type {
	case "bool":
		if raw == "true" || raw == "false" {
			return raw, nil
		}
	case "i64", "i32":
		if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return raw, nil
		}
	case "string":
		if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
			return "std::string_view(" + strconv.Quote(raw[1:len(raw)-1]) + ")", nil
		}
	}
	return "", fmt.Errorf("%s is no literal of type %s", raw, t.f.Type)
}

// condition is one simple condition as a C++ boolean and the cause it gives
// when false.
func (c *recipeCpp) condition(cond string, sc *recipeScope) (string, string, error) {
	if alts := alternatives(cond); len(alts) > 1 {
		var conds []string
		var cause string
		for _, a := range alts {
			test, why, err := c.condition(a, sc)
			if err != nil {
				return "", "", err
			}
			conds, cause = append(conds, "("+test+")"), why
		}
		return strings.Join(conds, " || "), cause, nil
	}
	cond = strings.TrimSpace(cond)
	op, left, right := "", cond, ""
	for _, o := range []string{"==", "!="} {
		if l, r, ok := strings.Cut(cond, " "+o+" "); ok {
			op, left, right = o, strings.TrimSpace(l), strings.TrimSpace(r)
		}
	}
	negate := false
	if op == "" && strings.HasPrefix(left, "!") {
		negate, left = true, left[1:]
	}
	v, err := c.value(left, sc)
	if err != nil {
		return "", "", err
	}
	read := v.expr
	guards := v.guards
	if c.optional(v.t) {
		guards = append(guards, v.expr+".has_value()")
		read = "(*" + v.expr + ")"
	}
	if right == "null" {
		// null holds for an absent value, an absent parent included.
		if len(guards) == 0 {
			return "", "", fmt.Errorf("%s: %s is never absent", cond, left)
		}
		present := strings.Join(guards, " && ")
		if op == "!=" {
			return "(" + present + ")", fmt.Sprintf("std::string(%q)", strings.TrimPrefix(v.pointer, "$")+" is absent"), nil
		}
		return "!(" + present + ")", fmt.Sprintf("std::string(%q)", strings.TrimPrefix(v.pointer, "$")+" is present"), nil
	}
	var test string
	if op == "" {
		if v.t.f.Type != "bool" {
			return "", "", fmt.Errorf("%s: a condition without == or != reads a bool", cond)
		}
		test = read
		if negate {
			test = "!" + read
		}
	} else {
		lit, err := c.literal(v.t, right)
		if strings.HasPrefix(right, "$") {
			var r rval
			if r, err = c.value(right, sc); err == nil && (r.t.f.Type != v.t.f.Type || c.optional(r.t) || len(r.guards) > 0) {
				err = fmt.Errorf("%s is no value of type %s", right, v.t.f.Type)
			}
			lit = r.expr
		}
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", cond, err)
		}
		test = read + " " + op + " " + lit
	}
	cause := fmt.Sprintf("std::string(%q) + \" is \" + (%s ? detail::text(%s) : std::string(\"absent\"))", strings.TrimPrefix(v.pointer, "$"), guarded(guards, "true"), read)
	if v.parent != "" && v.parentT.src != nil {
		if st := v.parentT.src.def.Struct(v.parentT.f.Type); st != nil {
			for _, f := range st.Fields {
				if (f.Name == "reason" || f.Name == "cause") && f.Type == "string" && f.Omit != "absent" {
					reason := v.parent + "." + f.Ident("cpp")
					if c.optional(v.parentT) {
						reason = v.parent + "->" + f.Ident("cpp")
					}
					cause = fmt.Sprintf("detail::with_reason(%s, %s ? %s : std::string())", cause, guarded(v.guards, "true"), reason)
				}
			}
		}
	}
	return guarded(guards, test), cause, nil
}

func (c *recipeCpp) criteria(cs []recipeCriterion, sc *recipeScope, respVar string) (string, error) {
	if len(cs) == 0 {
		return "true", nil
	}
	var parts []string
	for _, k := range cs {
		cond, _, err := c.condition(k.Condition, sc)
		if err != nil {
			return "", err
		}
		if strings.Contains(k.Condition, "$response") {
			cond = respVar + "_ok && (" + cond + ")"
		}
		parts = append(parts, "("+cond+")")
	}
	return strings.Join(parts, " && "), nil
}

// checks writes the step's success criteria over one scope; the first false
// returns its cause.
func (c *recipeCpp) checks(b *strings.Builder, cs []recipeCriterion, sc *recipeScope, ind string, keep func(string) bool) error {
	for _, k := range cs {
		if !keep(k.Condition) {
			continue
		}
		cond, cause, err := c.condition(k.Condition, sc)
		if err != nil {
			return err
		}
		if k.Cause != "" {
			cause = fmt.Sprintf("std::string(%q)", k.Cause)
		}
		fmt.Fprintf(b, "%sif (!(%s)) return %s;\n", ind, cond, cause)
	}
	return nil
}

// args is a call's arguments in the method's order.
func (c *recipeCpp) args(where string, m Method, src *recipeSrc, params []recipeParam, sc *recipeScope, override map[string]string) ([]string, error) {
	byName := map[string]json.RawMessage{}
	for _, p := range params {
		if _, dup := byName[p.Name]; dup {
			return nil, fmt.Errorf("%s: parameter %s given twice", where, p.Name)
		}
		byName[p.Name] = p.Value
	}
	var out []string
	for _, a := range m.Args {
		raw, ok := byName[a.Name]
		if !ok {
			return nil, fmt.Errorf("%s: %s needs parameter %s", where, m.Name, a.Name)
		}
		delete(byName, a.Name)
		if o, ok := override[a.Name]; ok {
			out = append(out, o)
			continue
		}
		expr, err := c.param(raw, rtype{src: src, f: a}, sc)
		if err != nil {
			return nil, fmt.Errorf("%s: parameter %s: %w", where, a.Name, err)
		}
		out = append(out, expr)
	}
	for name := range byName {
		return nil, fmt.Errorf("%s: %s takes no parameter %s", where, m.Name, name)
	}
	return out, nil
}

// param is one parameter value as a C++ expression of the type want.
func (c *recipeCpp) param(raw json.RawMessage, want rtype, sc *recipeScope) (string, error) {
	wantT, err := c.cppT(want)
	if err != nil {
		return "", err
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(s, "$") {
		v, err := c.value(s, sc)
		if err != nil {
			return "", err
		}
		got, err := c.cppT(v.t)
		if err != nil {
			return "", err
		}
		if got != wantT {
			return "", fmt.Errorf("%s is %s; the argument is %s", s, got, wantT)
		}
		if len(v.guards) > 0 {
			return "", fmt.Errorf("%s reads through an absent field; name a present one", s)
		}
		return v.expr, nil
	}
	var lit any
	if err := json.Unmarshal(raw, &lit); err != nil {
		return "", err
	}
	switch x := lit.(type) {
	case string:
		if want.f.EnumType != nil {
			if wantT == "std::string" {
				return "std::string(" + strconv.Quote(x) + ")", nil
			}
			return "*parse_" + snakeName(want.f.EnumType.Name) + "(" + strconv.Quote(x) + ")", nil
		}
		if want.f.Type == "string" {
			return "std::string(" + strconv.Quote(x) + ")", nil
		}
	case float64:
		if want.f.Type == "i64" || want.f.Type == "i32" {
			return wantT + "(" + strconv.FormatInt(int64(x), 10) + ")", nil
		}
	case bool:
		if want.f.Type == "bool" {
			return strconv.FormatBool(x), nil
		}
	}
	return "", fmt.Errorf("literal %s does not fit %s", string(raw), wantT)
}

// client is a call on the generated client of an operation's service.
func (c *recipeCpp) client(op recipeOp) string {
	ns := namespaceFor(op.src.def.Namespaces, "cpp")
	c.includes[strings.ReplaceAll(ns, ".", "/")+"/rec.h"] = true
	c.clientNs[cppNs(ns)] = true
	return cppNs(ns) + "::" + op.svc.Name + "Client<Transport>(" + cppIdent(op.svc.Name) + ")"
}

// stepVarCpp is the C++ name of one step's output.
func stepVarCpp(step, out string) string { return snakeName(step) + "_" + snakeName(out) }

func (c *recipeCpp) workflow(w *recipeWorkflow) (string, error) {
	sc := &recipeScope{flow: w, inputs: map[string]rtype{}, steps: map[string]map[string]rval{}}
	var b strings.Builder
	name := goName(w.WorkflowID)
	var inputNames []string
	if w.Inputs != nil {
		for n := range w.Inputs.Properties {
			inputNames = append(inputNames, n)
		}
		sort.Strings(inputNames)
	}
	var inType strings.Builder
	for _, n := range inputNames {
		p := w.Inputs.Properties[n]
		t, err := c.g.schemaType(p, name+goName(n))
		if err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		ct, err := c.cppT(t)
		if err != nil {
			return "", err
		}
		sc.inputs[n] = t
		if p.Description != "" {
			fmt.Fprintf(&inType, "    // %s\n", p.Description)
		}
		fmt.Fprintf(&inType, "    %s %s%s;\n", ct, cppIdent(n), cppZero(ct))
	}
	fmt.Fprintf(&b, "// %sInput is what %s takes.\nstruct %sInput {\n%s};\n\n", name, name, name, inType.String())
	ops, err := c.g.services(w)
	if err != nil {
		return "", err
	}
	var params []string
	for _, op := range ops {
		params = append(params, "Transport& "+cppIdent(op.svc.Name))
	}
	if w.Steps[0].Wait != nil && w.Steps[0].Wait.Yield != "" {
		c.outTypes[w.WorkflowID] = map[string]rtype{}
		if err := c.stream(w, sc, &b); err != nil {
			return "", fmt.Errorf("step %s: %w", w.Steps[0].StepID, err)
		}
		return b.String(), nil
	}
	var steps, hoisted strings.Builder
	leaves, retry := false, false
	for i := range w.Steps {
		s := &w.Steps[i]
		text, outs, l, err := c.step(w, i, s, sc, &hoisted)
		if err != nil {
			return "", fmt.Errorf("step %s: %w", s.StepID, err)
		}
		leaves = leaves || l
		for _, a := range s.OnFailure {
			retry = retry || a.Type == "retry"
		}
		sc.steps[s.StepID] = outs
		steps.WriteString(text)
	}
	outNames := make([]string, 0, len(w.Outputs))
	for n := range w.Outputs {
		outNames = append(outNames, n)
	}
	sort.Strings(outNames)
	var outType, outSet strings.Builder
	final := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	c.outTypes[w.WorkflowID] = map[string]rtype{}
	for _, n := range outNames {
		v, err := c.value(w.Outputs[n], final)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		ct, err := c.cppT(v.t)
		if err != nil {
			return "", err
		}
		c.outTypes[w.WorkflowID][n] = v.t
		fmt.Fprintf(&outType, "    %s %s%s;\n", ct, cppIdent(n), cppZero(ct))
		if len(v.guards) > 0 {
			fmt.Fprintf(&outSet, "    if (%s) out.%s = %s;\n", strings.Join(v.guards, " && "), cppIdent(n), v.expr)
		} else {
			fmt.Fprintf(&outSet, "    out.%s = %s;\n", cppIdent(n), v.expr)
		}
	}
	fmt.Fprintf(&b, "// %sOutput is what %s returns.\nstruct %sOutput {\n%s};\n\n", name, snakeName(name), name, outType.String())
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	fmt.Fprintf(&b, "// %s: %s\ntemplate <class Transport>\n%sOutput %s(%s, const %sInput& in) {\n    %sOutput out;\n",
		snakeName(name), doc, name, snakeName(name), strings.Join(params, ", "), name, name)
	if leaves {
		b.WriteString("    detail::Leaves leaves;\n")
	}
	b.WriteString(hoisted.String())
	if retry {
		fmt.Fprintf(&b, "    int retries[%d] = {};\n", len(w.Steps))
	}
	fmt.Fprintf(&b, "    for (int pc = 0; pc < %d;) {\n        switch (pc) {\n", len(w.Steps))
	b.WriteString(steps.String())
	b.WriteString("        }\n    }\n")
	if strings.Contains(steps.String(), "goto steps_done;") {
		b.WriteString("steps_done:\n")
	}
	if leaves {
		b.WriteString("    leaves.finished = true;\n")
	}
	b.WriteString(outSet.String())
	b.WriteString("    return out;\n}\n\n")
	return b.String(), nil
}

// step writes one step's case of the workflow's switch.
func (c *recipeCpp) step(w *recipeWorkflow, i int, s *recipeStep, sc *recipeScope, hoisted *strings.Builder) (string, map[string]rval, bool, error) {
	if s.Submit != nil {
		return "", nil, false, fmt.Errorf("x-oa-submit is not generated for C++")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "        case %d: {\n", i)
	if s.Description != "" {
		fmt.Fprintf(&b, "            // %s\n", s.Description)
	}
	outs := map[string]rval{}
	respVar := snakeName(s.StepID) + "_response"
	inner := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	outNames := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		outNames = append(outNames, n)
	}
	sort.Strings(outNames)
	opName := s.OperationID
	var op recipeOp
	var respT rtype
	var err error
	if s.WorkflowID != "" {
		opName = "workflow " + s.WorkflowID
		if s.Paginate != nil || s.OnLeave != nil || s.Each != nil && (s.Each.CutEncoded != "" || s.Each.Cut != 0 || len(s.Outputs) != 0) {
			return "", nil, false, fmt.Errorf("a workflow step takes no x-oa-paginate or x-oa-on-leave, and its x-oa-each runs over a list and keeps no outputs")
		}
	} else {
		op, err = resolveRecipeOp(c.g.srcs, s.OperationID)
		if err != nil {
			return "", nil, false, err
		}
		respT = rtype{src: op.src, f: op.m.Result}
		ct, err := c.cppT(respT)
		if err != nil {
			return "", nil, false, err
		}
		fmt.Fprintf(hoisted, "    %s %s{};\n    bool %s_ok = false;\n", ct, respVar, respVar)
	}
	var body string
	switch {
	case s.WorkflowID != "":
		body, err = c.callFlow(s, inner, outNames, outs, hoisted)
	case s.Each != nil:
		body, err = c.each(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Paginate != nil:
		body, err = c.paginate(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Wait != nil:
		body, err = c.wait(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Copy != nil:
		body, err = c.copyRanges(s, op, respT, respVar, inner, outNames, outs, hoisted)
	default:
		body, err = c.single(s, op, respT, respVar, inner, outNames, outs, hoisted)
	}
	if err != nil {
		return "", nil, false, err
	}
	fmt.Fprintf(&b, "            std::string cause;\n            std::exception_ptr error;\n            try {\n                cause = %s();\n            } catch (...) {\n                error = std::current_exception();\n            }\n", body)
	b.WriteString("            if (cause.empty() && !error) {\n")
	leave := false
	if s.OnLeave != nil && s.OnLeave.Policy == "cancel" {
		leaveOp, err := resolveRecipeOp(c.g.srcs, s.OnLeave.OperationID)
		if err != nil {
			return "", nil, false, err
		}
		after := &recipeScope{flow: w, inputs: sc.inputs, steps: map[string]map[string]rval{}}
		for k, v := range sc.steps {
			after.steps[k] = v
		}
		after.steps[s.StepID] = outs
		args, err := c.args("x-oa-on-leave", leaveOp.m, leaveOp.src, s.OnLeave.Parameters, after, nil)
		if err != nil {
			return "", nil, false, err
		}
		var captures []string
		for k, v := range args {
			captures = append(captures, fmt.Sprintf("a%d = %s", k, v))
			args[k] = fmt.Sprintf("a%d", k)
		}
		svc := cppIdent(leaveOp.svc.Name)
		client := strings.TrimSuffix(c.client(leaveOp), "<Transport>("+svc+")")
		// The cancel's answer reaches nobody: the short call has already
		// returned its own result or error. It goes out without the
		// caller's cancellation, so a caller that stopped waiting still has
		// its work cancelled.
		fmt.Fprintf(&b, "                leaves.list.push_back([&%s, %s] { detail::unwaited(%s, [&](auto& late) { (void)%s<std::decay_t<decltype(late)>>(late).%s(%s); }); });\n",
			svc, strings.Join(captures, ", "), svc, client, cppMethod(leaveOp.m), strings.Join(args, ", "))
		leave = true
	}
	act := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	if s.WorkflowID == "" {
		act.response = &rval{expr: respVar, t: respT}
	}
	for _, a := range s.OnSuccess {
		cond, err := c.criteria(a.Criteria, act, respVar)
		if err != nil {
			return "", nil, false, err
		}
		if a.Type == "end" {
			fmt.Fprintf(&b, "                if (%s) goto steps_done;\n", cond)
		} else {
			fmt.Fprintf(&b, "                if (%s) {\n                    pc = %d;\n                    continue;\n                }\n", cond, stepIndex(w, a.StepID))
		}
	}
	b.WriteString("                ++pc;\n                continue;\n            }\n")
	fail := fmt.Sprintf("throw StepError(%q, %q, %q, cause, error);", w.WorkflowID, s.StepID, opName)
	for _, a := range s.OnFailure {
		cond, err := c.criteria(a.Criteria, act, respVar)
		if err != nil {
			return "", nil, false, err
		}
		switch a.Type {
		case "end":
			fmt.Fprintf(&b, "            if (%s) %s\n", cond, fail)
		case "goto":
			fmt.Fprintf(&b, "            if (%s) {\n                pc = %d;\n                continue;\n            }\n", cond, stepIndex(w, a.StepID))
		case "retry":
			fmt.Fprintf(&b, "            if ((%s) && retries[%d] < %d) {\n                ++retries[%d];\n                continue;\n            }\n", cond, i, a.RetryLimit, i)
		}
	}
	fmt.Fprintf(&b, "            %s\n        }\n", fail)
	return b.String(), outs, leave, nil
}

// setOutputs writes the step outputs over one scope into their hoisted
// variables.
func (c *recipeCpp) setOutputs(b *strings.Builder, s *recipeStep, names []string, sc *recipeScope, outs map[string]rval, hoisted *strings.Builder, ind string) error {
	for _, n := range names {
		v, err := c.value(s.Outputs[n], sc)
		if err != nil {
			return fmt.Errorf("output %s: %w", n, err)
		}
		ct, err := c.cppT(v.t)
		if err != nil {
			return err
		}
		name := stepVarCpp(s.StepID, n)
		fmt.Fprintf(hoisted, "    %s %s%s;\n", ct, name, cppZero(ct))
		if len(v.guards) > 0 {
			fmt.Fprintf(b, "%sif (%s) %s = %s;\n", ind, strings.Join(v.guards, " && "), name, v.expr)
		} else {
			fmt.Fprintf(b, "%s%s = %s;\n", ind, name, v.expr)
		}
		outs[n] = rval{expr: name, t: v.t}
	}
	return nil
}

// call writes one call of op into response and the step's hoisted response.
func (c *recipeCpp) call(b *strings.Builder, op recipeOp, args []string, respVar, ind string) {
	fmt.Fprintf(b, "%sauto response = %s.%s(%s);\n%s%s = response;\n%s%s_ok = true;\n", ind, c.client(op), cppMethod(op.m), strings.Join(args, ", "), ind, respVar, ind, respVar)
}

// single is the lambda of a step that runs its call once.
func (c *recipeCpp) single(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	var b strings.Builder
	b.WriteString("[&]() -> std::string {\n")
	ind := "                    "
	override := map[string]string{}
	sent, err := c.include(&b, s, op, sc, override, ind)
	if err != nil {
		return "", err
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, sc, override)
	if err != nil {
		return "", err
	}
	c.call(&b, op, args, respVar, ind)
	sc.response = &rval{expr: "response", t: respT}
	if err := c.checks(&b, s.SuccessCriteria, sc, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	if s.Include != nil {
		kept, err := c.value(s.Include.Kept, sc)
		if err != nil {
			return "", fmt.Errorf("x-oa-include kept: %w", err)
		}
		if kt, _ := c.cppT(kept.t); kt != "std::vector<std::string>" {
			return "", fmt.Errorf("x-oa-include kept %s is no list of strings", s.Include.Kept)
		}
		present := "true"
		if len(kept.guards) > 0 {
			present = strings.Join(kept.guards, " && ")
		}
		fmt.Fprintf(&b, "%sif (%s) {\n%s    for (const auto& v : %s) {\n%s        if (!detail::contains(%s, v)) return std::string(%q) + \": \" + v;\n%s    }\n%s}\n",
			ind, present, ind, sent, ind, kept.expr, s.Include.Cause, ind, ind)
	}
	if err := c.setOutputs(&b, s, names, sc, outs, hoisted, ind); err != nil {
		return "", err
	}
	b.WriteString(ind + "return {};\n                }")
	return b.String(), nil
}

// include writes the copy of an x-oa-include parameter with the values
// added, sets override to it, and returns the C++ expression of the list sent.
func (c *recipeCpp) include(b *strings.Builder, s *recipeStep, op recipeOp, sc *recipeScope, override map[string]string, ind string) (string, error) {
	in := s.Include
	if in == nil {
		return "", nil
	}
	param, pointer, _ := strings.Cut(in.Into, "#")
	var raw json.RawMessage
	for _, p := range s.Parameters {
		if p.Name == param {
			raw = p.Value
		}
	}
	var arg *Field
	for i := range op.m.Args {
		if op.m.Args[i].Name == param {
			arg = &op.m.Args[i]
		}
	}
	if raw == nil || arg == nil {
		return "", fmt.Errorf("x-oa-include into %s names no parameter of %s", in.Into, op.m.Name)
	}
	want := rtype{src: op.src, f: *arg}
	base, err := c.param(raw, want, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	member, err := c.walk(rval{expr: "included", t: want}, pointer)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	values, err := c.value(in.Values, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include values: %w", err)
	}
	mt, _ := c.cppT(member.t)
	vt, _ := c.cppT(values.t)
	if len(member.guards) > 0 || len(values.guards) > 0 || mt != "std::vector<std::string>" || vt != "std::vector<std::string>" {
		return "", fmt.Errorf("x-oa-include adds a present list of strings to a present list of strings")
	}
	fmt.Fprintf(b, "%sauto included = %s;\n%sfor (const auto& v : %s) {\n%s    if (!detail::contains(%s, v)) %s.push_back(v);\n%s}\n", ind, base, ind, values.expr, ind, member.expr, member.expr, ind)
	override[param] = "included"
	return member.expr, nil
}

// stream is a workflow whose one step yields (x-oa-wait yield): a class
// whose next() gives each value in turn, with begin() and end() for a range
// for, and the function that makes one.
func (c *recipeCpp) stream(w *recipeWorkflow, sc *recipeScope, b *strings.Builder) error {
	s := &w.Steps[0]
	op, err := resolveRecipeOp(c.g.srcs, s.OperationID)
	if err != nil {
		return err
	}
	respT := rtype{src: op.src, f: op.m.Result}
	wt := s.Wait
	var cursorArg *Field
	for i := range op.m.Args {
		if op.m.Args[i].Name == wt.Follow {
			cursorArg = &op.m.Args[i]
		}
	}
	if cursorArg == nil {
		return fmt.Errorf("x-oa-wait follow %s is no argument of %s", wt.Follow, op.m.Name)
	}
	var start json.RawMessage
	for _, prm := range s.Parameters {
		if prm.Name == wt.Follow {
			start = prm.Value
		}
	}
	cursorT := rtype{src: op.src, f: *cursorArg}
	cursorCpp, err := c.cppT(cursorT)
	if err != nil {
		return err
	}
	startExpr, err := c.param(start, cursorT, sc)
	if err != nil {
		return fmt.Errorf("follow start: %w", err)
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{wt.Follow: "cursor"})
	if err != nil {
		return err
	}
	page := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	next, err := c.value(wt.Next, page)
	if err != nil {
		return err
	}
	if nt, _ := c.cppT(next.t); nt != cursorCpp || len(next.guards) > 0 {
		return fmt.Errorf("x-oa-wait next %s is not a present %s", wt.Next, cursorCpp)
	}
	value, err := c.value(wt.Yield, page)
	if err != nil {
		return fmt.Errorf("x-oa-wait yield: %w", err)
	}
	valueCpp, err := c.cppT(value.t)
	if err != nil {
		return err
	}
	present, read := value.guards, value.expr
	if c.optional(value.t) {
		valueCpp = strings.TrimSuffix(strings.TrimPrefix(valueCpp, "std::optional<"), ">")
		present = append(present, value.expr+".has_value()")
		read = "*" + value.expr
	}
	presentText := "true"
	if len(present) > 0 {
		presentText = strings.Join(present, " && ")
	}
	var until []string
	for _, k := range waitUntil(wt.Until) {
		cond, _, err := c.condition(k, page)
		if err != nil {
			return err
		}
		until = append(until, "("+cond+")")
	}
	var checks strings.Builder
	if err := c.checks(&checks, s.SuccessCriteria, page, "                ", func(string) bool { return true }); err != nil {
		return err
	}
	respCpp, err := c.cppT(respT)
	if err != nil {
		return err
	}
	restart := ""
	if wt.Restart != "" {
		cond, _, err := c.condition(wt.Restart, page)
		if err != nil {
			return fmt.Errorf("x-oa-wait restart: %w", err)
		}
		restart = fmt.Sprintf("            if (%s) {\n                cursor = %s;\n                continue;\n            }\n", cond, startExpr)
	}
	name := goName(w.WorkflowID)
	svc := cppIdent(op.svc.Name)
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	fail := fmt.Sprintf("StepError(%q, %q, %q", w.WorkflowID, s.StepID, s.OperationID)
	fmt.Fprintf(b, "// %sStream is what %s returns. next() gives the next value, or nothing\n// after the last, and throws StepError when a step fails.\ntemplate <class Transport>\nclass %sStream {\n    Transport& %s;\n    %sInput in;\n    %s cursor;\n    bool done = false;\n\npublic:\n", name, snakeName(name), name, svc, name, cursorCpp)
	fmt.Fprintf(b, "    %sStream(Transport& transport, %sInput input) : %s(transport), in(std::move(input)), cursor(%s) {}\n\n", name, name, svc, startExpr)
	fmt.Fprintf(b, "    std::optional<%s> next() {\n        while (!done) {\n            std::optional<%s> got;\n            try {\n                got.emplace(%s.%s(%s));\n            } catch (...) {\n                done = true;\n                throw %s, \"\", std::current_exception());\n            }\n            const %s& response = *got;\n", valueCpp, respCpp, c.client(op), cppMethod(op.m), strings.Join(args, ", "), fail, respCpp)
	b.WriteString(restart)
	fmt.Fprintf(b, "            const std::string cause = [&]() -> std::string {\n%s                return {};\n            }();\n            if (!cause.empty()) {\n                done = true;\n                throw %s, cause, nullptr);\n            }\n", checks.String(), fail)
	fmt.Fprintf(b, "            if (%s) done = true;\n            else cursor = %s;\n            if (%s) return %s;\n        }\n        return std::nullopt;\n    }\n\n", strings.Join(until, " || "), next.expr, presentText, read)
	fmt.Fprintf(b, "    struct End {};\n    struct Iterator {\n        %sStream* stream;\n        std::optional<%s> value;\n        Iterator& operator++() {\n            value = stream->next();\n            return *this;\n        }\n        const %s& operator*() const { return *value; }\n        bool operator!=(End) const { return value.has_value(); }\n    };\n    Iterator begin() {\n        Iterator it{this, std::nullopt};\n        ++it;\n        return it;\n    }\n    End end() { return {}; }\n};\n\n", name, valueCpp, valueCpp)
	fmt.Fprintf(b, "// %s: %s\ntemplate <class Transport>\n%sStream<Transport> %s(Transport& %s, const %sInput& in) {\n    return %sStream<Transport>(%s, in);\n}\n\n", snakeName(name), doc, name, snakeName(name), svc, name, name, svc)
	return nil
}

// paginate is the lambda of an x-oa-paginate step.
func (c *recipeCpp) paginate(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	p := s.Paginate
	var cursorArg *Field
	for i := range op.m.Args {
		if op.m.Args[i].Name == p.InputToken {
			cursorArg = &op.m.Args[i]
		}
	}
	if cursorArg == nil {
		return "", fmt.Errorf("x-oa-paginate inputToken %s is no argument of %s", p.InputToken, op.m.Name)
	}
	cursorT := rtype{src: op.src, f: *cursorArg}
	cursorCpp, err := c.cppT(cursorT)
	if err != nil {
		return "", err
	}
	var start json.RawMessage
	for _, prm := range s.Parameters {
		if prm.Name == p.InputToken {
			start = prm.Value
		}
	}
	startExpr, err := c.param(start, cursorT, sc)
	if err != nil {
		return "", fmt.Errorf("inputToken start: %w", err)
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{p.InputToken: "cursor"})
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	items, err := c.value(p.Items, page)
	if err != nil {
		return "", err
	}
	elem, ok := element(items.t)
	if !ok || len(items.guards) > 0 {
		return "", fmt.Errorf("x-oa-paginate items %s is not a present list", p.Items)
	}
	next, err := c.value(p.OutputToken, page)
	if err != nil {
		return "", err
	}
	if nt, _ := c.cppT(next.t); nt != cursorCpp || len(next.guards) > 0 {
		return "", fmt.Errorf("x-oa-paginate outputToken %s is not a present %s", p.OutputToken, cursorCpp)
	}
	elemCpp, err := c.cppT(elem)
	if err != nil {
		return "", err
	}
	itemScope := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: page.response, item: &rval{expr: "item", t: elem}}
	var b strings.Builder
	ind := "                        "
	fmt.Fprintf(&b, "[&]() -> std::string {\n                    %s cursor = %s;\n                    for (;;) {\n", cursorCpp, startExpr)
	c.call(&b, op, args, respVar, ind)
	pageOnly := func(k string) bool { return !strings.Contains(k, "$x-oa-item") }
	if err := c.checks(&b, s.SuccessCriteria, page, ind, pageOnly); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sfor (const %s& item : %s) {\n", ind, elemCpp, items.expr)
	if p.Collect != nil {
		cv, err := c.value(p.Collect.Value, itemScope)
		if err != nil {
			return "", err
		}
		ct := rtype{list: &cv.t}
		cct, err := c.cppT(ct)
		if err != nil {
			return "", err
		}
		cname := snakeName(s.StepID) + "_collected"
		fmt.Fprintf(hoisted, "    %s %s;\n", cct, cname)
		guards := cv.guards
		if p.Collect.Where != "" {
			where, _, err := c.condition(p.Collect.Where, itemScope)
			if err != nil {
				return "", err
			}
			guards = append([]string{where}, guards...)
		}
		if len(guards) > 0 {
			fmt.Fprintf(&b, "%s    if (%s) %s.push_back(%s);\n", ind, strings.Join(guards, " && "), cname, cv.expr)
		} else {
			fmt.Fprintf(&b, "%s    %s.push_back(%s);\n", ind, cname, cv.expr)
		}
		itemScope.collected = &rval{expr: cname, t: ct}
	}
	until, _, err := c.condition(p.Until, itemScope)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s    if (%s) {\n", ind, until)
	if err := c.checks(&b, s.SuccessCriteria, itemScope, ind+"        ", func(k string) bool { return !pageOnly(k) }); err != nil {
		return "", err
	}
	if err := c.setOutputs(&b, s, names, itemScope, outs, hoisted, ind+"        "); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s        return {};\n%s    }\n%s}\n", ind, ind, ind)
	if p.AtEnd != "" {
		end, _, err := c.condition(p.AtEnd, page)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%sif (%s) return %s;\n", ind, end, strconv.Quote("the pages ended before "+p.Until))
	}
	fmt.Fprintf(&b, "%scursor = %s;\n                    }\n                }", ind, next.expr)
	return b.String(), nil
}

// wait is the lambda of an x-oa-wait step.
func (c *recipeCpp) wait(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	w := s.Wait
	var cursorArg *Field
	for i := range op.m.Args {
		if op.m.Args[i].Name == w.Follow {
			cursorArg = &op.m.Args[i]
		}
	}
	if cursorArg == nil {
		return "", fmt.Errorf("x-oa-wait follow %s is no argument of %s", w.Follow, op.m.Name)
	}
	cursorT := rtype{src: op.src, f: *cursorArg}
	cursorCpp, err := c.cppT(cursorT)
	if err != nil {
		return "", err
	}
	var start json.RawMessage
	for _, prm := range s.Parameters {
		if prm.Name == w.Follow {
			start = prm.Value
		}
	}
	startExpr, err := c.param(start, cursorT, sc)
	if err != nil {
		return "", fmt.Errorf("follow start: %w", err)
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{w.Follow: "cursor"})
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	next, err := c.value(w.Next, page)
	if err != nil {
		return "", err
	}
	if nt, _ := c.cppT(next.t); nt != cursorCpp || len(next.guards) > 0 {
		return "", fmt.Errorf("x-oa-wait next %s is not a present %s", w.Next, cursorCpp)
	}
	var any []string
	for _, k := range waitUntil(w.Until) {
		cond, _, err := c.condition(k, page)
		if err != nil {
			return "", err
		}
		any = append(any, "("+cond+")")
	}
	var b strings.Builder
	ind := "                        "
	fmt.Fprintf(&b, "[&]() -> std::string {\n                    %s cursor = %s;\n                    for (;;) {\n", cursorCpp, startExpr)
	c.call(&b, op, args, respVar, ind)
	if err := c.checks(&b, s.SuccessCriteria, page, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sif (%s) {\n", ind, strings.Join(any, " || "))
	if err := c.setOutputs(&b, s, names, page, outs, hoisted, ind+"    "); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s    return {};\n%s}\n%scursor = %s;\n                    }\n                }", ind, ind, ind, next.expr)
	return b.String(), nil
}

// copyRanges is the lambda of an x-oa-copy step. The reads after the first
// run on their own threads, at most parallel at once, and call the transport
// from those threads.
func (c *recipeCpp) copyRanges(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	k := s.Copy
	sink, err := c.value(k.To, sc)
	if err != nil {
		return "", err
	}
	if st, _ := c.cppT(sink.t); st != "Writer" {
		return "", fmt.Errorf("x-oa-copy to %s is no sink input", k.To)
	}
	var stride string
	for _, prm := range s.Parameters {
		if prm.Name == k.Length {
			if stride, err = c.param(prm.Value, builtin("i64"), sc); err != nil {
				return "", fmt.Errorf("x-oa-copy length: %w", err)
			}
		}
	}
	if stride == "" {
		return "", fmt.Errorf("x-oa-copy length %s is no parameter of the step", k.Length)
	}
	parallel := "1"
	if k.Parallel != "" {
		pv, err := c.value(k.Parallel, sc)
		if err != nil {
			return "", err
		}
		parallel = pv.expr
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{k.Offset: "offset"})
	if err != nil {
		return "", err
	}
	respCpp, err := c.cppT(respT)
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	var guards []string
	read := func(e string) (rval, error) {
		v, err := c.value(e, page)
		for _, g := range v.guards {
			if !slicesContains(guards, g) {
				guards = append(guards, g)
			}
		}
		return v, err
	}
	data, err := read(k.Data)
	if err != nil {
		return "", err
	}
	total, err := read(k.Total)
	if err != nil {
		return "", err
	}
	eof, err := read(k.EOF)
	if err != nil {
		return "", err
	}
	pinT, pinExpr := "bool", "true"
	if k.Pin != "" {
		pin, err := read(k.Pin)
		if err != nil {
			return "", err
		}
		if pinT, err = c.cppT(pin.t); err != nil {
			return "", err
		}
		pinExpr = pin.expr
	}
	c.includes["future"] = true
	c.includes["deque"] = true
	c.includes["algorithm"] = true
	var b strings.Builder
	ind := "                    "
	b.WriteString("[&]() -> std::string {\n")
	fmt.Fprintf(&b, "%sconst Writer& sink = %s;\n%sif (!sink) return \"no writer receives the bytes\";\n", ind, sink.expr, ind)
	fmt.Fprintf(&b, "%sconst std::int64_t stride = %s;\n%sconst std::size_t window = static_cast<std::size_t>(std::max<std::int64_t>(1, %s));\n", ind, stride, ind, parallel)
	fmt.Fprintf(&b, "%s%s pinned{};\n%sstd::int64_t total = 0;\n%sstd::int64_t written = 0;\n%sbool first = true;\n", ind, pinT, ind, ind, ind)
	fmt.Fprintf(&b, "%sauto read = [&](std::int64_t offset) { return %s.%s(%s); };\n", ind, c.client(op), cppMethod(op.m), strings.Join(args, ", "))
	fmt.Fprintf(&b, "%s// accept checks one range against the first and writes it; eof\n%s// tells whether it was the last.\n", ind, ind)
	fmt.Fprintf(&b, "%sbool eof = false;\n%sauto accept = [&](const %s& response) -> std::string {\n", ind, ind, respCpp)
	in2 := ind + "    "
	fmt.Fprintf(&b, "%s%s = response;\n%s%s_ok = true;\n", in2, respVar, in2, respVar)
	if err := c.checks(&b, s.SuccessCriteria, page, in2, func(string) bool { return true }); err != nil {
		return "", err
	}
	if len(guards) > 0 {
		fmt.Fprintf(&b, "%sif (!(%s)) return \"the range carries no data\";\n", in2, strings.Join(guards, " && "))
	}
	fmt.Fprintf(&b, "%sif (first) {\n%s    pinned = %s;\n%s    total = %s;\n%s    first = false;\n%s} else if (!(pinned == %s) || total != %s) {\n%s    return \"the result changed during the copy\";\n%s}\n",
		in2, in2, pinExpr, in2, total.expr, in2, in2, pinExpr, total.expr, in2, in2)
	fmt.Fprintf(&b, "%sconst auto& data = %s;\n%sif (!data.empty()) {\n%s    sink(data.data(), data.size());\n%s    written += static_cast<std::int64_t>(data.size());\n%s}\n%seof = %s;\n%sreturn {};\n%s};\n",
		in2, data.expr, in2, in2, in2, in2, in2, eof.expr, in2, ind)
	fmt.Fprintf(&b, `%sif (auto failed = accept(read(0)); !failed.empty()) return failed;
%sstruct Flight {
%s    std::int64_t offset;
%s    std::future<%s> reply;
%s};
%sstd::deque<Flight> flight;
%sstd::int64_t next = written;
%swhile (!eof) {
%s    while (flight.size() < window && next < total) {
%s        flight.push_back({next, std::async(std::launch::async, read, next)});
%s        next += stride;
%s    }
%s    if (flight.empty()) return "the result ended before its total";
%s    Flight f = std::move(flight.front());
%s    flight.pop_front();
%s    if (f.offset != written) return "a range came out of order";
%s    if (auto failed = accept(f.reply.get()); !failed.empty()) return failed;
%s    if (!eof && written != f.offset + stride) {
%s        // A short range moves every later offset.
%s        flight.clear();
%s        next = written;
%s    }
%s}
`, ind, ind, ind, ind, respCpp, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind)
	sc.written = &rval{expr: "written", t: builtin("i64")}
	if err := c.setOutputs(&b, s, names, sc, outs, hoisted, ind); err != nil {
		return "", err
	}
	sc.written = nil
	b.WriteString(ind + "return {};\n                }")
	return b.String(), nil
}

// each is the lambda of an x-oa-each step over a list or a binary input.
func (c *recipeCpp) each(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	e := s.Each
	if e.Parallel != "" {
		return "", fmt.Errorf("x-oa-each parallel runs a workflow step")
	}
	if e.CutEncoded == "call" {
		return c.eachCall(s, op, respT, respVar, sc, names, outs, hoisted)
	}
	items, err := c.value(e.Items, sc)
	if err != nil {
		return "", err
	}
	if items, err = c.among(e, items, sc); err != nil {
		return "", err
	}
	if len(items.guards) > 0 {
		return "", fmt.Errorf("x-oa-each items %s reads through an absent field", e.Items)
	}
	var b strings.Builder
	ind := "                        "
	run := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, offset: &rval{expr: "offset", t: builtin("i64")}}
	b.WriteString("[&]() -> std::string {\n                    std::int64_t offset = 0;\n")
	if e.Cut > 0 {
		if items.t.list != nil || items.t.src != nil || items.t.f.Type != "stream" {
			return "", fmt.Errorf("x-oa-each cut reads a binary input; %s is not one", e.Items)
		}
		run.item = &rval{expr: "item", t: builtin("binary")}
		fmt.Fprintf(&b, "                    std::vector<std::uint8_t> item;\n                    for (;;) {\n%sconst std::size_t n = detail::fill(%s, item, %d);\n%sif (n == 0) break;\n", ind, items.expr, e.Cut, ind)
	} else {
		elem, ok := element(items.t)
		if !ok {
			return "", fmt.Errorf("x-oa-each items %s is not a list", e.Items)
		}
		et, err := c.cppT(elem)
		if err != nil {
			return "", err
		}
		run.item = &rval{expr: "item", t: elem}
		fmt.Fprintf(&b, "                    for (const %s& item : %s) {\n", et, items.expr)
	}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, run, nil)
	if err != nil {
		return "", err
	}
	c.call(&b, op, args, respVar, ind)
	run.response = &rval{expr: "response", t: respT}
	if err := c.checks(&b, s.SuccessCriteria, run, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	if e.Cut > 0 {
		fmt.Fprintf(&b, "%soffset += static_cast<std::int64_t>(n);\n%sif (n < %d) break;\n", ind, ind, e.Cut)
	} else {
		fmt.Fprintf(&b, "%s++offset;\n", ind)
	}
	b.WriteString("                    }\n")
	last := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: respVar, t: respT}}
	if err := c.setOutputs(&b, s, names, last, outs, hoisted, "                    "); err != nil {
		return "", err
	}
	b.WriteString("                    return {};\n                }")
	return b.String(), nil
}

// callFlow is the lambda of a step that calls another workflow with the
// step's parameters as its inputs; over a list it calls it once per item,
// one after another.
func (c *recipeCpp) callFlow(s *recipeStep, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	callee, owner, src, err := c.g.callee(s.WorkflowID)
	if err != nil {
		return "", err
	}
	outTypes := c.outTypes[callee.WorkflowID]
	qual := goName(callee.WorkflowID)
	fn := snakeName(qual)
	if src == "" {
		if err := c.ensure(s.WorkflowID); err != nil {
			return "", err
		}
		outTypes = c.outTypes[callee.WorkflowID]
	} else {
		outTypes = owner.outTypes[callee.WorkflowID]
		sub := c.subNs[src]
		qual = cppNs(sub) + "::" + qual
		fn = cppNs(sub) + "::" + fn
		c.includes[strings.ReplaceAll(sub, ".", "/")+"/"+c.subStem(src)+"_recipes.h"] = true
	}
	ops, err := owner.services(callee)
	if err != nil {
		return "", err
	}
	var transports []string
	for _, op := range ops {
		transports = append(transports, cppIdent(op.svc.Name))
	}
	ind := "                    "
	scope := sc
	var b strings.Builder
	b.WriteString("[&]() -> std::string {\n")
	if s.Each != nil {
		items, err := c.value(s.Each.Items, sc)
		if err != nil {
			return "", err
		}
		if items, err = c.among(s.Each, items, sc); err != nil {
			return "", err
		}
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each items %s is not a present list", s.Each.Items)
		}
		switch p := s.Each.Parallel; {
		case p == "":
		case strings.HasPrefix(p, "$"):
			v, err := c.value(p, sc)
			if err != nil || v.t.f.Type != "i64" || len(v.guards) > 0 {
				return "", fmt.Errorf("x-oa-each parallel %s is no integer input", p)
			}
		default:
			if n, err := strconv.Atoi(p); err != nil || n < 1 {
				return "", fmt.Errorf("x-oa-each parallel %q is a positive integer or an integer input", p)
			}
		}
		et, err := c.cppT(elem)
		if err != nil {
			return "", err
		}
		scope = &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, item: &rval{expr: "item", t: elem}, offset: &rval{expr: "offset", t: builtin("i64")}}
		fmt.Fprintf(&b, "%sconst auto all = %s;\n%sstd::int64_t offset = 0;\n%sfor (const %s& item : all) {\n", ind, items.expr, ind, ind, et)
		ind += "    "
	}
	var fields []string
	seen := map[string]bool{}
	for _, p := range s.Parameters {
		var prop *recipeSchema
		if callee.Inputs != nil {
			prop = callee.Inputs.Properties[p.Name]
		}
		if prop == nil || seen[p.Name] {
			return "", fmt.Errorf("workflow %s has no input %s, or it is given twice", callee.WorkflowID, p.Name)
		}
		seen[p.Name] = true
		t, err := c.g.schemaType(prop, goName(callee.WorkflowID)+goName(p.Name))
		if err != nil {
			return "", err
		}
		expr, err := c.param(p.Value, t, scope)
		if err != nil {
			return "", fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		fields = append(fields, "input."+cppIdent(p.Name)+" = "+expr+";")
	}
	sort.Strings(fields)
	fmt.Fprintf(&b, "%s%sInput input;\n", ind, qual)
	for _, f := range fields {
		fmt.Fprintf(&b, "%s%s\n", ind, f)
	}
	args := append(append([]string{}, transports...), "input")
	fmt.Fprintf(&b, "%sauto result = %s(%s);\n%s(void)result;\n", ind, fn, strings.Join(args, ", "), ind)
	scope.outputs = map[string]rval{}
	for n, t := range outTypes {
		scope.outputs[n] = rval{expr: "result." + cppIdent(n), t: t}
	}
	if err := c.checks(&b, s.SuccessCriteria, scope, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	if s.Each != nil {
		fmt.Fprintf(&b, "%s++offset;\n                    }\n                    return {};\n                }", ind)
		return b.String(), nil
	}
	if err := c.setOutputs(&b, s, names, scope, outs, hoisted, ind); err != nil {
		return "", err
	}
	b.WriteString(ind + "return {};\n                }")
	return b.String(), nil
}

// subStem is the file stem of a source that is another recipes file.
func (c *recipeCpp) subStem(src string) string {
	for _, s := range c.g.doc.SourceDescriptions {
		if s.Name == src {
			base := s.URL[strings.LastIndex(s.URL, "/")+1:]
			return strings.TrimSuffix(base, ".recipes.json")
		}
	}
	return src
}

// among keeps the items whose member named by e.Among holds a value of the
// list expression it names; with no among it returns items.
func (c *recipeCpp) among(e *recipeEach, items rval, sc *recipeScope) (rval, error) {
	for member, listExpr := range e.Among {
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return rval{}, fmt.Errorf("x-oa-each among: items %s is not a present list", e.Items)
		}
		m, err := c.walk(rval{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return rval{}, fmt.Errorf("x-oa-each among: %w", err)
		}
		values, err := c.value(listExpr, sc)
		if err != nil {
			return rval{}, err
		}
		vt, ok := element(values.t)
		if !ok || len(values.guards) > 0 {
			return rval{}, fmt.Errorf("x-oa-each among: %s is not a present list", listExpr)
		}
		mt, err := c.cppT(m.t)
		if err != nil {
			return rval{}, err
		}
		if vc, err := c.cppT(vt); err != nil || vc != mt {
			return rval{}, fmt.Errorf("x-oa-each among: %s holds no values of member %s", listExpr, member)
		}
		lt, err := c.cppT(items.t)
		if err != nil {
			return rval{}, err
		}
		et, err := c.cppT(elem)
		if err != nil {
			return rval{}, err
		}
		expr := fmt.Sprintf("[&] { const std::set<%s> keep(%s.begin(), %s.end()); %s out; for (const %s& x : %s) if (keep.count(%s)) out.push_back(x); return out; }()",
			mt, values.expr, values.expr, lt, et, items.expr, m.expr)
		return rval{expr: expr, t: items.t, pointer: items.pointer}, nil
	}
	return items, nil
}

// eachCall is the lambda of an x-oa-each step with cutEncoded call, as the
// Go backend's eachCall walks it.
func (c *recipeCpp) eachCall(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	e := s.Each
	param, field, bound := "", "", ""
	for _, p := range s.Parameters {
		var v string
		if json.Unmarshal(p.Value, &v) != nil || !strings.HasPrefix(v, "$") {
			continue
		}
		if v == "$x-oa-item" {
			bound = p.Name
			continue
		}
		if rest, ok := strings.CutPrefix(e.Items, v); ok && len(rest) > 1 && (rest[0] == '.' || rest[0] == '#') {
			param, field = p.Name, strings.TrimPrefix(rest[1:], "/")
		}
	}
	var b strings.Builder
	ind := "                    "
	in := ind + "    "
	var itemsT rtype
	var override map[string]string
	setRun := ""
	limit := func(f Field) string {
		if n := listLimit(f); n > 0 {
			return "run.size() <= " + strconv.Itoa(n)
		}
		return "true"
	}
	if bound != "" {
		var arg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == bound {
				arg = &op.m.Args[i]
			}
		}
		if arg == nil {
			return "", fmt.Errorf("x-oa-each cutEncoded call: %s is no argument of %s", bound, op.m.Name)
		}
		items, err := c.value(e.Items, sc)
		if err != nil {
			return "", err
		}
		if items, err = c.among(e, items, sc); err != nil {
			return "", err
		}
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is not a present list", e.Items)
		}
		if elem.f.Type != "string" && elem.f.Type != "binary" || elem.list != nil || elem.obj != nil {
			return "", fmt.Errorf("x-oa-each cutEncoded call: a run bound to $x-oa-item is a list of strings or binaries")
		}
		itemCpp, err := c.cppT(items.t)
		if err != nil {
			return "", err
		}
		argCpp, err := c.cppT(rtype{src: op.src, f: *arg})
		if err != nil {
			return "", err
		}
		if argCpp != itemCpp {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is %s; %s is %s", e.Items, itemCpp, bound, argCpp)
		}
		itemsT = items.t
		fmt.Fprintf(&b, "[&]() -> std::string {\n%sconst %s all = %s;\n", ind, itemCpp, items.expr)
		fmt.Fprintf(&b, "%sconst auto fits = [&](const %s& run) { return %s && detail::list_bytes(run) <= detail::kFrameBytes; };\n", ind, itemCpp, limit(*arg))
		override = map[string]string{bound: "item"}
	} else {
		if param == "" || strings.ContainsAny(field, "./#[") || len(e.Among) > 0 {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s must be one field of a record parameter of the step, or a parameter takes $x-oa-item", e.Items)
		}
		var arg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == param {
				arg = &op.m.Args[i]
			}
		}
		if arg == nil {
			return "", fmt.Errorf("x-oa-each cutEncoded call: %s is no argument of %s", param, op.m.Name)
		}
		argT := rtype{src: op.src, f: *arg}
		argCpp, err := c.cppT(argT)
		if err != nil {
			return "", err
		}
		if op.src.def.Struct(arg.Type) == nil || strings.HasPrefix(argCpp, "std::optional<") {
			return "", fmt.Errorf("x-oa-each cutEncoded call: %s is not a record value", param)
		}
		var raw json.RawMessage
		for _, p := range s.Parameters {
			if p.Name == param {
				raw = p.Value
			}
		}
		whole, err := c.param(raw, argT, sc)
		if err != nil {
			return "", err
		}
		items, err := c.walk(rval{expr: "whole", t: argT}, "/"+field)
		if err != nil {
			return "", err
		}
		if _, ok := element(items.t); !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is not a present list", e.Items)
		}
		itemCpp, err := c.cppT(items.t)
		if err != nil {
			return "", err
		}
		itemsT = items.t
		ns := cppNs(namespaceFor(op.src.def.Namespaces, "cpp"))
		f := items.t.f.Ident("cpp")
		fmt.Fprintf(&b, "[&]() -> std::string {\n%sconst %s& whole = %s;\n%sconst %s& all = whole.%s;\n%s%s shell = whole;\n%sshell.%s.clear();\n",
			ind, argCpp, whole, ind, itemCpp, f, ind, argCpp, ind, f)
		fmt.Fprintf(&b, "%sconst auto fits = [&](const %s& run) {\n%s    if (!(%s)) return false;\n%s    %s probe = shell;\n%s    probe.%s = run;\n%s    try {\n%s        return %s::detail::encode_%s_at(probe, 0).size() <= detail::kFrameBytes;\n%s    } catch (const %s::Refusal&) {\n%s        return false;\n%s    }\n%s};\n",
			ind, itemCpp, ind, limit(items.t.f), ind, argCpp, ind, f, ind, ind, ns, cppFn(arg.Type), ind, ns, ind, ind, ind)
		override = map[string]string{param: "request"}
		setRun = fmt.Sprintf("%s%s request = shell;\n%srequest.%s = item;\n", in, argCpp, in, f)
	}
	itemsCpp, err := c.cppT(itemsT)
	if err != nil {
		return "", err
	}
	run := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, offset: &rval{expr: "offset", t: builtin("i64")}, item: &rval{expr: "item", t: itemsT}}
	args, err := c.args(s.StepID, op.m, op.src, s.Parameters, run, override)
	if err != nil {
		return "", err
	}
	type acc struct{ name, kind, elemCpp string }
	var accs []acc
	for _, n := range names {
		probe := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}, item: run.item, offset: run.offset}
		v, err := c.value(s.Outputs[n], probe)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		ct, err := c.cppT(v.t)
		if err != nil {
			return "", err
		}
		name := stepVarCpp(s.StepID, n)
		kind, t := "first", v.t
		switch {
		case slices.Contains(e.PerRun, n):
			kind, t = "each", rtype{list: &v.t}
		case func() bool { _, l := element(v.t); return l && !strings.HasPrefix(ct, "std::optional<") }():
			kind = "join"
		case ct == "std::int64_t" || ct == "std::int32_t":
			kind = "sum"
		}
		tc, err := c.cppT(t)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hoisted, "    %s %s%s;\n", tc, name, cppZero(tc))
		fmt.Fprintf(&b, "%s%s = %s{};\n", ind, name, tc)
		accs = append(accs, acc{name, kind, ct})
		outs[n] = rval{expr: name, t: t}
	}
	fmt.Fprintf(&b, "%sstd::int64_t offset = 0;\n%sfor (std::size_t start = 0; start < all.size();) {\n", ind, ind)
	fmt.Fprintf(&b, "%sstd::size_t end = start + 1;\n%swhile (end < all.size() && fits(%s(all.begin() + static_cast<std::ptrdiff_t>(start), all.begin() + static_cast<std::ptrdiff_t>(end + 1)))) ++end;\n", in, in, itemsCpp)
	fmt.Fprintf(&b, "%sconst %s item(all.begin() + static_cast<std::ptrdiff_t>(start), all.begin() + static_cast<std::ptrdiff_t>(end));\n%s", in, itemsCpp, setRun)
	c.call(&b, op, args, respVar, in)
	run.response = &rval{expr: "response", t: respT}
	if err := c.checks(&b, s.SuccessCriteria, run, in, func(string) bool { return true }); err != nil {
		return "", err
	}
	for i, n := range names {
		v, err := c.value(s.Outputs[n], run)
		if err != nil {
			return "", err
		}
		a := accs[i]
		set := ""
		switch a.kind {
		case "join":
			set = fmt.Sprintf("%s.insert(%s.end(), %s.begin(), %s.end());", a.name, a.name, v.expr, v.expr)
		case "sum":
			set = a.name + " += " + v.expr + ";"
		case "each":
			if len(v.guards) > 0 {
				fmt.Fprintf(&b, "%s%s.push_back((%s) ? %s : %s{});\n", in, a.name, strings.Join(v.guards, " && "), v.expr, a.elemCpp)
			} else {
				fmt.Fprintf(&b, "%s%s.push_back(%s);\n", in, a.name, v.expr)
			}
			continue
		default:
			set = "if (start == 0) " + a.name + " = " + v.expr + ";"
		}
		if len(v.guards) > 0 {
			fmt.Fprintf(&b, "%sif (%s) { %s }\n", in, strings.Join(v.guards, " && "), set)
		} else {
			fmt.Fprintf(&b, "%s%s\n", in, set)
		}
	}
	fmt.Fprintf(&b, "%soffset += static_cast<std::int64_t>(end - start);\n%sstart = end;\n%s}\n", in, in, ind)
	b.WriteString(ind + "(void)offset;\n" + ind + "return {};\n                }")
	return b.String(), nil
}

// ensure generates one workflow, once, before any workflow that calls it.
func (c *recipeCpp) ensure(id string) error {
	if _, done := c.texts[id]; done {
		return nil
	}
	if c.busy[id] {
		return fmt.Errorf("workflow %s calls itself through its steps", id)
	}
	c.busy[id] = true
	text, err := c.workflow(c.g.flows[id])
	if err != nil {
		return fmt.Errorf("workflow %s: %w", id, err)
	}
	c.texts[id] = text
	c.order = append(c.order, id)
	return nil
}

// emitRecipesCpp is the header of every workflow of doc.
func emitRecipesCpp(doc *recipeDoc, srcs map[string]*recipeSrc) (string, error) {
	c := &recipeCpp{g: newRecipeGo(doc, srcs), ns: cppRecipesNamespace(doc, srcs), texts: map[string]string{},
		outTypes: map[string]map[string]rtype{}, busy: map[string]bool{}, objText: map[string]string{},
		includes: map[string]bool{}, subNs: map[string]string{}, clientNs: map[string]bool{}}
	if c.ns == "" {
		return "", fmt.Errorf("no Thrift source declares a C++ namespace")
	}
	for n, src := range srcs {
		if src.recipes != nil {
			c.subNs[n] = cppRecipesNamespace(src.recipes, src.srcs)
		}
	}
	if err := c.g.loadSubs(); err != nil {
		return "", err
	}
	for i := range doc.Workflows {
		if err := c.ensure(doc.Workflows[i].WorkflowID); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// The short calls of %s: each function runs a sequence of\n// existing calls.\n//\n// Preview: short calls are a preview in 0.9.1; the file format and the\n// generated functions may change in 0.9.2.\n\n#pragma once\n\n", doc.Info.Title)
	incs := make([]string, 0, len(c.includes))
	for i := range c.includes {
		incs = append(incs, i)
	}
	sort.Strings(incs)
	for _, i := range incs {
		fmt.Fprintf(&b, "#include <%s>\n", i)
	}
	b.WriteString("\n#include <cstddef>\n#include <cstdint>\n#include <exception>\n#include <functional>\n#include <optional>\n#include <set>\n#include <stdexcept>\n#include <string>\n#include <string_view>\n#include <type_traits>\n#include <utility>\n#include <vector>\n\n")
	fmt.Fprintf(&b, "namespace %s {\n", strings.ReplaceAll(c.ns, ".", "::"))
	clientNs := make([]string, 0, len(c.clientNs))
	for n := range c.clientNs {
		clientNs = append(clientNs, n)
	}
	sort.Strings(clientNs)
	var catches strings.Builder
	for _, n := range clientNs {
		fmt.Fprintf(&catches, "        } catch (const %s::ServiceError& x) {\n            return x.code == \"unknown_method\";\n", n)
	}
	runtime := strings.Replace(recipesCppRuntime, "NEEDS_NEWER", recipeNeedsNewer, 1)
	b.WriteString(strings.Replace(runtime, "        OLDER_CATCHES\n", catches.String(), 1))
	for _, n := range c.objOrder {
		b.WriteString(c.objText[n])
	}
	for _, id := range c.order {
		b.WriteString(c.texts[id])
	}
	fmt.Fprintf(&b, "}  // namespace %s\n", strings.ReplaceAll(c.ns, ".", "::"))
	return b.String(), nil
}

const recipesCppRuntime = `
// Reader fills up to n bytes at data and returns how many it wrote; zero
// ends the data. A binary input is read once, from start to end.
using Reader = std::function<std::size_t(std::uint8_t* data, std::size_t n)>;

// Writer receives n bytes at data; a sink input takes them in order, from
// start to end.
using Writer = std::function<void(const std::uint8_t* data, std::size_t n)>;

// StepError is a short call that stopped at one step. cause is the step's
// own reason in the service's words; error is the call's exception when the
// call itself failed.
struct StepError : std::runtime_error {
    // kNeedsNewer is the cause of a step whose service answered
    // unknown_method: the running OpenAbstractions is older than this short
    // call.
    static constexpr std::string_view kNeedsNewer = "NEEDS_NEWER";
    std::string workflow, step, operation, cause;
    std::exception_ptr error;
    StepError(std::string w, std::string s, std::string op, std::string c, std::exception_ptr e)
        : StepError(std::move(w), std::move(s), std::move(op), older(e) ? std::string(kNeedsNewer) : std::move(c), std::move(e), 0) {}

private:
    StepError(std::string w, std::string s, std::string op, std::string c, std::exception_ptr e, int)
        : std::runtime_error(text(w, s, op, c, e)), workflow(std::move(w)), step(std::move(s)), operation(std::move(op)), cause(std::move(c)), error(std::move(e)) {}

    // older reports whether e is a service's unknown_method reply.
    static bool older(const std::exception_ptr& e) {
        if (!e) return false;
        try {
            std::rethrow_exception(e);
        OLDER_CATCHES
        } catch (...) {
        }
        return false;
    }

    static std::string text(const std::string& w, const std::string& s, const std::string& op, const std::string& c, const std::exception_ptr& e) {
        std::string out = "OpenAbstractions: " + w + " stopped at step " + s + " (" + op + ")";
        if (!c.empty()) out += ": " + c;
        if (e && c != kNeedsNewer) {
            try {
                std::rethrow_exception(e);
            } catch (const std::exception& x) {
                out += std::string(": ") + x.what();
            } catch (...) {
                out += ": an exception";
            }
        }
        return out;
    }
};

namespace detail {

// kFrameBytes is one IPC frame: identity's ipc_default_max_frame.
inline constexpr std::size_t kFrameBytes = 1048576;

template <class T> std::string text(const T& v) {
    if constexpr (std::is_same_v<T, std::string>) return v;
    else if constexpr (std::is_same_v<T, bool>) return v ? "true" : "false";
    else if constexpr (std::is_enum_v<T>) return std::string(wire_name(v));
    else if constexpr (std::is_arithmetic_v<T>) return std::to_string(v);
    else return "a record";
}

inline std::string with_reason(std::string cause, const std::string& reason) {
    return reason.empty() ? cause : cause + ": " + reason;
}

inline bool contains(const std::vector<std::string>& list, const std::string& v) {
    for (const auto& x : list)
        if (x == v) return true;
    return false;
}

// fill reads at most cut bytes of read into piece and returns how many.
inline std::size_t fill(const Reader& read, std::vector<std::uint8_t>& piece, std::size_t cut) {
    piece.resize(cut);
    std::size_t n = 0;
    while (n < cut) {
        const std::size_t got = read ? read(piece.data() + n, cut - n) : 0;
        if (got == 0) break;
        n += got;
    }
    piece.resize(n);
    return n;
}

// list_bytes is at most the bytes a list of strings or binaries takes in
// the text encoding: its brackets and each element's quotes, separator and
// escaped or base64 bytes.
inline std::size_t list_bytes(const std::vector<std::string>& run) {
    std::size_t n = 2;
    for (const auto& x : run) {
        n += 3;
        for (unsigned char ch : x) n += ch == '"' || ch == '\\' ? 2 : ch < 0x20 ? 6 : 1;
    }
    return n;
}
inline std::size_t list_bytes(const std::vector<std::vector<std::uint8_t>>& run) {
    std::size_t n = 2;
    for (const auto& x : run) n += 3 + (x.size() + 2) / 3 * 4;
    return n;
}

// takes_cancellation is whether a transport gives a copy with another
// cancellation, as abstraction_ipc's FrameTransport does.
template <class T>
constexpr auto takes_cancellation(int) -> decltype(std::declval<const T&>().with_cancellation({}), bool()) { return true; }
template <class T> constexpr bool takes_cancellation(...) { return false; }

// unwaited calls call with the transport a cancel goes out on: a copy of the
// caller's without its cancellation when the transport takes one, the
// caller's own otherwise.
template <class T, class F> void unwaited(T& transport, F&& call) {
    if constexpr (takes_cancellation<T>(0)) {
        auto late = transport.with_cancellation({});
        call(late);
    } else {
        call(transport);
    }
}

// Leaves runs the cancels of a workflow's steps when it ends before its
// last step succeeds; nobody receives their answers.
struct Leaves {
    std::vector<std::function<void()>> list;
    bool finished = false;
    Leaves() = default;
    Leaves(const Leaves&) = delete;
    Leaves& operator=(const Leaves&) = delete;
    ~Leaves() {
        if (finished) return;
        for (auto& leave : list) {
            try {
                leave();
            } catch (...) {
            }
        }
    }
};

}  // namespace detail

`
