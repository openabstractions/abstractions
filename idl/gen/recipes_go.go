package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The Go backend of short calls. Each workflow becomes one function
//
//	func <Workflow>(ctx context.Context, <service> Transport, ..., in <Workflow>Input) (<Workflow>Output, error)
//
// that runs its steps through the generated clients of the source packages,
// each call under ctx. A step that fails ends the function with a *StepError
// naming the workflow, the step, the operation and the step's own cause.

// rtype is the type of a recipe value: a field shape in one source, or a
// built-in shape (src nil). list marks a list the generator made, such as a
// collected list.
type rtype struct {
	src  *recipeSrc
	f    Field
	list *rtype
	obj  *recipeObj
}

// recipeObj is an object an array input holds: named string, integer,
// boolean and binary properties. Objects of one shape share one Go type.
type recipeObj struct {
	name  string
	names []string
	props map[string]rtype
}

// rval is a Go expression, the conditions that must hold before it is read,
// and its type. parent is the record that holds the expression's last field.
type rval struct {
	expr    string
	guards  []string
	t       rtype
	parent  string
	parentT rtype
	pointer string
}

type recipeGo struct {
	doc     *recipeDoc
	srcs    map[string]*recipeSrc
	flows   map[string]*recipeWorkflow
	used    map[string]bool
	imports map[string]bool
	// texts and outTypes hold each workflow once it is generated; busy marks
	// the workflows being generated, so a workflow step never loops.
	texts    map[string]string
	outTypes map[string]map[string]rtype
	busy     map[string]bool
	// objs holds the Go type of each object shape, by shape.
	objs    map[string]*recipeObj
	objText map[string]string
	// subs holds the generator of each source that is another recipes file.
	subs map[string]*recipeGo
	// clients names the source packages whose generated clients a step calls.
	clients map[string]bool
}

func newRecipeGo(doc *recipeDoc, srcs map[string]*recipeSrc) *recipeGo {
	g := &recipeGo{doc: doc, srcs: srcs, flows: map[string]*recipeWorkflow{}, used: map[string]bool{}, imports: map[string]bool{},
		texts: map[string]string{}, outTypes: map[string]map[string]rtype{}, busy: map[string]bool{}, subs: map[string]*recipeGo{}, clients: map[string]bool{}}
	for i := range doc.Workflows {
		g.flows[doc.Workflows[i].WorkflowID] = &doc.Workflows[i]
	}
	return g
}

// loadSubs generates the workflows of every source that is another recipes
// file, so a step can call them: their object types are this package's
// under the source's name, and their Thrift sources join this file's.
func (g *recipeGo) loadSubs() error {
	names := make([]string, 0, len(g.srcs))
	for n, src := range g.srcs {
		if src.recipes != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		src := g.srcs[n]
		sub := newRecipeGo(src.recipes, src.srcs)
		for i := range src.recipes.Workflows {
			if err := sub.ensure(src.recipes.Workflows[i].WorkflowID); err != nil {
				return fmt.Errorf("source %s: %w", n, err)
			}
		}
		if g.objs == nil {
			g.objs, g.objText = map[string]*recipeObj{}, map[string]string{}
		}
		for key, o := range sub.objs {
			if g.objs[key] == nil {
				q := *o
				q.name = n + "." + o.name
				g.objs[key] = &q
			}
		}
		for k, v := range src.srcs {
			if g.srcs[k] == nil {
				g.srcs[k] = v
			}
		}
		g.subs[n] = sub
	}
	return nil
}

// callee is the workflow a step's workflowId names, the generator that owns
// it and, for a workflow of another recipes file, that source's name.
func (g *recipeGo) callee(id string) (*recipeWorkflow, *recipeGo, string, error) {
	if src, flow, ok := recipeExternal(id); ok {
		sub := g.subs[src]
		if sub == nil || sub.flows[flow] == nil {
			return nil, nil, "", fmt.Errorf("source %s declares no workflow %s", src, flow)
		}
		return sub.flows[flow], sub, src, nil
	}
	if g.flows[id] == nil {
		return nil, nil, "", fmt.Errorf("no workflow %s", id)
	}
	return g.flows[id], g, "", nil
}

// recipeScope is what the expressions of one place in a workflow can read.
type recipeScope struct {
	flow      *recipeWorkflow
	inputs    map[string]rtype
	steps     map[string]map[string]rval
	response  *rval
	item      *rval
	offset    *rval
	collected *rval
	// written is an x-oa-copy step's byte count, read as $x-oa-written.
	written *rval
	// outputs is a workflow step's result, read as $outputs.<name>.
	outputs map[string]rval
}

var goTypeName = regexp.MustCompile(`(^|[^.A-Za-z0-9_])([A-Z][A-Za-z0-9_]*)`)

// goT is the type's Go spelling in the generated package.
func (g *recipeGo) goT(t rtype) (string, error) {
	if t.list != nil {
		e, err := g.goT(*t.list)
		return "[]" + e, err
	}
	if t.obj != nil {
		return t.obj.name, nil
	}
	if t.src == nil {
		switch t.f.Type {
		case "string":
			return "string", nil
		case "i64":
			return "int64", nil
		case "bool":
			return "bool", nil
		case "binary":
			return "[]byte", nil
		case "stream":
			g.used["io"] = true
			return "io.Reader", nil
		case "sink":
			g.used["io"] = true
			return "io.Writer", nil
		}
		return "", fmt.Errorf("no Go type for %s", t.f.Type)
	}
	raw := goType(t.src.def, t.f)
	if strings.Contains(raw, ".") {
		return "", fmt.Errorf("%s is a record of another definition; name its own source", raw)
	}
	g.imports[t.src.name] = true
	return goTypeName.ReplaceAllString(raw, "${1}"+t.src.name+".${2}"), nil
}

func builtin(name string) rtype { return rtype{f: Field{Type: name}} }

// schemaType is an input property's type.
func (g *recipeGo) schemaType(s *recipeSchema, name string) (rtype, error) {
	if s.OAType != "" {
		src, name, ok := strings.Cut(s.OAType, ".")
		if !ok || g.srcs[src] == nil || g.srcs[src].def.Struct(name) == nil {
			return rtype{}, fmt.Errorf("x-oa-type %q names no record of a source", s.OAType)
		}
		return rtype{src: g.srcs[src], f: Field{Type: name}}, nil
	}
	switch s.Type {
	case "string":
		if s.Format == "binary" && s.Sink {
			// A sink input is written from start to end.
			return builtin("sink"), nil
		}
		if s.Format == "binary" {
			// A binary input is read piece by piece, never held whole.
			return builtin("stream"), nil
		}
		return builtin("string"), nil
	case "integer":
		return builtin("i64"), nil
	case "boolean":
		return builtin("bool"), nil
	case "array":
		if s.Items == nil {
			return rtype{}, fmt.Errorf("an array input names its items")
		}
		if s.Items.Type == "object" {
			o, err := g.objType(s.Items, name+"Item")
			if err != nil {
				return rtype{}, err
			}
			return rtype{list: &rtype{obj: o}}, nil
		}
		e, err := g.schemaType(s.Items, name+"Item")
		if err != nil {
			return rtype{}, err
		}
		return rtype{list: &e}, nil
	}
	return rtype{}, fmt.Errorf("input type %q is not one of string, integer, boolean, array or x-oa-type", s.Type)
}

// objType is the type of an object an array input holds. A binary property
// stays a reader, read once from start to end.
func (g *recipeGo) objType(s *recipeSchema, name string) (*recipeObj, error) {
	if s.OAType != "" || len(s.Properties) == 0 {
		return nil, fmt.Errorf("an object item names its properties")
	}
	o := &recipeObj{props: map[string]rtype{}}
	for n := range s.Properties {
		o.names = append(o.names, n)
	}
	sort.Strings(o.names)
	var shape []string
	for _, n := range o.names {
		p := s.Properties[n]
		if p.Type == "array" || p.Type == "object" || p.OAType != "" {
			return nil, fmt.Errorf("object property %s is a string, integer, boolean or binary", n)
		}
		t, err := g.schemaType(p, name+goName(n))
		if err != nil {
			return nil, fmt.Errorf("object property %s: %w", n, err)
		}
		o.props[n] = t
		shape = append(shape, n+":"+t.f.Type)
	}
	key := strings.Join(shape, ",")
	if g.objs == nil {
		g.objs, g.objText = map[string]*recipeObj{}, map[string]string{}
	}
	if have := g.objs[key]; have != nil {
		return have, nil
	}
	o.name = name
	g.objs[key] = o
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is one object of an array input.\ntype %s struct {\n", name, name)
	for _, n := range o.names {
		gt, err := g.goT(o.props[n])
		if err != nil {
			return nil, err
		}
		if d := s.Properties[n].Description; d != "" {
			fmt.Fprintf(&b, "\t// %s\n", d)
		}
		fmt.Fprintf(&b, "\t%s %s\n", goName(n), gt)
	}
	b.WriteString("}\n\n")
	g.objText[name] = b.String()
	return o, nil
}

// element is the type of one element of a list type.
func element(t rtype) (rtype, bool) {
	if t.list != nil {
		return *t.list, true
	}
	if t.src == nil {
		return rtype{}, false
	}
	if t.f.EnumList {
		return rtype{src: t.src, f: Field{Type: t.f.EnumType.Name, EnumType: t.f.EnumType}}, true
	}
	if t.f.Type == "list<string>" {
		return builtin("string"), true
	}
	if e := listElement(t.f.Type); e != "" {
		f := Field{Type: e}
		if en := t.src.def.Enum(e); en != nil {
			f.EnumType = en
		}
		return rtype{src: t.src, f: f}, true
	}
	return rtype{}, false
}

func pointerType(t rtype) bool {
	if t.src == nil || t.list != nil {
		return false
	}
	return t.f.Omit == "absent" || scalarAbsent(t.f)
}

// walk applies a JSON pointer to a value.
func (g *recipeGo) walk(v rval, pointer string) (rval, error) {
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
			v = rval{expr: v.expr + "." + goName(seg), guards: v.guards, t: p, pointer: v.pointer + "/" + seg}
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
		if pointerType(v.t) {
			guards = append(guards, v.expr+" != nil")
		}
		v = rval{expr: v.expr + "." + goName(field.Name), guards: guards, t: rtype{src: v.t.src, f: *field},
			parent: v.expr, parentT: v.t, pointer: v.pointer + "/" + seg}
	}
	return v, nil
}

// value parses one runtime expression.
func (g *recipeGo) value(e string, sc *recipeScope) (rval, error) {
	if base, member, ok := splitStar(e); ok {
		list, err := g.value(base, sc)
		if err != nil {
			return rval{}, err
		}
		elem, ok := element(list.t)
		if !ok || len(list.guards) > 0 {
			return rval{}, fmt.Errorf("%s: %s is not a present list", e, base)
		}
		m, err := g.walk(rval{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return rval{}, err
		}
		if len(m.guards) > 0 || pointerType(m.t) {
			return rval{}, fmt.Errorf("%s: member %s may be absent", e, member)
		}
		mt, err := g.goT(m.t)
		if err != nil {
			return rval{}, err
		}
		expr := fmt.Sprintf("func() []%s { out := make([]%s, len(%s)); for i, x := range %s { out[i] = %s }; return out }()", mt, mt, list.expr, list.expr, m.expr)
		return rval{expr: expr, t: rtype{list: &m.t}, pointer: e}, nil
	}
	head, pointer, _ := strings.Cut(e, "#")
	var v rval
	switch {
	case strings.HasPrefix(head, "$inputs."):
		name := strings.TrimPrefix(head, "$inputs.")
		// $inputs.<input>.<field>... reads fields of the input, as a JSON
		// pointer after the input does.
		if n, fields, ok := strings.Cut(name, "."); ok {
			name = n
			pointer = "/" + strings.ReplaceAll(fields, ".", "/") + pointer
			head = "$inputs." + n
		}
		t, ok := sc.inputs[name]
		if !ok {
			return rval{}, fmt.Errorf("%s: workflow %s has no input %s", e, sc.flow.WorkflowID, name)
		}
		v = rval{expr: "in." + goName(name), t: t}
	case strings.HasPrefix(head, "$steps."):
		rest := strings.TrimPrefix(head, "$steps.")
		step, out, ok := strings.Cut(rest, ".outputs.")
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
	case head == "$x-oa-written":
		if sc.written == nil {
			return rval{}, fmt.Errorf("%s: only an x-oa-copy step reads the bytes written", e)
		}
		v = *sc.written
	case head == "$x-oa-collected":
		if sc.collected == nil {
			return rval{}, fmt.Errorf("%s: only a step with x-oa-paginate collect reads it", e)
		}
		v = *sc.collected
	default:
		return rval{}, fmt.Errorf("%s is not a runtime expression this generator reads", e)
	}
	v.pointer = head
	return g.walk(v, pointer)
}

func guarded(guards []string, cond string) string {
	if len(guards) == 0 {
		return cond
	}
	return "(" + strings.Join(guards, " && ") + " && " + cond + ")"
}

// literal is a literal of type t in Go.
func (g *recipeGo) literal(t rtype, raw string) (string, error) {
	if t.src != nil && t.f.EnumType != nil && !t.f.EnumList {
		word := strings.Trim(raw, "'")
		for _, m := range t.f.EnumType.Members {
			if m.Name == word {
				g.imports[t.src.name] = true
				return t.src.name + "." + goName(t.f.EnumType.Name) + goName(m.Name), nil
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
			return strconv.Quote(raw[1 : len(raw)-1]), nil
		}
	}
	return "", fmt.Errorf("%s is no literal of type %s", raw, t.f.Type)
}

// condition is one simple condition as a Go boolean and the cause it gives
// when false.
func (g *recipeGo) condition(c string, sc *recipeScope) (string, string, error) {
	if alts := alternatives(c); len(alts) > 1 {
		var conds []string
		var cause string
		for _, a := range alts {
			cond, why, err := g.condition(a, sc)
			if err != nil {
				return "", "", err
			}
			conds, cause = append(conds, "("+cond+")"), why
		}
		return strings.Join(conds, " || "), cause, nil
	}
	c = strings.TrimSpace(c)
	op := ""
	left, right := c, ""
	for _, o := range []string{"==", "!="} {
		if l, r, ok := strings.Cut(c, " "+o+" "); ok {
			op, left, right = o, strings.TrimSpace(l), strings.TrimSpace(r)
		}
	}
	negate := false
	if op == "" && strings.HasPrefix(left, "!") {
		negate, left = true, left[1:]
	}
	v, err := g.value(left, sc)
	if err != nil {
		return "", "", err
	}
	read := v.expr
	guards := v.guards
	if pointerType(v.t) {
		guards = append(guards, v.expr+" != nil")
		read = "*" + v.expr
	}
	if right == "null" {
		// null holds for an absent value, an absent parent included.
		if len(guards) == 0 {
			return "", "", fmt.Errorf("%s: %s is never absent", c, left)
		}
		present := strings.Join(guards, " && ")
		if op == "!=" {
			return "(" + present + ")", strconv.Quote(strings.TrimPrefix(v.pointer, "$") + " is absent"), nil
		}
		return "!(" + present + ")", strconv.Quote(strings.TrimPrefix(v.pointer, "$") + " is present"), nil
	}
	var cond string
	if op == "" {
		if v.t.f.Type != "bool" {
			return "", "", fmt.Errorf("%s: a condition without == or != reads a bool", c)
		}
		cond = read
		if negate {
			cond = "!" + read
		}
	} else {
		lit, err := g.literal(v.t, right)
		if strings.HasPrefix(right, "$") {
			lit, err = g.operand(v.t, right, sc)
		}
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", c, err)
		}
		cond = read + " " + op + " " + lit
	}
	g.used["fmt"] = true
	cause := fmt.Sprintf("fmt.Sprintf(\"%%s is %%v\", %q, %s)", strings.TrimPrefix(v.pointer, "$"), "causeValue(func() any { if "+guarded(guards, "true")+" { return "+read+" }; return \"absent\" })")
	if v.parent != "" && v.parentT.src != nil {
		if st := v.parentT.src.def.Struct(v.parentT.f.Type); st != nil {
			for _, f := range st.Fields {
				if (f.Name == "reason" || f.Name == "cause") && f.Type == "string" && f.Omit != "absent" {
					pg := v.guards
					reason := v.parent + "." + goName(f.Name)
					cause = "withReason(" + cause + ", func() string { if " + guarded(pg, "true") + " { return " + reason + " }; return \"\" }())"
				}
			}
		}
	}
	return guarded(guards, cond), cause, nil
}

// operand is a run value on the right of a condition, of the left side's
// type, as a Go expression.
func (g *recipeGo) operand(t rtype, e string, sc *recipeScope) (string, error) {
	r, err := g.value(e, sc)
	if err != nil {
		return "", err
	}
	if r.t.f.Type != t.f.Type || pointerType(r.t) || len(r.guards) > 0 {
		return "", fmt.Errorf("%s is no value of type %s", e, t.f.Type)
	}
	return r.expr, nil
}

// recipeWaitArg is the argument that holds a wait in milliseconds
// (idl/CONVENTIONS.md); every step cuts it to the caller's remaining time.
const recipeWaitArg = "wait_ms"

// args is a call's arguments in the method's order.
func (g *recipeGo) args(where string, m Method, src *recipeSrc, params []recipeParam, sc *recipeScope, override map[string]string) ([]string, error) {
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
		want := rtype{src: src, f: a}
		wantGo, err := g.goT(want)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", where, a.Name, err)
		}
		expr, err := g.paramValue(raw, want, wantGo, sc)
		if err != nil {
			return nil, fmt.Errorf("%s: parameter %s: %w", where, a.Name, err)
		}
		if a.Name == recipeWaitArg && wantGo == "int64" {
			g.used["time"] = true
			expr = "waitWithin(ctx, " + expr + ")"
		}
		out = append(out, expr)
	}
	for name := range byName {
		return nil, fmt.Errorf("%s: %s takes no parameter %s", where, m.Name, name)
	}
	return out, nil
}

// paramValue is one parameter value as a Go expression of type wantGo.
func (g *recipeGo) paramValue(raw json.RawMessage, want rtype, wantGo string, sc *recipeScope) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(s, "$") {
		v, err := g.value(s, sc)
		if err != nil {
			return "", err
		}
		got, err := g.goT(v.t)
		if err != nil {
			return "", err
		}
		if got != wantGo {
			return "", fmt.Errorf("%s is %s; the argument is %s", s, got, wantGo)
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
			return g.literal(want, x)
		}
		if want.f.Type == "string" {
			return strconv.Quote(x), nil
		}
	case float64:
		if want.f.Type == "i64" || want.f.Type == "i32" {
			return wantGo + "(" + strconv.FormatInt(int64(x), 10) + ")", nil
		}
	case bool:
		if want.f.Type == "bool" {
			return strconv.FormatBool(x), nil
		}
	}
	return "", fmt.Errorf("literal %s does not fit %s", string(raw), wantGo)
}

// services is every service a workflow calls, in order of first use.
func (g *recipeGo) services(w *recipeWorkflow) ([]recipeOp, error) {
	var out []recipeOp
	have := map[string]bool{}
	seen := map[string]bool{}
	if err := g.collectServices(w, &out, have, seen); err != nil {
		return nil, err
	}
	return out, nil
}

// collectServices adds the services of w's steps, and of the workflows its
// steps call, to out.
func (g *recipeGo) collectServices(w *recipeWorkflow, out *[]recipeOp, have, seen map[string]bool) error {
	if seen[w.WorkflowID] {
		return nil
	}
	seen[w.WorkflowID] = true
	add := func(op recipeOp) {
		if !have[op.svc.WireName] {
			have[op.svc.WireName] = true
			*out = append(*out, op)
		}
	}
	for _, s := range w.Steps {
		if s.WorkflowID != "" {
			callee, owner, src, err := g.callee(s.WorkflowID)
			if err != nil {
				return err
			}
			if src != "" {
				if err := owner.collectServices(callee, out, have, map[string]bool{}); err != nil {
					return err
				}
				continue
			}
			if err := g.collectServices(callee, out, have, seen); err != nil {
				return err
			}
			continue
		}
		ids := []string{s.OperationID}
		if s.OnLeave != nil {
			ids = append(ids, s.OnLeave.OperationID)
		}
		for _, id := range ids {
			if id == "" {
				continue
			}
			op, err := resolveRecipeOp(g.srcs, id)
			if err != nil {
				return err
			}
			add(op)
		}
	}
	return nil
}

func transportName(svc Service) string { return goLocalName(svc.Name) }

// client is the generated client of op's service under ctx.
func (g *recipeGo) client(op recipeOp) string {
	g.clients[op.src.name] = true
	return op.src.name + ".New" + goName(op.svc.Name) + "Client(" + transportName(op.svc) + ").WithContext(ctx)"
}

// emitRecipesGo is the whole generated file.
func emitRecipesGo(doc *recipeDoc, srcs map[string]*recipeSrc, pkg string) (string, error) {
	g := newRecipeGo(doc, srcs)
	if err := g.loadSubs(); err != nil {
		return "", err
	}
	var body strings.Builder
	for i := range doc.Workflows {
		if err := g.ensure(doc.Workflows[i].WorkflowID); err != nil {
			return "", err
		}
		body.WriteString(g.texts[doc.Workflows[i].WorkflowID])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// Package %s holds the short calls of %s: each function runs a\n// sequence of existing calls under the caller's context.\n//\n// Preview: short calls are a preview in 0.9.1; the file format and the\n// generated functions may change in 0.9.2.\npackage %s\n\nimport (\n", pkg, doc.Info.Title, pkg)
	std := []string{"context"}
	clients := make([]string, 0, len(g.clients))
	for n := range g.clients {
		clients = append(clients, n)
	}
	sort.Strings(clients)
	if len(clients) > 0 {
		std = append(std, "errors")
	}
	for _, s := range []string{"fmt", "io", "slices", "sync", "time"} {
		if g.used[s] {
			std = append(std, s)
		}
	}
	sort.Strings(std)
	for _, s := range std {
		fmt.Fprintf(&b, "\t%q\n", s)
	}
	b.WriteString("\n")
	names := make([]string, 0, len(g.imports))
	for n := range g.imports {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "\t%s %q\n", n, srcs[n].imp)
	}
	b.WriteString(")\n\n")
	b.WriteString(recipesGoRuntime(g.used, clients))
	objNames := make([]string, 0, len(g.objText))
	for n := range g.objText {
		objNames = append(objNames, n)
	}
	sort.Strings(objNames)
	for _, n := range objNames {
		b.WriteString(g.objText[n])
	}
	b.WriteString(body.String())
	return b.String(), nil
}

// recipesGoUnknownMethod is one test of unknownMethod per client package.
func recipesGoUnknownMethod(clients []string) string {
	var b strings.Builder
	for _, n := range clients {
		fmt.Fprintf(&b, "\tif e := (*%s.ServiceError)(nil); errors.As(err, &e) && e.Code == \"unknown_method\" {\n\t\treturn true\n\t}\n", n)
	}
	return b.String()
}

// ensure generates one workflow, once, before any workflow that calls it.
func (g *recipeGo) ensure(id string) error {
	if _, done := g.texts[id]; done {
		return nil
	}
	if g.busy[id] {
		return fmt.Errorf("workflow %s calls itself through its steps", id)
	}
	g.busy[id] = true
	text, err := g.workflow(g.flows[id])
	if err != nil {
		return fmt.Errorf("workflow %s: %w", id, err)
	}
	g.texts[id] = text
	return nil
}

// recipesGoRuntime is the shared code of one generated file. clients names
// the source packages whose generated clients the steps call: their
// unknown_method reply is a runtime older than the short call.
func recipesGoRuntime(used map[string]bool, clients []string) string {
	s := `// Transport carries one service's frames: the transport a facade resolved
// for that service.
type Transport interface {
	ExchangeFrame(frame []byte) ([]byte, error)
}

// StepError is a short call that stopped at one step. Cause is the step's
// own reason in the service's words; Err is the call's error when the call
// itself failed. Response is the step's last response when it got one, as
// the generated record of its call, and nil otherwise.
type StepError struct {
	Workflow  string
	Step      string
	Operation string
	Cause     string
	Response  any
	Err       error
}

func (e *StepError) Error() string {
	text := "OpenAbstractions: " + e.Workflow + " stopped at step " + e.Step + " (" + e.Operation + ")"
	if e.Cause != "" {
		text += ": " + e.Cause
	}
	if e.Err != nil && e.Cause != needsNewer {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *StepError) Unwrap() error { return e.Err }

// needsNewer is the Cause of a step whose service answered unknown_method:
// the running OpenAbstractions is older than this short call.
const needsNewer = "` + recipeNeedsNewer + `"

// stepFailure is the error a failed step returns.
func stepFailure(workflow, step, operation, cause string, response any, err error) error {
	if unknownMethod(err) {
		cause = needsNewer
	}
	return &StepError{Workflow: workflow, Step: step, Operation: operation, Cause: cause, Response: response, Err: err}
}

// unknownMethod reports whether err is a service's unknown_method reply.
func unknownMethod(err error) bool {
` + recipesGoUnknownMethod(clients) + `	return false
}

// answered is response when the step got one, and nil otherwise.
func answered[T any](ok bool, response T) any {
	if ok {
		return response
	}
	return nil
}

`
	if used["fmt"] {
		s += `func causeValue(read func() any) any { return read() }

func withReason(cause, reason string) string {
	if reason == "" {
		return cause
	}
	return cause + ": " + reason
}

`
	}
	if used["frame"] {
		s += `// frameBytes is one IPC frame: identity's ipc_default_max_frame.
const frameBytes = ` + strconv.Itoa(recipeFrameBytes) + `

// encodedWithin reports whether encode's output fits limit bytes; an
// encoding the generated encoder refuses does not fit.
func encodedWithin(encode func() []byte, limit int) (fits bool) {
	defer func() {
		if p := recover(); p != nil {
			if _, refused := p.(error); !refused {
				panic(p)
			}
			fits = false
		}
	}()
	return len(encode()) <= limit
}

`
	}
	if used["listBytes"] {
		s += `// listEncodedBytes is at most the bytes a list of strings or binaries
// takes in the compact encoding: its header and each element's length and
// bytes.
func listEncodedBytes[T ~string | ~[]byte](run []T) int {
	n := 6
	for _, x := range run {
		n += 5 + len(x)
	}
	return n
}

`
	}
	if used["time"] {
		s += `// waitWithin is a wait of at most limit milliseconds that ends before the
// caller's deadline.
func waitWithin(ctx context.Context, limit int64) int64 {
	deadline, ok := ctx.Deadline()
	if !ok {
		return limit
	}
	left := time.Until(deadline).Milliseconds()
	left -= left / 10
	return max(0, min(limit, left))
}

`
	}
	return s
}

// recipeNeedsNewer is what a short call says in every language when a step's
// service answers unknown_method: the running OpenAbstractions is older than
// the short call.
const recipeNeedsNewer = "This needs a newer OpenAbstractions. Update OpenAbstractions."

// recipeFrameBytes is identity.thrift's ipc_default_max_frame.
const recipeFrameBytes = 1048576

// stepVar is the Go name of one step's output.
func stepVar(step, out string) string { return goLocalName(step) + goName(out) }

func (g *recipeGo) workflow(w *recipeWorkflow) (string, error) {
	sc := &recipeScope{flow: w, inputs: map[string]rtype{}, steps: map[string]map[string]rval{}}
	var b strings.Builder
	name := goName(w.WorkflowID)
	inputNames := []string{}
	if w.Inputs != nil {
		for n := range w.Inputs.Properties {
			inputNames = append(inputNames, n)
		}
		sort.Strings(inputNames)
	}
	fmt.Fprintf(&b, "// %sInput is what %s takes.\ntype %sInput struct {\n", name, name, name)
	for _, n := range inputNames {
		p := w.Inputs.Properties[n]
		t, err := g.schemaType(p, name+goName(n))
		if err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		gt, err := g.goT(t)
		if err != nil {
			return "", err
		}
		sc.inputs[n] = t
		if p.Description != "" {
			fmt.Fprintf(&b, "\t// %s\n", p.Description)
		}
		fmt.Fprintf(&b, "\t%s %s\n", goName(n), gt)
	}
	b.WriteString("}\n\n")
	ops, err := g.services(w)
	if err != nil {
		return "", err
	}
	var params []string
	for _, op := range ops {
		params = append(params, transportName(op.svc)+" Transport")
	}
	if w.Steps[0].Wait != nil && w.Steps[0].Wait.Yield != "" {
		g.outTypes[w.WorkflowID] = map[string]rtype{}
		if err := g.stream(w, sc, params, &b); err != nil {
			return "", fmt.Errorf("step %s: %w", w.Steps[0].StepID, err)
		}
		return b.String(), nil
	}
	var steps strings.Builder
	var hoisted strings.Builder
	var leaves bool
	retry := false
	for i := range w.Steps {
		s := &w.Steps[i]
		text, outs, l, err := g.step(w, i, s, sc, &hoisted)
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
	g.outTypes[w.WorkflowID] = map[string]rtype{}
	for _, n := range outNames {
		v, err := g.value(w.Outputs[n], final)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		gt, err := g.goT(v.t)
		if err != nil {
			return "", err
		}
		g.outTypes[w.WorkflowID][n] = v.t
		fmt.Fprintf(&outType, "\t%s %s\n", goName(n), gt)
		if len(v.guards) > 0 {
			fmt.Fprintf(&outSet, "\tif %s {\n\t\tout.%s = %s\n\t}\n", strings.Join(v.guards, " && "), goName(n), v.expr)
		} else {
			fmt.Fprintf(&outSet, "\tout.%s = %s\n", goName(n), v.expr)
		}
	}
	fmt.Fprintf(&b, "// %sOutput is what %s returns.\ntype %sOutput struct {\n%s}\n\n", name, name, name, outType.String())
	doc := w.Summary
	if w.Description != "" {
		doc += " " + w.Description
	}
	fmt.Fprintf(&b, "// %s: %s\nfunc %s(ctx context.Context, %s, in %sInput) (out %sOutput, err error) {\n",
		name, strings.TrimSpace(doc), name, strings.Join(params, ", "), name, name)
	if leaves {
		// The cancels go out before the short call returns, as in C++ and
		// Python: a program that ends right after a cancelled call still
		// has its work cancelled.
		b.WriteString("\tfinished := false\n\tvar leaves []func()\n\tdefer func() {\n\t\tif !finished {\n\t\t\tfor _, leave := range leaves {\n\t\t\t\tleave()\n\t\t\t}\n\t\t}\n\t}()\n")
	}
	b.WriteString(hoisted.String())
	if retry {
		fmt.Fprintf(&b, "\tvar retries [%d]int\n", len(w.Steps))
	}
	b.WriteString("steps:\n\tfor pc := 0; pc < " + strconv.Itoa(len(w.Steps)) + "; {\n\t\tswitch pc {\n")
	b.WriteString(steps.String())
	b.WriteString("\t\t}\n\t}\n")
	if leaves {
		b.WriteString("\tfinished = true\n")
	}
	b.WriteString(outSet.String())
	b.WriteString("\treturn out, nil\n}\n\n")
	return b.String(), nil
}

// step writes one step's case of the workflow's switch.
func (g *recipeGo) step(w *recipeWorkflow, i int, s *recipeStep, sc *recipeScope, hoisted *strings.Builder) (string, map[string]rval, bool, error) {
	if s.Submit != nil {
		return "", nil, false, fmt.Errorf("x-oa-submit is not generated for Go")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\t\tcase %d:\n", i)
	if s.Description != "" {
		fmt.Fprintf(&b, "\t\t\t// %s\n", s.Description)
	}
	outs := map[string]rval{}
	respVar := goLocalName(s.StepID) + "Response"
	answered := "nil"
	if s.WorkflowID == "" {
		answered = "answered(" + respVar + "OK, " + respVar + ")"
	}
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
		op, err = resolveRecipeOp(g.srcs, s.OperationID)
		if err != nil {
			return "", nil, false, err
		}
		respT = rtype{src: op.src, f: op.m.Result}
		gt, err := g.goT(respT)
		if err != nil {
			return "", nil, false, err
		}
		fmt.Fprintf(hoisted, "\tvar %s %s\n\tvar %sOK bool\n\t_, _ = %s, %sOK\n", respVar, gt, respVar, respVar, respVar)
	}

	// body is the closure that runs the step once and returns its cause and
	// error; on success it has set the step's outputs.
	var body string
	switch {
	case s.WorkflowID != "":
		body, err = g.callFlow(s, inner, outNames, outs, hoisted)
	case s.Each != nil:
		body, err = g.each(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Paginate != nil:
		body, err = g.paginate(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Copy != nil:
		body, err = g.copyRanges(s, op, respT, respVar, inner, outNames, outs, hoisted)
	case s.Wait != nil:
		body, err = g.wait(s, op, respT, respVar, inner, outNames, outs, hoisted)
	default:
		body, err = g.single(s, op, respT, respVar, inner, outNames, outs, hoisted)
	}
	if err != nil {
		return "", nil, false, err
	}
	fmt.Fprintf(&b, "\t\t\tcause, callErr := %s()\n", body)
	b.WriteString("\t\t\tif cause == \"\" && callErr == nil {\n")
	leave := false
	if s.OnLeave != nil && s.OnLeave.Policy == "cancel" {
		leaveOp, err := resolveRecipeOp(g.srcs, s.OnLeave.OperationID)
		if err != nil {
			return "", nil, false, err
		}
		after := &recipeScope{flow: w, inputs: sc.inputs, steps: map[string]map[string]rval{}}
		for k, v := range sc.steps {
			after.steps[k] = v
		}
		after.steps[s.StepID] = outs
		args, err := g.args("x-oa-on-leave", leaveOp.m, leaveOp.src, s.OnLeave.Parameters, after, nil)
		if err != nil {
			return "", nil, false, err
		}
		fmt.Fprintf(&b, "\t\t\t\tleaves = append(leaves, func() {\n\t\t\t\t\tctx := context.WithoutCancel(ctx)\n\t\t\t\t\t//unchecked: the short call has already returned its own result or error; nobody receives this cancel's answer\n\t\t\t\t\t_, _ = %s.%s(%s)\n\t\t\t\t})\n",
			g.client(leaveOp), leaveOp.m.Name, strings.Join(args, ", "))
		leave = true
	}
	actScope := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	if s.WorkflowID == "" {
		actScope.response = &rval{expr: respVar, t: respT}
	}
	for _, a := range s.OnSuccess {
		cond, err := g.criteria(a.Criteria, actScope, respVar, s)
		if err != nil {
			return "", nil, false, err
		}
		fmt.Fprintf(&b, "\t\t\t\tif %s {\n", cond)
		if a.Type == "end" {
			b.WriteString("\t\t\t\t\tbreak steps\n")
		} else {
			fmt.Fprintf(&b, "\t\t\t\t\tpc = %d\n\t\t\t\t\tcontinue steps\n", stepIndex(w, a.StepID))
		}
		b.WriteString("\t\t\t\t}\n")
	}
	fmt.Fprintf(&b, "\t\t\t\tpc++\n\t\t\t\tcontinue steps\n\t\t\t}\n")
	for _, a := range s.OnFailure {
		cond, err := g.criteria(a.Criteria, actScope, respVar, s)
		if err != nil {
			return "", nil, false, err
		}
		switch a.Type {
		case "end":
			fmt.Fprintf(&b, "\t\t\tif %s {\n\t\t\t\treturn out, stepFailure(%q, %q, %q, cause, %s, callErr)\n\t\t\t}\n", cond, w.WorkflowID, s.StepID, opName, answered)
		case "goto":
			fmt.Fprintf(&b, "\t\t\tif %s {\n\t\t\t\tpc = %d\n\t\t\t\tcontinue steps\n\t\t\t}\n", cond, stepIndex(w, a.StepID))
		case "retry":
			fmt.Fprintf(&b, "\t\t\tif %s && retries[%d] < %d {\n\t\t\t\tretries[%d]++\n\t\t\t\tcontinue steps\n\t\t\t}\n", cond, i, a.RetryLimit, i)
		}
	}
	fmt.Fprintf(&b, "\t\t\treturn out, stepFailure(%q, %q, %q, cause, %s, callErr)\n", w.WorkflowID, s.StepID, opName, answered)
	return b.String(), outs, leave, nil
}

func stepIndex(w *recipeWorkflow, id string) int {
	for i, s := range w.Steps {
		if s.StepID == id {
			return i
		}
	}
	return -1
}

// criteria is the conjunction of an action's criteria. A criterion that
// reads the response holds only when the step got one.
func (g *recipeGo) criteria(cs []recipeCriterion, sc *recipeScope, respVar string, s *recipeStep) (string, error) {
	if len(cs) == 0 {
		return "true", nil
	}
	var parts []string
	for _, c := range cs {
		cond, _, err := g.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		if strings.Contains(c.Condition, "$response") {
			cond = respVar + "OK && (" + cond + ")"
		}
		parts = append(parts, "("+cond+")")
	}
	return strings.Join(parts, " && "), nil
}

// checks writes the step's success criteria over one scope; the first false
// returns its cause.
func (g *recipeGo) checks(b *strings.Builder, cs []recipeCriterion, sc *recipeScope, indent string, keep func(string) bool) error {
	for _, c := range cs {
		if !keep(c.Condition) {
			continue
		}
		cond, cause, err := g.condition(c.Condition, sc)
		if err != nil {
			return err
		}
		if c.Cause != "" {
			cause = strconv.Quote(c.Cause)
		}
		fmt.Fprintf(b, "%sif !(%s) {\n%s\treturn %s, nil\n%s}\n", indent, cond, indent, cause, indent)
	}
	return nil
}

// setOutputs writes the step outputs over one scope into their hoisted
// variables.
func (g *recipeGo) setOutputs(b *strings.Builder, s *recipeStep, names []string, sc *recipeScope, outs map[string]rval, hoisted *strings.Builder, indent string) error {
	for _, n := range names {
		v, err := g.value(s.Outputs[n], sc)
		if err != nil {
			return fmt.Errorf("output %s: %w", n, err)
		}
		gt, err := g.goT(v.t)
		if err != nil {
			return err
		}
		name := stepVar(s.StepID, n)
		fmt.Fprintf(hoisted, "\tvar %s %s\n\t_ = %s\n", name, gt, name)
		if len(v.guards) > 0 {
			fmt.Fprintf(b, "%sif %s {\n%s\t%s = %s\n%s}\n", indent, strings.Join(v.guards, " && "), indent, name, v.expr, indent)
		} else {
			fmt.Fprintf(b, "%s%s = %s\n", indent, name, v.expr)
		}
		outs[n] = rval{expr: name, t: v.t}
	}
	return nil
}

// single is the closure of a step that runs its call once.
func (g *recipeGo) single(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	var b strings.Builder
	b.WriteString("func() (string, error) {\n")
	ind := "\t\t\t\t"
	override := map[string]string{}
	sent, err := g.include(&b, s, op, sc, override, ind)
	if err != nil {
		return "", err
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, sc, override)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sresponse, err := %s.%s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n%s_ = response\n", ind, g.client(op), op.m.Name, strings.Join(args, ", "), ind, ind, ind, ind)
	fmt.Fprintf(&b, "%s%s, %sOK = response, true\n", ind, respVar, respVar)
	sc.response = &rval{expr: "response", t: respT}
	if err := g.checks(&b, s.SuccessCriteria, sc, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	if s.Include != nil {
		kept, err := g.value(s.Include.Kept, sc)
		if err != nil {
			return "", fmt.Errorf("x-oa-include kept: %w", err)
		}
		if mustGoT(g, kept.t) != "[]string" {
			return "", fmt.Errorf("x-oa-include kept %s is no list of strings", s.Include.Kept)
		}
		g.used["slices"] = true
		fmt.Fprintf(&b, "%sif %s {\n%s\tfor _, v := range %s {\n%s\t\tif !slices.Contains(%s, v) {\n%s\t\t\treturn %s + \": \" + v, nil\n%s\t\t}\n%s\t}\n%s}\n",
			ind, strings.Join(append([]string{"true"}, kept.guards...)[min(1, len(kept.guards)):], " && "), ind, sent, ind, kept.expr, ind, strconv.Quote(s.Include.Cause), ind, ind, ind)
	}
	if err := g.setOutputs(&b, s, names, sc, outs, hoisted, ind); err != nil {
		return "", err
	}
	b.WriteString(ind + "return \"\", nil\n\t\t\t}")
	return b.String(), nil
}

// include writes the copy of an x-oa-include parameter with the values
// added, sets override to it, and returns the Go expression of the list sent.
func (g *recipeGo) include(b *strings.Builder, s *recipeStep, op recipeOp, sc *recipeScope, override map[string]string, ind string) (string, error) {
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
	wantGo, err := g.goT(want)
	if err != nil {
		return "", err
	}
	base, err := g.paramValue(raw, want, wantGo, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	member, err := g.walk(rval{expr: "included", t: want}, pointer)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	values, err := g.value(in.Values, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include values: %w", err)
	}
	if len(member.guards) > 0 || len(values.guards) > 0 || mustGoT(g, member.t) != "[]string" || mustGoT(g, values.t) != "[]string" {
		return "", fmt.Errorf("x-oa-include adds a present list of strings to a present list of strings")
	}
	g.used["slices"] = true
	fmt.Fprintf(b, "%sincluded := %s\n%s%s = slices.Clone(%s)\n%sfor _, v := range %s {\n%s\tif !slices.Contains(%s, v) {\n%s\t\t%s = append(%s, v)\n%s\t}\n%s}\n",
		ind, base, ind, member.expr, member.expr, ind, values.expr, ind, member.expr, ind, member.expr, member.expr, ind, ind)
	override[param] = "included"
	return member.expr, nil
}

// stream is a workflow whose one step yields (x-oa-wait yield): a function
// that returns the iterator of the values it gives. The iterator's last
// value is the one that ends the wait; an error ends it.
func (g *recipeGo) stream(w *recipeWorkflow, sc *recipeScope, params []string, b *strings.Builder) error {
	s := &w.Steps[0]
	op, err := resolveRecipeOp(g.srcs, s.OperationID)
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
	cursorGo, err := g.goT(cursorT)
	if err != nil {
		return err
	}
	startExpr, err := g.paramValue(start, cursorT, cursorGo, sc)
	if err != nil {
		return fmt.Errorf("follow start: %w", err)
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{wt.Follow: "cursor"})
	if err != nil {
		return err
	}
	page := &recipeScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	next, err := g.value(wt.Next, page)
	if err != nil {
		return err
	}
	if mustGoT(g, next.t) != cursorGo || len(next.guards) > 0 {
		return fmt.Errorf("x-oa-wait next %s is not a present %s", wt.Next, cursorGo)
	}
	value, err := g.value(wt.Yield, page)
	if err != nil {
		return fmt.Errorf("x-oa-wait yield: %w", err)
	}
	valueGo, err := g.goT(value.t)
	if err != nil {
		return err
	}
	present := value.guards
	if pointerType(value.t) {
		present = append(present, value.expr+" != nil")
	}
	var until []string
	for _, k := range waitUntil(wt.Until) {
		cond, _, err := g.condition(k, page)
		if err != nil {
			return err
		}
		until = append(until, "("+cond+")")
	}
	var checks strings.Builder
	if err := g.checks(&checks, s.SuccessCriteria, page, "\t\t\t", func(string) bool { return true }); err != nil {
		return err
	}
	restart := ""
	if wt.Restart != "" {
		cond, _, err := g.condition(wt.Restart, page)
		if err != nil {
			return fmt.Errorf("x-oa-wait restart: %w", err)
		}
		restart = fmt.Sprintf("\t\t\tif %s {\n\t\t\t\tcursor = %s\n\t\t\t\tcontinue\n\t\t\t}\n", cond, startExpr)
	}
	name := goName(w.WorkflowID)
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	fail := fmt.Sprintf("stepFailure(%q, %q, %q", w.WorkflowID, s.StepID, s.OperationID)
	fmt.Fprintf(b, "// %s: %s\n//\n// The iterator gives each value in turn; an error is its last pair.\nfunc %s(ctx context.Context, %s, in %sInput) func(func(%s, error) bool) {\n", name, doc, name, strings.Join(params, ", "), name, valueGo)
	fmt.Fprintf(b, "\treturn func(yield func(%s, error) bool) {\n\t\tvar none %s\n\t\tcursor := %s\n\t\tcheck := func(response %s) string {\n%s\t\t\treturn \"\"\n\t\t}\n\t\tfor {\n", valueGo, valueGo, startExpr, mustGoT(g, respT), strings.ReplaceAll(checks.String(), ", nil\n", "\n"))
	fmt.Fprintf(b, "\t\t\tresponse, err := %s.%s(%s)\n\t\t\tif err != nil {\n\t\t\t\tyield(none, %s, \"\", nil, err))\n\t\t\t\treturn\n\t\t\t}\n", g.client(op), op.m.Name, strings.Join(args, ", "), fail)
	b.WriteString(restart)
	fmt.Fprintf(b, "\t\t\tif cause := check(response); cause != \"\" {\n\t\t\t\tyield(none, %s, cause, response, nil))\n\t\t\t\treturn\n\t\t\t}\n", fail)
	if len(present) > 0 {
		fmt.Fprintf(b, "\t\t\tif %s && !yield(%s, nil) {\n\t\t\t\treturn\n\t\t\t}\n", strings.Join(present, " && "), value.expr)
	} else {
		fmt.Fprintf(b, "\t\t\tif !yield(%s, nil) {\n\t\t\t\treturn\n\t\t\t}\n", value.expr)
	}
	fmt.Fprintf(b, "\t\t\tif %s {\n\t\t\t\treturn\n\t\t\t}\n\t\t\tcursor = %s\n\t\t}\n\t}\n}\n\n", strings.Join(until, " || "), next.expr)
	return nil
}

// paginate is the closure of an x-oa-paginate step.
func (g *recipeGo) paginate(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	p := s.Paginate
	if s.WorkflowID != "" {
		return "", fmt.Errorf("x-oa-paginate repeats a call, not a workflow")
	}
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
	cursorGo, err := g.goT(cursorT)
	if err != nil {
		return "", err
	}
	var start json.RawMessage
	override := map[string]string{p.InputToken: "cursor"}
	for _, prm := range s.Parameters {
		if prm.Name == p.InputToken {
			start = prm.Value
		}
	}
	startExpr, err := g.paramValue(start, cursorT, cursorGo, sc)
	if err != nil {
		return "", fmt.Errorf("inputToken start: %w", err)
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, sc, override)
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	items, err := g.value(p.Items, page)
	if err != nil {
		return "", err
	}
	elem, ok := element(items.t)
	if !ok || len(items.guards) > 0 {
		return "", fmt.Errorf("x-oa-paginate items %s is not a present list", p.Items)
	}
	next, err := g.value(p.OutputToken, page)
	if err != nil {
		return "", err
	}
	if ng, _ := g.goT(next.t); ng != cursorGo || len(next.guards) > 0 {
		return "", fmt.Errorf("x-oa-paginate outputToken %s is not a present %s", p.OutputToken, cursorGo)
	}
	itemScope := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: page.response, item: &rval{expr: "item", t: elem}}
	var b strings.Builder
	ind := "\t\t\t\t\t"
	fmt.Fprintf(&b, "func() (string, error) {\n\t\t\t\tcursor := %s\n\t\t\t\tfor {\n", startExpr)
	fmt.Fprintf(&b, "%sresponse, err := %s.%s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n", ind, g.client(op), op.m.Name, strings.Join(args, ", "), ind, ind, ind)
	fmt.Fprintf(&b, "%s%s, %sOK = response, true\n", ind, respVar, respVar)
	pageOnly := func(c string) bool { return !strings.Contains(c, "$x-oa-item") }
	if err := g.checks(&b, s.SuccessCriteria, page, ind, pageOnly); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sfor _, item := range %s {\n", ind, items.expr)
	if p.Collect != nil {
		cv, err := g.value(p.Collect.Value, itemScope)
		if err != nil {
			return "", err
		}
		ct := rtype{list: &cv.t}
		cgt, err := g.goT(ct)
		if err != nil {
			return "", err
		}
		cname := goLocalName(s.StepID) + "Collected"
		fmt.Fprintf(hoisted, "\tvar %s %s\n\t_ = %s\n", cname, cgt, cname)
		guards := cv.guards
		if p.Collect.Where != "" {
			where, _, err := g.condition(p.Collect.Where, itemScope)
			if err != nil {
				return "", err
			}
			guards = append([]string{where}, guards...)
		}
		if len(guards) > 0 {
			fmt.Fprintf(&b, "%s\tif %s {\n%s\t\t%s = append(%s, %s)\n%s\t}\n", ind, strings.Join(guards, " && "), ind, cname, cname, cv.expr, ind)
		} else {
			fmt.Fprintf(&b, "%s\t%s = append(%s, %s)\n", ind, cname, cname, cv.expr)
		}
		itemScope.collected = &rval{expr: cname, t: ct}
	}
	until, _, err := g.condition(p.Until, itemScope)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s\tif %s {\n", ind, until)
	if err := g.checks(&b, s.SuccessCriteria, itemScope, ind+"\t\t", func(c string) bool { return !pageOnly(c) }); err != nil {
		return "", err
	}
	if err := g.setOutputs(&b, s, names, itemScope, outs, hoisted, ind+"\t\t"); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s\t\treturn \"\", nil\n%s\t}\n%s}\n", ind, ind, ind)
	if p.AtEnd != "" {
		end, _, err := g.condition(p.AtEnd, page)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%sif %s {\n%s\treturn %q, nil\n%s}\n", ind, end, ind, "the pages ended before "+p.Until, ind)
	}
	fmt.Fprintf(&b, "%scursor = %s\n\t\t\t\t}\n\t\t\t}", ind, next.expr)
	return b.String(), nil
}

// wait is the closure of an x-oa-wait step: the call repeats from the
// follow argument's start, each time after the cursor the last response
// named, until a response meets until.
func (g *recipeGo) wait(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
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
	cursorGo, err := g.goT(cursorT)
	if err != nil {
		return "", err
	}
	var start json.RawMessage
	for _, prm := range s.Parameters {
		if prm.Name == w.Follow {
			start = prm.Value
		}
	}
	startExpr, err := g.paramValue(start, cursorT, cursorGo, sc)
	if err != nil {
		return "", fmt.Errorf("follow start: %w", err)
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{w.Follow: "cursor"})
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	next, err := g.value(w.Next, page)
	if err != nil {
		return "", err
	}
	if ng, _ := g.goT(next.t); ng != cursorGo || len(next.guards) > 0 {
		return "", fmt.Errorf("x-oa-wait next %s is not a present %s", w.Next, cursorGo)
	}
	var any []string
	for _, c := range waitUntil(w.Until) {
		cond, _, err := g.condition(c, page)
		if err != nil {
			return "", err
		}
		any = append(any, "("+cond+")")
	}
	until := strings.Join(any, " || ")
	var b strings.Builder
	ind := "\t\t\t\t\t"
	fmt.Fprintf(&b, "func() (string, error) {\n\t\t\t\tcursor := %s\n\t\t\t\tfor {\n", startExpr)
	fmt.Fprintf(&b, "%sresponse, err := %s.%s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n", ind, g.client(op), op.m.Name, strings.Join(args, ", "), ind, ind, ind)
	fmt.Fprintf(&b, "%s%s, %sOK = response, true\n", ind, respVar, respVar)
	if err := g.checks(&b, s.SuccessCriteria, page, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sif %s {\n", ind, until)
	if err := g.setOutputs(&b, s, names, page, outs, hoisted, ind+"\t"); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%s\treturn \"\", nil\n%s}\n", ind, ind)
	fmt.Fprintf(&b, "%scursor = %s\n\t\t\t\t}\n\t\t\t}", ind, next.expr)
	return b.String(), nil
}

// copyRanges is the closure of an x-oa-copy step.
func (g *recipeGo) copyRanges(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	c := s.Copy
	sink, err := g.value(c.To, sc)
	if err != nil {
		return "", err
	}
	if gt, _ := g.goT(sink.t); gt != "io.Writer" {
		return "", fmt.Errorf("x-oa-copy to %s is no sink input", c.To)
	}
	var stride string
	for _, prm := range s.Parameters {
		if prm.Name == c.Length {
			stride, err = g.paramValue(prm.Value, builtin("i64"), "int64", sc)
			if err != nil {
				return "", fmt.Errorf("x-oa-copy length: %w", err)
			}
		}
	}
	if stride == "" {
		return "", fmt.Errorf("x-oa-copy length %s is no parameter of the step", c.Length)
	}
	parallel := "1"
	if c.Parallel != "" {
		p, err := g.value(c.Parallel, sc)
		if err != nil {
			return "", err
		}
		if gt, _ := g.goT(p.t); gt != "int64" {
			return "", fmt.Errorf("x-oa-copy parallel %s is not an integer", c.Parallel)
		}
		parallel = "int(" + p.expr + ")"
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, sc, map[string]string{c.Offset: "offset"})
	if err != nil {
		return "", err
	}
	page := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}}
	read := func(e, want string) (rval, error) {
		v, err := g.value(e, page)
		if err != nil {
			return v, err
		}
		if want != "" {
			if gt, _ := g.goT(v.t); gt != want {
				return v, fmt.Errorf("x-oa-copy %s is not %s", e, want)
			}
		}
		return v, nil
	}
	data, err := read(c.Data, "[]byte")
	if err != nil {
		return "", err
	}
	total, err := read(c.Total, "int64")
	if err != nil {
		return "", err
	}
	eof, err := read(c.EOF, "bool")
	if err != nil {
		return "", err
	}
	var guards []string
	for _, v := range []rval{data, total, eof} {
		for _, gd := range v.guards {
			if !slicesContains(guards, gd) {
				guards = append(guards, gd)
			}
		}
	}
	pinT, pinExpr := "bool", "true"
	if c.Pin != "" {
		pin, err := read(c.Pin, "")
		if err != nil {
			return "", err
		}
		if pinT, err = g.goT(pin.t); err != nil {
			return "", err
		}
		pinExpr = pin.expr
		for _, gd := range pin.guards {
			if !slicesContains(guards, gd) {
				guards = append(guards, gd)
			}
		}
	}
	g.used["sync"] = true
	g.used["io"] = true
	var b strings.Builder
	b.WriteString("func() (string, error) {\n")
	fmt.Fprintf(&b, "\t\t\t\tsink := %s\n\t\t\t\tif sink == nil {\n\t\t\t\t\treturn \"no writer receives the bytes\", nil\n\t\t\t\t}\n", sink.expr)
	fmt.Fprintf(&b, "\t\t\t\tstride := int64(%s)\n\t\t\t\twindow := %s\n\t\t\t\tif window < 1 {\n\t\t\t\t\twindow = 1\n\t\t\t\t}\n", stride, parallel)
	fmt.Fprintf(&b, "\t\t\t\tvar pinned %s\n\t\t\t\tvar total int64\n\t\t\t\tvar written int64\n\t\t\t\tfirst := true\n", pinT)
	fmt.Fprintf(&b, "\t\t\t\tread := func(ctx context.Context, offset int64) (%s, error) {\n\t\t\t\t\treturn %s.%s(%s)\n\t\t\t\t}\n",
		strings.TrimPrefix(mustGoT(g, respT), ""), g.client(op), op.m.Name, strings.Join(args, ", "))
	b.WriteString("\t\t\t\t// accept checks one range against the first and writes it.\n")
	fmt.Fprintf(&b, "\t\t\t\taccept := func(response %s) (bool, string, error) {\n", mustGoT(g, respT))
	fmt.Fprintf(&b, "\t\t\t\t\t%s, %sOK = response, true\n", respVar, respVar)
	var checks strings.Builder
	if err := g.checks(&checks, s.SuccessCriteria, page, "\t\t\t\t\t", func(string) bool { return true }); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "\t\t\t\t\tif cause, err := func() (string, error) {\n%s\t\t\t\t\t\treturn \"\", nil\n\t\t\t\t\t}(); cause != \"\" || err != nil {\n\t\t\t\t\t\treturn false, cause, err\n\t\t\t\t\t}\n", checks.String())
	if len(guards) > 0 {
		fmt.Fprintf(&b, "\t\t\t\t\tif !(%s) {\n\t\t\t\t\t\treturn false, \"the range carries no data\", nil\n\t\t\t\t\t}\n", strings.Join(guards, " && "))
	}
	fmt.Fprintf(&b, "\t\t\t\t\tif first {\n\t\t\t\t\t\tpinned, total, first = %s, %s, false\n\t\t\t\t\t} else if pinned != %s || total != %s {\n\t\t\t\t\t\treturn false, \"the result changed during the copy\", nil\n\t\t\t\t\t}\n", pinExpr, total.expr, pinExpr, total.expr)
	fmt.Fprintf(&b, "\t\t\t\t\tif err := ctx.Err(); err != nil {\n\t\t\t\t\t\treturn false, \"\", err\n\t\t\t\t\t}\n\t\t\t\t\tif data := %s; len(data) > 0 {\n", data.expr)
	b.WriteString("\t\t\t\t\t\tn, err := sink.Write(data)\n\t\t\t\t\t\tif n < 0 || n > len(data) {\n\t\t\t\t\t\t\treturn false, \"the writer returned an impossible byte count\", nil\n\t\t\t\t\t\t}\n\t\t\t\t\t\twritten += int64(n)\n\t\t\t\t\t\tif err == nil && n != len(data) {\n\t\t\t\t\t\t\terr = io.ErrShortWrite\n\t\t\t\t\t\t}\n\t\t\t\t\t\tif err != nil {\n\t\t\t\t\t\t\treturn false, \"\", err\n\t\t\t\t\t\t}\n\t\t\t\t\t}\n")
	fmt.Fprintf(&b, "\t\t\t\t\treturn %s, \"\", nil\n\t\t\t\t}\n", eof.expr)
	b.WriteString(`				type reply struct {
					offset   int64
					response chan error
					value    *` + mustGoT(g, respT) + `
				}
				done := func(eof bool) (string, error) {
`)
	sc.written = &rval{expr: "written", t: builtin("i64")}
	if err := g.setOutputs(&b, s, names, sc, outs, hoisted, "\t\t\t\t\t"); err != nil {
		return "", err
	}
	sc.written = nil
	b.WriteString(`					return "", nil
				}
				response, err := read(ctx, 0)
				if err != nil {
					return "", err
				}
				eof, cause, err := accept(response)
				if cause != "" || err != nil {
					return cause, err
				}
				if eof {
					return done(true)
				}
				reads, stop := context.WithCancel(ctx)
				var flight []reply
				var wg sync.WaitGroup
				defer func() {
					stop()
					wg.Wait()
				}()
				next := written
				for {
					for len(flight) < window && next < total {
						r := reply{offset: next, response: make(chan error, 1), value: new(` + mustGoT(g, respT) + `)}
						wg.Add(1)
						go func() {
							defer wg.Done()
							v, err := read(reads, r.offset)
							*r.value = v
							r.response <- err
						}()
						flight = append(flight, r)
						next += stride
					}
					if len(flight) == 0 {
						return "the result ended before its total", nil
					}
					r := flight[0]
					flight = flight[1:]
					if err := <-r.response; err != nil {
						return "", err
					}
					if r.offset != written {
						return "a range came out of order", nil
					}
					eof, cause, err := accept(*r.value)
					if cause != "" || err != nil {
						return cause, err
					}
					if eof {
						return done(true)
					}
					if written != r.offset+stride {
						// A short range moves every later offset.
						for _, dropped := range flight {
							<-dropped.response
						}
						flight = nil
						next = written
					}
				}
			}`)
	return b.String(), nil
}

func mustGoT(g *recipeGo, t rtype) string {
	s, err := g.goT(t)
	if err != nil {
		panic(err)
	}
	return s
}

func slicesContains(list []string, x string) bool {
	for _, y := range list {
		if y == x {
			return true
		}
	}
	return false
}

// each is the closure of an x-oa-each step. Over a list it runs the call once
// per element. Over a binary input with cut it reads at most cut bytes at a
// time into one buffer and runs the call once per piece, so the input is
// never held whole. Each call sees $x-oa-item and $x-oa-offset; the outputs
// read the last call's response.
func (g *recipeGo) each(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	e := s.Each
	if e.Parallel != "" {
		return "", fmt.Errorf("x-oa-each parallel runs a workflow step")
	}
	if e.CutEncoded == "call" {
		return g.eachCall(s, op, respT, respVar, sc, names, outs, hoisted)
	}
	items, err := g.value(e.Items, sc)
	if err != nil {
		return "", err
	}
	if items, err = g.among(e, items, sc); err != nil {
		return "", err
	}
	if len(items.guards) > 0 {
		return "", fmt.Errorf("x-oa-each items %s reads through an absent field", e.Items)
	}
	var b strings.Builder
	ind := "\t\t\t\t\t"
	run := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, offset: &rval{expr: "offset", t: builtin("i64")}}
	b.WriteString("func() (string, error) {\n\t\t\t\tvar offset int64\n")
	if e.Cut > 0 {
		if items.t.list != nil || items.t.src != nil || items.t.f.Type != "stream" {
			return "", fmt.Errorf("x-oa-each cut reads a binary input; %s is not one", e.Items)
		}
		run.item = &rval{expr: "item", t: builtin("binary")}
		fmt.Fprintf(&b, "\t\t\t\tpiece := make([]byte, %d)\n\t\t\t\tfor {\n", e.Cut)
		fmt.Fprintf(&b, "%sn, readErr := io.ReadFull(%s, piece)\n%sif n > 0 {\n", ind, items.expr, ind)
	} else {
		elem, ok := element(items.t)
		if !ok {
			return "", fmt.Errorf("x-oa-each items %s is not a list", e.Items)
		}
		run.item = &rval{expr: "item", t: elem}
		fmt.Fprintf(&b, "\t\t\t\tfor _, item := range %s {\n%s{\n", items.expr, ind)
	}
	in := ind + "\t"
	if e.Cut > 0 {
		fmt.Fprintf(&b, "%sitem := piece[:n]\n", in)
	}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, run, nil)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "%sresponse, err := %s.%s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n", in, g.client(op), op.m.Name, strings.Join(args, ", "), in, in, in)
	fmt.Fprintf(&b, "%s%s, %sOK = response, true\n", in, respVar, respVar)
	run.response = &rval{expr: "response", t: respT}
	if err := g.checks(&b, s.SuccessCriteria, run, in, func(string) bool { return true }); err != nil {
		return "", err
	}
	if e.Cut > 0 {
		fmt.Fprintf(&b, "%soffset += int64(n)\n%s}\n", in, ind)
		fmt.Fprintf(&b, "%sif readErr == io.EOF || readErr == io.ErrUnexpectedEOF {\n%s\tbreak\n%s}\n%sif readErr != nil {\n%s\treturn \"\", readErr\n%s}\n", ind, ind, ind, ind, ind, ind)
	} else {
		fmt.Fprintf(&b, "%soffset++\n%s}\n", in, ind)
	}
	b.WriteString("\t\t\t\t}\n")
	last := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: respVar, t: respT}}
	if err := g.setOutputs(&b, s, names, last, outs, hoisted, "\t\t\t\t"); err != nil {
		return "", err
	}
	b.WriteString("\t\t\t\treturn \"\", nil\n\t\t\t}")
	return b.String(), nil
}

// callFlow is the closure of a step that calls another workflow of the file
// with the step's parameters as its inputs. The step reads the workflow's
// outputs as $outputs.<name>.
func (g *recipeGo) callFlow(s *recipeStep, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
	callee, owner, src, err := g.callee(s.WorkflowID)
	if err != nil {
		return "", err
	}
	if src == "" {
		if err := g.ensure(s.WorkflowID); err != nil {
			return "", err
		}
	}
	ops, err := owner.services(callee)
	if err != nil {
		return "", err
	}
	var transports []string
	for _, op := range ops {
		transports = append(transports, transportName(op.svc))
	}
	name := goName(callee.WorkflowID)
	qual := name
	if src != "" {
		qual = src + "." + name
		g.imports[src] = true
	}
	ind := "\t\t\t\t"
	scope := sc
	var b strings.Builder
	b.WriteString("func() (string, error) {\n")
	if s.Each != nil {
		items, err := g.value(s.Each.Items, sc)
		if err != nil {
			return "", err
		}
		if items, err = g.among(s.Each, items, sc); err != nil {
			return "", err
		}
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each items %s is not a present list", s.Each.Items)
		}
		parallel := "1"
		switch p := s.Each.Parallel; {
		case p == "":
		case strings.HasPrefix(p, "$"):
			v, err := g.value(p, sc)
			if err != nil || v.t.f.Type != "i64" || len(v.guards) > 0 {
				return "", fmt.Errorf("x-oa-each parallel %s is no integer input", p)
			}
			parallel = "max(1, int(" + v.expr + "))"
		default:
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 {
				return "", fmt.Errorf("x-oa-each parallel %q is a positive integer or an integer input", p)
			}
			parallel = p
		}
		g.used["sync"] = true
		scope = &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, item: &rval{expr: "item", t: elem}, offset: &rval{expr: "offset", t: builtin("i64")}}
		fmt.Fprintf(&b, "%sall := %s\n%svar mu sync.Mutex\n%svar wg sync.WaitGroup\n%sfirstCause, firstErr := \"\", error(nil)\n%sslots := make(chan struct{}, %s)\n", ind, items.expr, ind, ind, ind, ind, parallel)
		fmt.Fprintf(&b, "%sfor at, item := range all {\n%s\tslots <- struct{}{}\n%s\tmu.Lock()\n%s\tstop := firstCause != \"\" || firstErr != nil\n%s\tmu.Unlock()\n%s\tif stop {\n%s\t\t<-slots\n%s\t\tbreak\n%s\t}\n%s\toffset := int64(at)\n%s\t_, _ = offset, item\n%s\twg.Add(1)\n%s\tgo func() {\n%s\t\tdefer wg.Done()\n%s\t\tdefer func() { <-slots }()\n%s\t\tcause, err := func() (string, error) {\n",
			ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind, ind)
		ind += "\t\t\t"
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
		t, err := g.schemaType(prop, name+goName(p.Name))
		if err != nil {
			return "", err
		}
		gt, err := g.goT(t)
		if err != nil {
			return "", err
		}
		expr, err := g.paramValue(p.Value, t, gt, scope)
		if err != nil {
			return "", fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		fields = append(fields, goName(p.Name)+": "+expr)
	}
	sort.Strings(fields)
	args := append([]string{"ctx"}, transports...)
	args = append(args, qual+"Input{"+strings.Join(fields, ", ")+"}")
	fmt.Fprintf(&b, "%sresult, err := %s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n%s_ = result\n",
		ind, qual, strings.Join(args, ", "), ind, ind, ind, ind)
	scope.outputs = map[string]rval{}
	for n, t := range owner.outTypes[callee.WorkflowID] {
		scope.outputs[n] = rval{expr: "result." + goName(n), t: t}
	}
	if err := g.checks(&b, s.SuccessCriteria, scope, ind, func(string) bool { return true }); err != nil {
		return "", err
	}
	if s.Each != nil {
		o := "\t\t\t\t"
		fmt.Fprintf(&b, "%sreturn \"\", nil\n%s\t\t}()\n%s\t\tif cause != \"\" || err != nil {\n%s\t\t\tmu.Lock()\n%s\t\t\tif firstCause == \"\" && firstErr == nil {\n%s\t\t\t\tfirstCause, firstErr = cause, err\n%s\t\t\t}\n%s\t\t\tmu.Unlock()\n%s\t\t}\n%s\t}()\n%s}\n%swg.Wait()\n%sreturn firstCause, firstErr\n\t\t\t}",
			ind, o, o, o, o, o, o, o, o, o, o, o, o)
		return b.String(), nil
	}
	if err := g.setOutputs(&b, s, names, scope, outs, hoisted, ind); err != nil {
		return "", err
	}
	b.WriteString(ind + "return \"\", nil\n\t\t\t}")
	return b.String(), nil
}

// among keeps the items whose member named by e.Among holds a value of the
// list expression it names; with no among it returns items.
func (g *recipeGo) among(e *recipeEach, items rval, sc *recipeScope) (rval, error) {
	for member, listExpr := range e.Among {
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return rval{}, fmt.Errorf("x-oa-each among: items %s is not a present list", e.Items)
		}
		m, err := g.walk(rval{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return rval{}, fmt.Errorf("x-oa-each among: %w", err)
		}
		values, err := g.value(listExpr, sc)
		if err != nil {
			return rval{}, err
		}
		vt, ok := element(values.t)
		if !ok || len(values.guards) > 0 {
			return rval{}, fmt.Errorf("x-oa-each among: %s is not a present list", listExpr)
		}
		mt, err := g.goT(m.t)
		if err != nil {
			return rval{}, err
		}
		if vg, err := g.goT(vt); err != nil || vg != mt {
			return rval{}, fmt.Errorf("x-oa-each among: %s holds no values of member %s", listExpr, member)
		}
		et, err := g.goT(items.t)
		if err != nil {
			return rval{}, err
		}
		expr := fmt.Sprintf("func() %s { keep := map[%s]bool{}; for _, v := range %s { keep[v] = true }; var out %s; for _, x := range %s { if keep[%s] { out = append(out, x) } }; return out }()",
			et, mt, values.expr, et, items.expr, m.expr)
		return rval{expr: expr, t: items.t, pointer: items.pointer}, nil
	}
	return items, nil
}

// eachCall is the closure of an x-oa-each step with cutEncoded call. The run
// goes either to the parameter whose value is $x-oa-item, or, when items is
// one list field of a record parameter, into that field. The walk groups
// consecutive items into runs, each the longest whose request encodes within
// one frame and within the field's declared length, and calls once per run;
// an item that fails alone is a run of its own. A list output joins the
// runs' lists, an integer output sums them, an output named in perRun is the
// list of every run's value, and any other output is the first run's.
func (g *recipeGo) eachCall(s *recipeStep, op recipeOp, respT rtype, respVar string, sc *recipeScope, names []string, outs map[string]rval, hoisted *strings.Builder) (string, error) {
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
	ind := "\t\t\t\t"
	in := ind + "\t"
	g.used["frame"] = true
	var itemsT rtype
	var override map[string]string
	var setRun string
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
		items, err := g.value(e.Items, sc)
		if err != nil {
			return "", err
		}
		if items, err = g.among(e, items, sc); err != nil {
			return "", err
		}
		elem, ok := element(items.t)
		if !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is not a present list", e.Items)
		}
		if elem.f.Type != "string" && elem.f.Type != "binary" || elem.list != nil || elem.obj != nil {
			return "", fmt.Errorf("x-oa-each cutEncoded call: a run bound to $x-oa-item is a list of strings or binaries")
		}
		itemGo, err := g.goT(items.t)
		if err != nil {
			return "", err
		}
		argGo, err := g.goT(rtype{src: op.src, f: *arg})
		if err != nil {
			return "", err
		}
		if argGo != itemGo {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is %s; %s is %s", e.Items, itemGo, bound, argGo)
		}
		itemsT = items.t
		g.used["listBytes"] = true
		fmt.Fprintf(&b, "func() (string, error) {\n%sall := %s\n", ind, items.expr)
		fmt.Fprintf(&b, "%sfits := func(run %s) bool {\n%s\treturn %s && listEncodedBytes(run) <= frameBytes\n%s}\n", ind, itemGo, ind, limitTest(*arg), ind)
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
		argGo, err := g.goT(argT)
		if err != nil {
			return "", err
		}
		if op.src.def.Struct(arg.Type) == nil || strings.HasPrefix(argGo, "*") {
			return "", fmt.Errorf("x-oa-each cutEncoded call: %s is not a record value", param)
		}
		var raw json.RawMessage
		for _, p := range s.Parameters {
			if p.Name == param {
				raw = p.Value
			}
		}
		whole, err := g.paramValue(raw, argT, argGo, sc)
		if err != nil {
			return "", err
		}
		items, err := g.walk(rval{expr: "whole", t: argT}, "/"+field)
		if err != nil {
			return "", err
		}
		if _, ok := element(items.t); !ok || len(items.guards) > 0 {
			return "", fmt.Errorf("x-oa-each cutEncoded call: items %s is not a present list", e.Items)
		}
		itemGo, err := g.goT(items.t)
		if err != nil {
			return "", err
		}
		itemsT = items.t
		g.imports[op.src.name] = true
		encode := op.src.name + ".Encode" + goName(arg.Type)
		goField := goName(field)
		fmt.Fprintf(&b, "func() (string, error) {\n%swhole := %s\n%sall := whole.%s\n", ind, whole, ind, goField)
		fmt.Fprintf(&b, "%sfits := func(run %s) bool {\n%s\tprobe := whole\n%s\tprobe.%s = run\n%s\treturn %s && encodedWithin(func() []byte { return %s(&probe) }, frameBytes)\n%s}\n", ind, itemGo, ind, ind, goField, ind, limitTest(items.t.f), encode, ind)
		override = map[string]string{param: "request"}
		setRun = fmt.Sprintf("%srequest := whole\n%srequest.%s = item\n", in, in, goField)
	}
	run := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, offset: &rval{expr: "offset", t: builtin("i64")}, item: &rval{expr: "item", t: itemsT}}
	args, err := g.args(s.StepID, op.m, op.src, s.Parameters, run, override)
	if err != nil {
		return "", err
	}
	perRun := map[string]bool{}
	for _, n := range e.PerRun {
		perRun[n] = true
	}
	// The outputs start empty: a retry runs every call again.
	type acc struct{ name, kind, elemGo string }
	var accs []acc
	for _, n := range names {
		probe := &recipeScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, response: &rval{expr: "response", t: respT}, item: run.item, offset: run.offset}
		v, err := g.value(s.Outputs[n], probe)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		gt, err := g.goT(v.t)
		if err != nil {
			return "", err
		}
		name := stepVar(s.StepID, n)
		kind, t := "first", v.t
		switch {
		case perRun[n]:
			kind, t = "each", rtype{list: &v.t}
		case func() bool { _, l := element(v.t); return l && !strings.HasPrefix(gt, "*") }():
			kind = "join"
		case gt == "int64" || gt == "int32":
			kind = "sum"
		}
		tg, err := g.goT(t)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hoisted, "\tvar %s %s\n\t_ = %s\n", name, tg, name)
		fmt.Fprintf(&b, "%s%s = *new(%s)\n", ind, name, tg)
		accs = append(accs, acc{name, kind, gt})
		outs[n] = rval{expr: name, t: t}
	}
	fmt.Fprintf(&b, "%svar offset int64\n%s_ = offset\n%sfor start := 0; start < len(all); {\n", ind, ind, ind)
	fmt.Fprintf(&b, "%send := start + 1\n%sfor end < len(all) && fits(all[start:end+1]) {\n%s\tend++\n%s}\n", in, in, in, in)
	fmt.Fprintf(&b, "%sitem := all[start:end]\n%s_ = item\n%s", in, in, setRun)
	fmt.Fprintf(&b, "%sresponse, err := %s.%s(%s)\n%sif err != nil {\n%s\treturn \"\", err\n%s}\n", in, g.client(op), op.m.Name, strings.Join(args, ", "), in, in, in)
	fmt.Fprintf(&b, "%s%s, %sOK = response, true\n", in, respVar, respVar)
	run.response = &rval{expr: "response", t: respT}
	if err := g.checks(&b, s.SuccessCriteria, run, in, func(string) bool { return true }); err != nil {
		return "", err
	}
	for i, n := range names {
		v, err := g.value(s.Outputs[n], run)
		if err != nil {
			return "", err
		}
		a := accs[i]
		set := ""
		switch a.kind {
		case "join":
			set = a.name + " = append(" + a.name + ", " + v.expr + "...)"
		case "sum":
			set = a.name + " += " + v.expr
		case "each":
			if len(v.guards) > 0 {
				fmt.Fprintf(&b, "%sif %s {\n%s\t%s = append(%s, %s)\n%s} else {\n%s\t%s = append(%s, *new(%s))\n%s}\n", in, strings.Join(v.guards, " && "), in, a.name, a.name, v.expr, in, in, a.name, a.name, a.elemGo, in)
			} else {
				fmt.Fprintf(&b, "%s%s = append(%s, %s)\n", in, a.name, a.name, v.expr)
			}
			continue
		default:
			set = "if start == 0 { " + a.name + " = " + v.expr + " }"
		}
		if len(v.guards) > 0 {
			fmt.Fprintf(&b, "%sif %s {\n%s\t%s\n%s}\n", in, strings.Join(v.guards, " && "), in, set, in)
		} else {
			fmt.Fprintf(&b, "%s%s\n", in, set)
		}
	}
	fmt.Fprintf(&b, "%soffset += int64(end - start)\n%sstart = end\n%s}\n", in, in, ind)
	b.WriteString(ind + "return \"\", nil\n\t\t\t}")
	return b.String(), nil
}

// limitTest is the Go test that a run named run keeps within the most
// elements f declares.
func limitTest(f Field) string {
	if n := listLimit(f); n > 0 {
		return "len(run) <= " + strconv.Itoa(n)
	}
	return "true"
}
