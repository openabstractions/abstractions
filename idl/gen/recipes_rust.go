package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The Rust backend of short calls. Each workflow becomes one function
//
//	pub fn <workflow><T: ScopedTransport>(<service>: &T, ..., input: <Workflow>Input) -> Result<<Workflow>Output, StepError<T::Error>>
//
// that runs its steps through the generated clients of its one Thrift source
// over call_scope(), so the whole call waits on the caller's one budget. A
// step that fails returns a StepError naming the workflow, the step, the
// operation and the step's own cause. The cancels of the steps that
// succeeded run, on the transports as the caller gave them, before the error
// returns.

type recipeRust struct {
	g     *recipeGo
	src   *recipeSrc
	crate string
}

// rsVal is a Rust expression of type Option<&T> over the step's locals, its
// type, the pointer that names it in a cause, and the expression of the
// record that holds its last field.
type rsVal struct {
	expr, pointer, parent string
	t, parentT            rtype
	// direct is the value as a place of type T when it is always present.
	direct string
}

// rsOut is one stored step output: its local, its type, and whether the
// local is an Option the reader sees through. held is a record the local
// holds as an Option until its step sets it.
type rsOut struct {
	local string
	t     rtype
	opt   bool
	held  bool
}

type rsScope struct {
	flow      *recipeWorkflow
	inputs    map[string]rtype
	steps     map[string]map[string]rsOut
	response  string
	respT     *rtype
	item      *rtype
	collected *rsOut
	// written is the local of a copy's bytes written, for $x-oa-written.
	written string
}

var rsBareType = regexp.MustCompile(`(^|[<, ])([A-Z][A-Za-z0-9_]*)`)

// rsT is a type's Rust spelling in the generated crate.
func (r *recipeRust) rsT(t rtype) (string, error) {
	if t.list != nil {
		e, err := r.rsT(*t.list)
		return "::std::vec::Vec<" + e + ">", err
	}
	if t.obj != nil {
		return "", fmt.Errorf("an object input is not generated for Rust")
	}
	if t.src == nil {
		switch t.f.Type {
		case "string":
			return "::std::string::String", nil
		case "i64":
			return "i64", nil
		case "bool":
			return "bool", nil
		case "binary":
			return "::std::vec::Vec<u8>", nil
		}
		return "", fmt.Errorf("no Rust type for %s", t.f.Type)
	}
	if t.src != r.src {
		return "", fmt.Errorf("the Rust backend reads one Thrift source; %s is of %s", t.f.Type, t.src.name)
	}
	return rsBareType.ReplaceAllString(rsType(t.src.def, t.f), "${1}"+t.src.name+"::${2}"), nil
}

// optional reports whether a value of type t is an Option in Rust.
func (r *recipeRust) optional(t rtype) bool {
	return t.src != nil && t.list == nil && rsOptional(t.src.def, t.f)
}

// inner is the Rust type of the value an expression of type t refers to:
// the Option's content for an optional field.
func (r *recipeRust) inner(t rtype) (string, error) {
	if r.optional(t) {
		f := t.f
		if scalarAbsent(f) || rsClosedEnum(f) || enumAbsent(f) || f.Type == "binary" {
			f.Omit = "never"
			if enumAbsent(t.f) {
				return "::std::string::String", nil
			}
		} else {
			f.Omit = ""
		}
		return r.rsT(rtype{src: t.src, f: f})
	}
	return r.rsT(t)
}

func (r *recipeRust) walk(v rsVal, pointer string) (rsVal, error) {
	if pointer == "" {
		return v, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return rsVal{}, fmt.Errorf("JSON pointer %q must start with /", pointer)
	}
	for _, seg := range strings.Split(pointer[1:], "/") {
		if v.t.src == nil || v.t.list != nil || v.t.obj != nil {
			return rsVal{}, fmt.Errorf("%s: %s is not a record", pointer, v.expr)
		}
		st := v.t.src.def.Struct(v.t.f.Type)
		if st == nil || len(st.Fields) == 0 {
			return rsVal{}, fmt.Errorf("%s: %s is not a record of its source", pointer, v.t.f.Type)
		}
		var field *Field
		for i := range st.Fields {
			if st.Fields[i].Name == seg {
				field = &st.Fields[i]
			}
		}
		if field == nil {
			return rsVal{}, fmt.Errorf("%s: record %s has no field %s", pointer, st.Name, seg)
		}
		t := rtype{src: v.t.src, f: *field}
		expr := v.expr + ".map(|v| &v." + field.Ident("rust") + ")"
		direct := ""
		if v.direct != "" {
			// A field of the borrowed item reads through auto-deref.
			direct = v.direct + "." + field.Ident("rust")
			if v.direct == "(*item)" {
				direct = "item." + field.Ident("rust")
			}
		}
		if r.optional(t) {
			expr, direct = v.expr+".and_then(|v| v."+field.Ident("rust")+".as_ref())", ""
		}
		v = rsVal{expr: expr, pointer: v.pointer + "/" + seg, parent: v.expr, parentT: v.t, t: t, direct: direct}
	}
	return v, nil
}

func (r *recipeRust) value(e string, sc *rsScope) (rsVal, error) {
	if _, _, ok := splitStar(e); ok {
		return rsVal{}, fmt.Errorf("%s: a [*] path is not generated for Rust", e)
	}
	head, pointer, _ := strings.Cut(e, "#")
	var v rsVal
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
			return rsVal{}, fmt.Errorf("%s: workflow %s has no input %s", e, sc.flow.WorkflowID, name)
		}
		v = rsVal{expr: "Some(&input." + snakeName(name) + ")", t: t, direct: "input." + snakeName(name)}
	case strings.HasPrefix(head, "$steps."):
		step, out, ok := strings.Cut(strings.TrimPrefix(head, "$steps."), ".outputs.")
		if !ok {
			return rsVal{}, fmt.Errorf("%s: write $steps.<stepId>.outputs.<name>", e)
		}
		outs, known := sc.steps[step]
		if !known {
			return rsVal{}, fmt.Errorf("%s: step %s comes later or does not exist", e, step)
		}
		o, known := outs[out]
		if !known {
			return rsVal{}, fmt.Errorf("%s: step %s has no output %s", e, step, out)
		}
		v = o.read()
	case head == "$response.body":
		if sc.respT == nil {
			return rsVal{}, fmt.Errorf("%s: no response here", e)
		}
		v = rsVal{expr: sc.response, t: *sc.respT}
		if sc.response == "Some(&response)" {
			v.direct = "response"
		}
	case head == "$x-oa-item":
		if sc.item == nil {
			return rsVal{}, fmt.Errorf("%s: only x-oa-paginate's until, collect and outputs read the item in Rust", e)
		}
		v = rsVal{expr: "Some(item)", t: *sc.item, direct: "(*item)"}
	case head == "$x-oa-written":
		if sc.written == "" {
			return rsVal{}, fmt.Errorf("%s: only the outputs of a step with x-oa-copy read it", e)
		}
		v = rsVal{expr: "Some(&" + sc.written + ")", t: builtin("i64"), direct: sc.written}
	case head == "$x-oa-collected":
		if sc.collected == nil {
			return rsVal{}, fmt.Errorf("%s: only a step with x-oa-paginate collect reads it", e)
		}
		v = sc.collected.read()
	default:
		return rsVal{}, fmt.Errorf("%s is not a runtime expression the Rust backend reads", e)
	}
	v.pointer = head
	return r.walk(v, pointer)
}

func (o rsOut) read() rsVal {
	if o.held {
		return rsVal{expr: o.local + ".as_ref()", t: o.t, direct: "(*" + o.local + ".as_ref().expect(\"a step sets its outputs before they are read\"))"}
	}
	if o.opt {
		return rsVal{expr: o.local + ".as_ref()", t: o.t}
	}
	return rsVal{expr: "Some(&" + o.local + ")", t: o.t, direct: o.local}
}

// literal is a value of type t compared through a reference v.
func (r *recipeRust) literal(t rtype, raw string) (string, error) {
	if t.src != nil && t.f.EnumType != nil && !t.f.EnumList {
		word := strings.Trim(raw, "'")
		for _, m := range t.f.EnumType.Members {
			if m.Name == word {
				if rsClosedEnum(t.f) {
					return "*v == " + t.src.name + "::" + rsEnumName(t.f.EnumType) + "::" + upperCamelName(m.Name), nil
				}
				return "v.as_str() == " + strconv.Quote(word), nil
			}
		}
		return "", fmt.Errorf("%s has no member %s", t.f.EnumType.Name, raw)
	}
	switch t.f.Type {
	case "bool":
		if raw == "true" || raw == "false" {
			return "*v == " + raw, nil
		}
	case "i64", "i32":
		if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return "*v == " + raw, nil
		}
	case "string":
		if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
			return "v.as_str() == " + strconv.Quote(raw[1:len(raw)-1]), nil
		}
	}
	return "", fmt.Errorf("%s is no literal of type %s", raw, t.f.Type)
}

// textOf is the closure that words a value of type t for a cause.
func (r *recipeRust) textOf(t rtype) string {
	if t.src != nil && rsClosedEnum(t.f) {
		return "|v| v.as_str().to_string()"
	}
	return "|v| v.to_string()"
}

// condition is a condition as a Rust boolean and the expression of the cause
// it gives when false: alternatives joined by " || " hold when any holds, and
// the cause is the first alternative's.
func (r *recipeRust) condition(c string, sc *rsScope) (string, string, error) {
	alts := alternatives(c)
	if len(alts) == 1 {
		return r.simple(alts[0], sc)
	}
	var parts []string
	first := ""
	for i, a := range alts {
		cond, cause, err := r.simple(a, sc)
		if err != nil {
			return "", "", err
		}
		if i == 0 {
			first = cause
		}
		parts = append(parts, "("+cond+")")
	}
	return strings.Join(parts, " || "), first, nil
}

// simple is one simple condition as a Rust boolean and its cause.
func (r *recipeRust) simple(c string, sc *rsScope) (string, string, error) {
	c = strings.TrimSpace(c)
	op, left, right := "", c, ""
	for _, o := range []string{"==", "!="} {
		if l, rr, ok := strings.Cut(c, " "+o+" "); ok {
			op, left, right = o, strings.TrimSpace(l), strings.TrimSpace(rr)
		}
	}
	negate := false
	if op == "" && strings.HasPrefix(left, "!") {
		negate, left = true, left[1:]
	}
	v, err := r.value(left, sc)
	if err != nil {
		return "", "", err
	}
	var cond string
	if right == "null" {
		cond = v.expr + ".is_none()"
		if op == "!=" {
			cond = v.expr + ".is_some()"
		}
	} else if op == "" {
		if v.t.f.Type != "bool" {
			return "", "", fmt.Errorf("%s: a condition without == or != reads a bool", c)
		}
		cond = v.expr + ".is_some_and(|v| *v)"
		if negate {
			cond = v.expr + ".is_some_and(|v| !*v)"
		}
	} else {
		test, err := r.literal(v.t, right)
		if strings.HasPrefix(right, "$") {
			var o rsVal
			if o, err = r.value(right, sc); err == nil && o.t.f.Type != v.t.f.Type {
				err = fmt.Errorf("%s is no value of type %s", right, v.t.f.Type)
			}
			test = "Some(v) == " + o.expr
		}
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", c, err)
		}
		cond = v.expr + ".is_some_and(|v| " + test + ")"
		if op == "!=" {
			cond = "!" + cond
		}
	}
	reason := "::std::string::String::new()"
	if v.parent != "" && v.parentT.src != nil {
		if st := v.parentT.src.def.Struct(v.parentT.f.Type); st != nil {
			for _, f := range st.Fields {
				if (f.Name == "reason" || f.Name == "cause") && f.Type == "string" && f.Omit != "absent" {
					reason = v.parent + ".map(|p| p." + f.Ident("rust") + ".clone()).unwrap_or_default()"
				}
			}
		}
	}
	cause := fmt.Sprintf("cause(%q, %s.map(%s), %s)", strings.TrimPrefix(v.pointer, "$"), v.expr, r.textOf(v.t), reason)
	return cond, cause, nil
}

// owned is a value read as the owned type want.
func (r *recipeRust) owned(v rsVal, want rtype) (string, error) {
	wt, err := r.rsT(want)
	if err != nil {
		return "", err
	}
	vt, err := r.inner(v.t)
	if err != nil {
		return "", err
	}
	if r.optional(want) {
		wi, err := r.inner(want)
		if err != nil {
			return "", err
		}
		if wi != vt {
			return "", fmt.Errorf("%s is %s; the argument is %s", v.pointer, vt, wt)
		}
		return v.expr + ".cloned()", nil
	}
	if wt != vt {
		return "", fmt.Errorf("%s is %s; the argument is %s", v.pointer, vt, wt)
	}
	return r.take(v), nil
}

// copied reports whether a value of type t is Copy in Rust: a number, a
// bool or a closed enum.
func (r *recipeRust) copied(t rtype) bool {
	if t.list != nil || t.obj != nil || r.optional(t) {
		return false
	}
	if t.src != nil && rsClosedEnum(t.f) {
		return true
	}
	return t.f.Type == "i64" || t.f.Type == "i32" || t.f.Type == "bool"
}

// take is an always present value as an owned copy.
func (r *recipeRust) take(v rsVal) string {
	if v.direct != "" && r.copied(v.t) {
		return v.direct
	}
	if v.direct != "" {
		return v.direct + ".clone()"
	}
	return v.expr + ".cloned().unwrap_or_default()"
}

func (r *recipeRust) param(raw json.RawMessage, want rtype, sc *rsScope) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(s, "$") {
		v, err := r.value(s, sc)
		if err != nil {
			return "", err
		}
		return r.owned(v, want)
	}
	var lit any
	if err := json.Unmarshal(raw, &lit); err != nil {
		return "", err
	}
	switch l := lit.(type) {
	case string:
		if want.f.EnumType != nil && rsClosedEnum(want.f) {
			for _, m := range want.f.EnumType.Members {
				if m.Name == l {
					return want.src.name + "::" + rsEnumName(want.f.EnumType) + "::" + upperCamelName(m.Name), nil
				}
			}
			return "", fmt.Errorf("%s has no member %s", want.f.EnumType.Name, l)
		}
		if want.f.Type == "string" {
			return strconv.Quote(l) + ".into()", nil
		}
	case float64:
		if want.f.Type == "i64" || want.f.Type == "i32" {
			return strconv.FormatInt(int64(l), 10) + want.f.Type, nil
		}
	case bool:
		if want.f.Type == "bool" {
			return strconv.FormatBool(l), nil
		}
	}
	return "", fmt.Errorf("literal %s does not fit %s", raw, want.f.Type)
}

// args is a call's arguments in the method's order, each bound to a local
// a<i> before the call.
func (r *recipeRust) args(where string, m Method, params []recipeParam, sc *rsScope, override map[string]string) ([]string, error) {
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
		expr, err := r.param(raw, rtype{src: r.src, f: a}, sc)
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

// call binds the arguments and calls the step's client; a failed call
// breaks 'step.
func (r *recipeRust) call(b *strings.Builder, op recipeOp, args []string, ind string, mut int, pre string) {
	var names []string
	for i, a := range args {
		m := ""
		if i == mut {
			m = "mut "
		}
		fmt.Fprintf(b, "%slet %sa%d = %s;\n", ind, m, i, a)
		names = append(names, "a"+strconv.Itoa(i))
	}
	b.WriteString(pre)
	fmt.Fprintf(b, "%slet response = match %s_client.%s(%s) {\n%s    Ok(response) => response,\n%s    Err(error) => break 'step Err(error),\n%s};\n",
		ind, snakeName(op.svc.Name), snakeName(op.m.Name), strings.Join(names, ", "), ind, ind, ind)
}

func (r *recipeRust) checks(b *strings.Builder, cs []recipeCriterion, sc *rsScope, ind string, keep func(string) bool) error {
	for _, c := range cs {
		if !keep(c.Condition) {
			continue
		}
		cond, cause, err := r.condition(c.Condition, sc)
		if err != nil {
			return err
		}
		if c.Cause != "" {
			cause = strconv.Quote(c.Cause) + ".to_string()"
		}
		fmt.Fprintf(b, "%sif !(%s) {\n%s    break 'step Ok(%s);\n%s}\n", ind, cond, ind, cause, ind)
	}
	return nil
}

// store is one output written into its local; the local is declared in decl.
func (r *recipeRust) store(b, decl *strings.Builder, local string, v rsVal, ind string) (rsOut, error) {
	if v.t.list != nil {
		t, err := r.rsT(v.t)
		if err != nil {
			return rsOut{}, err
		}
		fmt.Fprintf(decl, "    let mut %s: %s = ::std::vec::Vec::new();\n", local, t)
		fmt.Fprintf(b, "%s%s = %s;\n", ind, local, r.take(v))
		return rsOut{local: local, t: v.t}, nil
	}
	if r.optional(v.t) {
		t, err := r.rsT(v.t)
		if err != nil {
			return rsOut{}, err
		}
		fmt.Fprintf(decl, "    let mut %s: %s = None;\n", local, t)
		fmt.Fprintf(b, "%s%s = %s.cloned();\n", ind, local, v.expr)
		return rsOut{local: local, t: v.t, opt: true}, nil
	}
	t, err := r.rsT(v.t)
	if err != nil {
		return rsOut{}, err
	}
	if v.t.src != nil {
		fmt.Fprintf(decl, "    let mut %s: Option<%s> = None;\n", local, t)
		fmt.Fprintf(b, "%s%s = Some(%s);\n", ind, local, r.take(v))
		return rsOut{local: local, t: v.t, held: true}, nil
	}
	fmt.Fprintf(decl, "    let mut %s: %s = ::std::default::Default::default();\n", local, t)
	fmt.Fprintf(b, "%s%s = %s;\n", ind, local, r.take(v))
	return rsOut{local: local, t: v.t}, nil
}

func (r *recipeRust) outputs(b, decl *strings.Builder, s *recipeStep, sc *rsScope, ind string) (map[string]rsOut, error) {
	names := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	outs := map[string]rsOut{}
	for _, n := range names {
		v, err := r.value(s.Outputs[n], sc)
		if err != nil {
			return nil, fmt.Errorf("output %s: %w", n, err)
		}
		o, err := r.store(b, decl, snakeName(s.StepID)+"_"+snakeName(n), v, ind)
		if err != nil {
			return nil, err
		}
		outs[n] = o
	}
	return outs, nil
}

// step writes one step's arm of the workflow's match.
func (r *recipeRust) step(w *recipeWorkflow, i int, s *recipeStep, sc *rsScope, decl *strings.Builder) (string, map[string]rsOut, error) {
	if s.Submit != nil || s.Wait != nil {
		return "", nil, fmt.Errorf("x-oa-submit and x-oa-wait without yield are not generated for Rust")
	}
	if s.Include != nil && (s.Paginate != nil || s.Copy != nil) {
		return "", nil, fmt.Errorf("x-oa-include goes on a step that calls once")
	}
	if s.WorkflowID != "" || s.Each != nil {
		return "", nil, fmt.Errorf("a workflow step and x-oa-each are not generated for Rust; leave the workflow out with --workflows")
	}
	op, err := resolveRecipeOp(r.g.srcs, s.OperationID)
	if err != nil {
		return "", nil, err
	}
	if op.src != r.src {
		return "", nil, fmt.Errorf("the Rust backend reads one Thrift source; %s is of %s", s.OperationID, op.src.name)
	}
	respT := rtype{src: op.src, f: op.m.Result}
	respRs, err := r.rsT(respT)
	if err != nil {
		return "", nil, err
	}
	respLocal := snakeName(s.StepID) + "_response"
	actions := len(s.OnSuccess) > 0 || len(s.OnFailure) > 0
	if actions {
		fmt.Fprintf(decl, "    let mut %s: Option<%s> = None;\n", respLocal, respRs)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "            %d => {\n", i)
	fmt.Fprintf(&b, "                let outcome: ::std::result::Result<::std::string::String, %s::CallError<T::Error>> = 'step: {\n", r.src.name)
	ind := "                    "
	page := &rsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: "Some(&response)", respT: &respT}
	keepResponse := func(ind string) {
		if actions {
			fmt.Fprintf(&b, "%s%s = Some(response.clone());\n", ind, respLocal)
		}
	}
	var outs map[string]rsOut
	if pg := s.Paginate; pg != nil {
		var start json.RawMessage
		var cursorArg *Field
		for k := range op.m.Args {
			if op.m.Args[k].Name == pg.InputToken {
				cursorArg = &op.m.Args[k]
			}
		}
		if cursorArg == nil {
			return "", nil, fmt.Errorf("x-oa-paginate inputToken %s is no argument of %s", pg.InputToken, op.m.Name)
		}
		for _, prm := range s.Parameters {
			if prm.Name == pg.InputToken {
				start = prm.Value
			}
		}
		cursorT := rtype{src: op.src, f: *cursorArg}
		startExpr, err := r.param(start, cursorT, sc)
		if err != nil {
			return "", nil, fmt.Errorf("inputToken start: %w", err)
		}
		args, err := r.args(s.StepID, op.m, s.Parameters, sc, map[string]string{pg.InputToken: "cursor"})
		if err != nil {
			return "", nil, err
		}
		items, err := r.value(pg.Items, page)
		if err != nil {
			return "", nil, err
		}
		elem, ok := element(items.t)
		if !ok {
			return "", nil, fmt.Errorf("x-oa-paginate items %s is not a list", pg.Items)
		}
		next, err := r.value(pg.OutputToken, page)
		if err != nil {
			return "", nil, err
		}
		nextExpr, err := r.owned(next, cursorT)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-paginate outputToken: %w", err)
		}
		fmt.Fprintf(&b, "%slet mut cursor = %s;\n%sloop {\n", ind, startExpr, ind)
		in2 := ind + "    "
		r.call(&b, op, args, in2, -1, "")
		keepResponse(in2)
		pageOnly := func(c string) bool { return !strings.Contains(c, "$x-oa-item") }
		if err := r.checks(&b, s.SuccessCriteria, page, in2, pageOnly); err != nil {
			return "", nil, err
		}
		item := &rsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: "Some(&response)", respT: &respT, item: &elem}
		fmt.Fprintf(&b, "%sfor item in %s.into_iter().flatten() {\n", in2, items.expr)
		in3 := in2 + "    "
		if pg.Collect != nil {
			cv, err := r.value(pg.Collect.Value, item)
			if err != nil {
				return "", nil, err
			}
			et, err := r.inner(cv.t)
			if err != nil {
				return "", nil, err
			}
			local := snakeName(s.StepID) + "_collected"
			fmt.Fprintf(decl, "    let mut %s: ::std::vec::Vec<%s> = ::std::vec::Vec::new();\n", local, et)
			where := "true"
			if pg.Collect.Where != "" {
				if where, _, err = r.condition(pg.Collect.Where, item); err != nil {
					return "", nil, err
				}
			}
			fmt.Fprintf(&b, "%sif %s {\n%s    if let Some(value) = %s {\n%s        %s.push(value.clone());\n%s    }\n%s}\n", in3, where, in3, cv.expr, in3, local, in3, in3)
			ct := rtype{list: &rtype{src: cv.t.src, f: cv.t.f}}
			if r.optional(cv.t) {
				f := cv.t.f
				f.Omit = ""
				ct = rtype{list: &rtype{src: cv.t.src, f: f}}
			}
			item.collected = &rsOut{local: local, t: ct}
		}
		until, _, err := r.condition(pg.Until, item)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "%sif %s {\n", in3, until)
		if err := r.checks(&b, s.SuccessCriteria, item, in3+"    ", func(c string) bool { return !pageOnly(c) }); err != nil {
			return "", nil, err
		}
		if outs, err = r.outputs(&b, decl, s, item, in3+"    "); err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "%s    break 'step Ok(::std::string::String::new());\n%s}\n%s}\n", in3, in3, in2)
		if pg.AtEnd != "" {
			end, _, err := r.condition(pg.AtEnd, page)
			if err != nil {
				return "", nil, err
			}
			fmt.Fprintf(&b, "%sif %s {\n%s    break 'step Ok(%q.to_string());\n%s}\n", in2, end, in2, "the pages ended before "+pg.Until, in2)
		}
		fmt.Fprintf(&b, "%scursor = %s;\n%s}\n", in2, nextExpr, ind)
	} else if s.Copy != nil {
		if outs, err = r.copyStep(&b, decl, s, op, sc, page, ind, keepResponse); err != nil {
			return "", nil, err
		}
	} else {
		args, err := r.args(s.StepID, op.m, s.Parameters, sc, nil)
		if err != nil {
			return "", nil, err
		}
		mut, pre, post := -1, "", ""
		if inc := s.Include; inc != nil {
			if mut, pre, post, err = r.include(inc, op, sc, page, ind); err != nil {
				return "", nil, err
			}
		}
		r.call(&b, op, args, ind, mut, pre)
		keepResponse(ind)
		if err := r.checks(&b, s.SuccessCriteria, page, ind, func(string) bool { return true }); err != nil {
			return "", nil, err
		}
		b.WriteString(post)
		if outs, err = r.outputs(&b, decl, s, page, ind); err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "%sOk(::std::string::String::new())\n", ind)
	}
	b.WriteString("                };\n")
	b.WriteString("                let (cause, error) = match outcome {\n                    Ok(cause) => (cause, None),\n                    Err(error) => (::std::string::String::new(), Some(error)),\n                };\n")
	b.WriteString("                if cause.is_empty() && error.is_none() {\n")
	if s.OnLeave != nil && s.OnLeave.Policy == "cancel" {
		leaveOp, err := resolveRecipeOp(r.g.srcs, s.OnLeave.OperationID)
		if err != nil {
			return "", nil, err
		}
		after := &rsScope{flow: w, inputs: sc.inputs, steps: map[string]map[string]rsOut{}}
		for k, v := range sc.steps {
			after.steps[k] = v
		}
		after.steps[s.StepID] = outs
		largs, err := r.args("x-oa-on-leave", leaveOp.m, s.OnLeave.Parameters, after, nil)
		if err != nil {
			return "", nil, err
		}
		var names []string
		for k, a := range largs {
			fmt.Fprintf(&b, "                    let l%d = %s;\n", k, a)
			names = append(names, "l"+strconv.Itoa(k))
		}
		t := snakeName(leaveOp.svc.Name)
		fmt.Fprintf(&b, "                    leaves.list.push(::std::boxed::Box::new(move || {\n                        // Nobody receives this cancel's answer: the short call has\n                        // already returned its own result or error. It goes out\n                        // without the caller's deadline and cancellation, so a\n                        // caller that stopped waiting still has its work cancelled.\n                        if let Ok(late) = %s.unwaited() {\n                            let _ = %s::%sClient::new(&late).%s(%s);\n                        }\n                    }));\n",
			t, r.src.name, upperCamelName(leaveOp.svc.Name), snakeName(leaveOp.m.Name), strings.Join(names, ", "))
	}
	act := &rsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: respLocal + ".as_ref()", respT: &respT}
	for _, a := range s.OnSuccess {
		cond, err := r.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		target := strconv.Itoa(len(w.Steps))
		if a.Type == "goto" {
			target = strconv.Itoa(stepIndex(w, a.StepID))
		}
		fmt.Fprintf(&b, "                    if %s {\n                        pc = %s;\n                        continue;\n                    }\n", cond, target)
	}
	b.WriteString("                    pc += 1;\n                    continue;\n                }\n")
	for _, a := range s.OnFailure {
		cond, err := r.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		switch a.Type {
		case "end":
			fmt.Fprintf(&b, "                if %s {\n                    return Err(StepError::new(%q, %q, %q, cause, error));\n                }\n", cond, w.WorkflowID, s.StepID, s.OperationID)
		case "goto":
			fmt.Fprintf(&b, "                if %s {\n                    pc = %d;\n                    continue;\n                }\n", cond, stepIndex(w, a.StepID))
		case "retry":
			fmt.Fprintf(&b, "                if %s && retries[%d] < %d {\n                    retries[%d] += 1;\n                    continue;\n                }\n", cond, i, a.RetryLimit, i)
		}
	}
	fmt.Fprintf(&b, "                return Err(StepError::new(%q, %q, %q, cause, error));\n            }\n", w.WorkflowID, s.StepID, s.OperationID)
	code := b.String()
	// A step whose actions never read the response keeps no copy of it.
	keep := respLocal + " = Some(response.clone());"
	if actions && strings.Count(code, respLocal) == strings.Count(code, keep) {
		var kept []string
		for _, line := range strings.SplitAfter(code, "\n") {
			if strings.TrimSpace(line) != keep {
				kept = append(kept, line)
			}
		}
		code = strings.Join(kept, "")
		declared := strings.Replace(decl.String(), fmt.Sprintf("    let mut %s: Option<%s> = None;\n", respLocal, respRs), "", 1)
		decl.Reset()
		decl.WriteString(declared)
	}
	return code, outs, nil
}

func (r *recipeRust) criteria(cs []recipeCriterion, sc *rsScope) (string, error) {
	if len(cs) == 0 {
		return "true", nil
	}
	var parts []string
	for _, c := range cs {
		cond, _, err := r.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		parts = append(parts, "("+cond+")")
	}
	return strings.Join(parts, " && "), nil
}

func (r *recipeRust) workflow(w *recipeWorkflow) (string, error) {
	sc := &rsScope{flow: w, inputs: map[string]rtype{}, steps: map[string]map[string]rsOut{}}
	name := goName(w.WorkflowID)
	var b strings.Builder
	var inputs []string
	if w.Inputs != nil {
		for n := range w.Inputs.Properties {
			inputs = append(inputs, n)
		}
	}
	sort.Strings(inputs)
	var fields strings.Builder
	sink := false
	for _, n := range inputs {
		prop := w.Inputs.Properties[n]
		t, err := r.g.schemaType(prop, n)
		if err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		rt := "W"
		if t.f.Type == "sink" && t.src == nil && t.list == nil {
			sink = true
		} else if rt, err = r.rsT(t); err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		sc.inputs[n] = t
		if prop.Description != "" {
			fmt.Fprintf(&fields, "    /// %s\n", prop.Description)
		}
		fmt.Fprintf(&fields, "    pub %s: %s,\n", snakeName(n), rt)
	}
	generic, inType := "", name+"Input"
	if sink {
		generic, inType = "<W>", name+"Input<W>"
	}
	fmt.Fprintf(&b, "/// What [`%s`] takes.\n#[derive(Clone, Debug)]\npub struct %sInput%s {\n%s}\n\n", snakeName(w.WorkflowID), name, generic, fields.String())
	if s0 := w.Steps[0]; s0.Wait != nil && s0.Wait.Yield != "" {
		text, err := r.stream(w, sc)
		if err != nil {
			return "", fmt.Errorf("step %s: %w", s0.StepID, err)
		}
		return b.String() + text, nil
	}
	copies := false
	for _, st := range w.Steps {
		copies = copies || st.Copy != nil
	}
	if copies && !sink {
		return "", fmt.Errorf("x-oa-copy writes to a sink input")
	}
	var decl, arms strings.Builder
	retry := false
	for i := range w.Steps {
		s := &w.Steps[i]
		text, outs, err := r.step(w, i, s, sc, &decl)
		if err != nil {
			return "", fmt.Errorf("step %s: %w", s.StepID, err)
		}
		for _, a := range s.OnFailure {
			retry = retry || a.Type == "retry"
		}
		sc.steps[s.StepID] = outs
		arms.WriteString(text)
	}
	ops, err := r.g.services(w)
	if err != nil {
		return "", err
	}
	outNames := make([]string, 0, len(w.Outputs))
	for n := range w.Outputs {
		outNames = append(outNames, n)
	}
	sort.Strings(outNames)
	final := &rsScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	var outType, outSet strings.Builder
	for _, n := range outNames {
		v, err := r.value(w.Outputs[n], final)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		var t, set string
		if r.optional(v.t) {
			t, err = r.rsT(v.t)
			set = v.expr + ".cloned()"
		} else {
			t, err = r.rsT(v.t)
			set = r.take(v)
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&outType, "    pub %s: %s,\n", snakeName(n), t)
		fmt.Fprintf(&outSet, "        %s: %s,\n", snakeName(n), set)
	}
	fmt.Fprintf(&b, "/// What [`%s`] returns.\n#[derive(Clone, Debug)]\npub struct %sOutput {\n%s}\n\n", snakeName(w.WorkflowID), name, outType.String())
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	var params, scopes []string
	for _, op := range ops {
		t := snakeName(op.svc.Name)
		params = append(params, t+": &T")
		scopes = append(scopes, fmt.Sprintf("    let %s_scope = match %s.call_scope() {\n        Ok(scope) => scope,\n        Err(error) => return Err(StepError::new(%q, %q, %q, ::std::string::String::new(), Some(%s::CallError::Transport(error)))),\n    };\n    let %s_client = %s::%sClient::new(&%s_scope);\n",
			t, t, w.WorkflowID, w.Steps[0].StepID, w.Steps[0].OperationID, r.src.name, t, r.src.name, upperCamelName(op.svc.Name), t))
	}
	typeParams, mut, where := "T: ScopedTransport", "", ""
	if sink {
		typeParams += ", W: ::std::io::Write"
	}
	if copies {
		mut, where = "mut ", "\nwhere\n    T::Scoped: Send,\n    T::Error: Send,\n"
	}
	fmt.Fprintf(&b, "/// %s: %s\npub fn %s<%s>(%s, %sinput: %s) -> ::std::result::Result<%sOutput, StepError<T::Error>>%s{\n",
		w.WorkflowID, doc, snakeName(w.WorkflowID), typeParams, strings.Join(params, ", "), mut, inType, name, map[bool]string{true: where, false: " "}[where != ""])
	b.WriteString(strings.Join(scopes, ""))
	b.WriteString("    let mut leaves = Leaves { list: ::std::vec::Vec::new(), finished: false };\n")
	b.WriteString(decl.String())
	if retry {
		fmt.Fprintf(&b, "    let mut retries = [0u32; %d];\n", len(w.Steps))
	}
	fmt.Fprintf(&b, "    let mut pc = 0usize;\n    while pc < %d {\n        match pc {\n%s            _ => unreachable!(),\n        }\n    }\n", len(w.Steps), arms.String())
	fmt.Fprintf(&b, "    leaves.finished = true;\n    Ok(%sOutput {\n%s    })\n}\n\n", name, outSet.String())
	return b.String(), nil
}

// emitRecipesRust is the crate root of every workflow of doc.
func emitRecipesRust(doc *recipeDoc, srcs map[string]*recipeSrc, crates map[string]string) (string, error) {
	r := &recipeRust{g: newRecipeGo(doc, srcs)}
	for _, s := range doc.SourceDescriptions {
		if src := srcs[s.Name]; src != nil && src.def != nil && r.src == nil {
			r.src = src
		}
	}
	if r.src == nil || crates[r.src.name] == "" {
		return "", fmt.Errorf("the first Thrift source needs --rust-import=<source>=<crate>")
	}
	r.crate = crates[r.src.name]
	var body strings.Builder
	traits := map[string]bool{}
	for i := range doc.Workflows {
		w := &doc.Workflows[i]
		text, err := r.workflow(w)
		if err != nil {
			return "", fmt.Errorf("workflow %s: %w", w.WorkflowID, err)
		}
		body.WriteString(text)
		ops, err := r.g.services(w)
		if err != nil {
			return "", err
		}
		for _, op := range ops {
			traits[upperCamelName(op.svc.Name)] = true
		}
	}
	names := make([]string, 0, len(traits))
	for n := range traits {
		names = append(names, n+" as _")
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "//! The short calls of %s: each function runs a sequence of\n//! existing calls on one waiting budget, the caller's.\n//!\n//! Preview: short calls are a preview in 0.9.1; the file format and the\n//! generated functions may change in 0.9.2.\n\n", doc.Info.Title)
	fmt.Fprintf(&b, "pub use abstraction_frame::{FrameTransport, ScopedTransport};\nuse %s as %s;\nuse %s::{%s};\n", r.crate, r.src.name, r.src.name, strings.Join(names, ", "))
	b.WriteString(strings.ReplaceAll(recipesRustRuntime, "SOURCE", r.src.name))
	b.WriteString(body.String())
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// writeRecipesRust writes the Rust crate root of a recipes file beside the
// first source's generated Rust records, as rs/<namespace>/recipes/rec.rs.
func writeRecipesRust(doc *recipeDoc, sources map[string]*recipeSrc, crates map[string]string, path, out string, stdout io.Writer) error {
	ns := ""
	for _, s := range doc.SourceDescriptions {
		if src := sources[s.Name]; src != nil && src.def != nil {
			ns = namespaceFor(src.def.Namespaces, "rust")
			break
		}
	}
	if ns == "" {
		return fmt.Errorf("%s: the first source declares no Rust namespace", path)
	}
	parts := strings.Split(ns, ".")
	parts[len(parts)-1] = "recipes"
	file := "rs/" + strings.Join(parts, "/") + "/rec.rs"
	if out == "--paths" {
		_, err := fmt.Fprintln(stdout, file)
		return err
	}
	body, err := emitRecipesRust(doc, sources, crates)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	text := banner("rust", path, body)
	target := filepath.Join(out, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%-12s %-16s %5d lines  %s\n", "rust", file, strings.Count(text, "\n"), "short calls")
	return err
}

const recipesRustRuntime = `
/// What a step says when its service answers unknown_method: the running
/// OpenAbstractions is older than this short call.
const NEEDS_NEWER: &str = "` + recipeNeedsNewer + `";

/// A short call that stopped at one step. cause is the step's own reason in
/// the service's words; error is the call's error when the call itself
/// failed.
#[derive(Debug)]
pub struct StepError<E> {
    pub workflow: &'static str,
    pub step: &'static str,
    pub operation: &'static str,
    pub cause: ::std::string::String,
    pub error: Option<SOURCE::CallError<E>>,
}

impl<E> StepError<E> {
    fn new(workflow: &'static str, step: &'static str, operation: &'static str, cause: ::std::string::String, error: Option<SOURCE::CallError<E>>) -> Self {
        let cause = match &error {
            Some(SOURCE::CallError::Service(e)) if e.code == "unknown_method" => NEEDS_NEWER.to_string(),
            _ => cause,
        };
        Self { workflow, step, operation, cause, error }
    }
}

impl<E: ::std::fmt::Debug> ::std::fmt::Display for StepError<E> {
    fn fmt(&self, f: &mut ::std::fmt::Formatter) -> ::std::fmt::Result {
        write!(f, "OpenAbstractions: {} stopped at step {} ({})", self.workflow, self.step, self.operation)?;
        if !self.cause.is_empty() {
            write!(f, ": {}", self.cause)?;
        }
        match &self.error {
            None => Ok(()),
            Some(_) if self.cause == NEEDS_NEWER => Ok(()),
            Some(SOURCE::CallError::Transport(e)) => write!(f, ": {e:?}"),
            Some(SOURCE::CallError::Refusal(r)) => write!(f, ": {r}"),
            Some(SOURCE::CallError::Dispatch(word)) => write!(f, ": {word}"),
            Some(SOURCE::CallError::Service(e)) if e.message.is_empty() => write!(f, ": {}", e.code),
            Some(SOURCE::CallError::Service(e)) => write!(f, ": {}", e.message),
        }
    }
}

impl<E: ::std::fmt::Debug> ::std::error::Error for StepError<E> {}

fn cause(pointer: &str, value: Option<::std::string::String>, reason: ::std::string::String) -> ::std::string::String {
    let text = format!("{pointer} is {}", value.as_deref().unwrap_or("absent"));
    if reason.is_empty() {
        text
    } else {
        text + ": " + &reason
    }
}

/// Leaves runs the cancels of a workflow's steps when it ends before its last
/// step succeeds.
struct Leaves<'a> {
    list: ::std::vec::Vec<::std::boxed::Box<dyn FnOnce() + 'a>>,
    finished: bool,
}

impl Drop for Leaves<'_> {
    fn drop(&mut self) {
        if !self.finished {
            for leave in self.list.drain(..) {
                leave();
            }
        }
    }
}

`

// include is a step's x-oa-include: the index of the argument it changes, the
// code that adds the missing values before the call, and the check of kept
// after the success criteria.
func (r *recipeRust) include(inc *recipeInclude, op recipeOp, sc, page *rsScope, ind string) (int, string, string, error) {
	param, pointer, _ := strings.Cut(inc.Into, "#")
	k := -1
	for i := range op.m.Args {
		if op.m.Args[i].Name == param {
			k = i
		}
	}
	if k < 0 {
		return 0, "", "", fmt.Errorf("x-oa-include into %s names no argument of %s", inc.Into, op.m.Name)
	}
	local := "a" + strconv.Itoa(k)
	lv, err := r.walk(rsVal{expr: "Some(&" + local + ")", direct: local, t: rtype{src: op.src, f: op.m.Args[k]}}, pointer)
	if err != nil {
		return 0, "", "", fmt.Errorf("x-oa-include into: %w", err)
	}
	if lv.direct == "" {
		return 0, "", "", fmt.Errorf("x-oa-include into %s passes an optional record", inc.Into)
	}
	vv, err := r.value(inc.Values, sc)
	if err != nil {
		return 0, "", "", fmt.Errorf("x-oa-include values: %w", err)
	}
	kv, err := r.value(inc.Kept, page)
	if err != nil {
		return 0, "", "", fmt.Errorf("x-oa-include kept: %w", err)
	}
	var pre, post strings.Builder
	fmt.Fprintf(&pre, "%sfor value in %s.into_iter().flatten() {\n%s    if !%s.contains(value) {\n%s        %s.push(value.clone());\n%s    }\n%s}\n%slet included = %s.clone();\n",
		ind, vv.expr, ind, lv.direct, ind, lv.direct, ind, ind, ind, lv.direct)
	fmt.Fprintf(&post, "%sif let Some(kept) = %s {\n%s    for value in &included {\n%s        if !kept.contains(value) {\n%s            break 'step Ok(format!(\"{}: {}\", %s, value));\n%s        }\n%s    }\n%s}\n",
		ind, kv.expr, ind, ind, ind, strconv.Quote(inc.Cause), ind, ind, ind)
	return k, pre.String(), post.String(), nil
}

// copyStep is a step's x-oa-copy: the first range alone, then up to parallel
// ranges in flight on scoped threads, each written in order to the sink.
func (r *recipeRust) copyStep(b, decl *strings.Builder, s *recipeStep, op recipeOp, sc, page *rsScope, ind string, keep func(string)) (map[string]rsOut, error) {
	c := s.Copy
	args, err := r.args(s.StepID, op.m, s.Parameters, sc, map[string]string{c.Offset: "offset"})
	if err != nil {
		return nil, err
	}
	length := ""
	for i := range op.m.Args {
		if op.m.Args[i].Name == c.Length {
			length = args[i]
		}
	}
	if length == "" {
		return nil, fmt.Errorf("x-oa-copy length %s is no argument of %s", c.Length, op.m.Name)
	}
	read := func(name string) (rsVal, error) {
		v, err := r.value(name, page)
		if err != nil {
			return rsVal{}, fmt.Errorf("x-oa-copy: %w", err)
		}
		return v, nil
	}
	data, err := read(c.Data)
	if err != nil {
		return nil, err
	}
	total, err := read(c.Total)
	if err != nil {
		return nil, err
	}
	eof, err := read(c.EOF)
	if err != nil {
		return nil, err
	}
	window := "1i64"
	if c.Parallel != "" {
		pv, err := r.value(c.Parallel, sc)
		if err != nil {
			return nil, err
		}
		window = r.take(pv)
	}
	svc, method := snakeName(op.svc.Name), snakeName(op.m.Name)
	client := r.src.name + "::" + upperCamelName(op.svc.Name) + "Client"
	callErr := r.src.name + "::CallError<T::Error>"
	bind := func(b *strings.Builder, ind string) string {
		var names []string
		for i, a := range args {
			fmt.Fprintf(b, "%slet a%d = %s;\n", ind, i, a)
			names = append(names, "a"+strconv.Itoa(i))
		}
		return strings.Join(names, ", ")
	}
	i1, i2, i3, i4 := ind+"    ", ind+"        ", ind+"            ", ind+"                "
	fmt.Fprintf(b, "%slet window = ::std::cmp::max(%s, 1) as usize;\n", ind, window)
	fmt.Fprintf(b, "%slet stride: i64 = %s;\n", ind, length)
	fmt.Fprintf(b, "%slet sink = &mut input.%s;\n", ind, snakeName(strings.TrimPrefix(c.To, "$inputs.")))
	fmt.Fprintf(b, "%slet mut written: i64 = 0;\n", ind)
	fmt.Fprintf(b, "%slet copied = ::std::thread::scope(|threads| -> ::std::result::Result<::std::string::String, %s> {\n%s'copy: {\n", ind, callErr, i1)
	fmt.Fprintf(b, "%slet mut total: i64 = 0;\n", i2)
	pinRead := ""
	if c.Pin != "" {
		pin, err := read(c.Pin)
		if err != nil {
			return nil, err
		}
		pt, err := r.inner(pin.t)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(b, "%slet mut pinned: Option<%s> = None;\n", i2, pt)
		pinRead = pin.expr + ".cloned()"
	}
	fmt.Fprintf(b, "%slet mut next: i64 = 0;\n%slet mut first = true;\n", i2, i2)
	// The calls in flight take their type from the spawned reads.
	fmt.Fprintf(b, "%slet mut flight = ::std::collections::VecDeque::new();\n", i2)
	fmt.Fprintf(b, "%sloop {\n%slet was_first = first;\n%slet (offset, response) = if first {\n%slet offset = 0i64;\n", i2, i3, i3, i4)
	names := bind(b, i4)
	fmt.Fprintf(b, "%smatch %s_client.%s(%s) {\n%s    Ok(response) => (offset, response),\n%s    Err(error) => break 'copy Err(error),\n%s}\n", i4, svc, method, names, i4, i4, i4)
	fmt.Fprintf(b, "%s} else {\n%swhile flight.len() < window && next < total {\n", i3, i4)
	i5 := i4 + "    "
	fmt.Fprintf(b, "%slet offset = next;\n", i5)
	names = bind(b, i5)
	fmt.Fprintf(b, "%slet scope = %s_scope.clone();\n%sflight.push_back((offset, threads.spawn(move || %s::new(&scope).%s(%s))));\n%snext += stride;\n%s}\n",
		i5, svc, i5, client, method, names, i5, i4)
	fmt.Fprintf(b, "%slet Some((offset, read)) = flight.pop_front() else {\n%s    break 'copy Ok(\"the result ended before its total\".to_string());\n%s};\n", i4, i4, i4)
	fmt.Fprintf(b, "%slet response = match read.join() {\n%s    Ok(Ok(response)) => response,\n%s    Ok(Err(error)) => break 'copy Err(error),\n%s    Err(panic) => ::std::panic::resume_unwind(panic),\n%s};\n", i4, i4, i4, i4, i4)
	fmt.Fprintf(b, "%sif offset != written {\n%s    break 'copy Ok(\"a range came out of order\".to_string());\n%s}\n%s(offset, response)\n%s};\n", i4, i4, i4, i4, i3)
	keep(i3)
	var checks strings.Builder
	if err := r.checks(&checks, s.SuccessCriteria, page, i3, func(string) bool { return true }); err != nil {
		return nil, err
	}
	b.WriteString(strings.ReplaceAll(checks.String(), "break 'step", "break 'copy"))
	fmt.Fprintf(b, "%slet (Some(data), Some(size), Some(eof)) = (%s, %s, %s) else {\n%s    break 'copy Ok(\"the range carries no data\".to_string());\n%s};\n", i3, data.expr, total.expr, eof.expr, i3, i3)
	if pinRead != "" {
		fmt.Fprintf(b, "%slet pin = %s;\n%sif first {\n%s    first = false;\n%s    total = *size;\n%s    pinned = pin;\n%s} else if pinned != pin || total != *size {\n%s    break 'copy Ok(\"the result changed during the copy\".to_string());\n%s}\n", i3, pinRead, i3, i3, i3, i3, i3, i3, i3)
	} else {
		fmt.Fprintf(b, "%sif first {\n%s    first = false;\n%s    total = *size;\n%s} else if total != *size {\n%s    break 'copy Ok(\"the result changed during the copy\".to_string());\n%s}\n", i3, i3, i3, i3, i3, i3)
	}
	fmt.Fprintf(b, "%sif !data.is_empty() {\n%s    if let Err(error) = ::std::io::Write::write_all(sink, data) {\n%s        break 'copy Ok(format!(\"the writer failed: {error}\"));\n%s    }\n%s    written += data.len() as i64;\n%s}\n", i3, i3, i3, i3, i3, i3)
	fmt.Fprintf(b, "%sif *eof {\n%s    break 'copy Ok(::std::string::String::new());\n%s}\n", i3, i3, i3)
	fmt.Fprintf(b, "%s// A short range moves every later offset.\n%sif was_first || written != offset + stride {\n%s    for (_, dropped) in flight.drain(..) {\n%s        let _ = dropped.join();\n%s    }\n%s    next = written;\n%s}\n", i3, i3, i3, i3, i3, i3, i3)
	fmt.Fprintf(b, "%s}\n%s}\n%s});\n", i2, i1, ind)
	fmt.Fprintf(b, "%smatch copied {\n%s    Ok(cause) if cause.is_empty() => {}\n%s    other => break 'step other,\n%s}\n", ind, ind, ind, ind)
	after := &rsScope{flow: page.flow, inputs: sc.inputs, steps: sc.steps, written: "written"}
	outs, err := r.outputs(b, decl, s, after, ind)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(b, "%sOk(::std::string::String::new())\n", ind)
	return outs, nil
}

// stream is a workflow whose one step waits with yield: a function that
// returns an iterator of the values it gives, an error being its last item.
func (r *recipeRust) stream(w *recipeWorkflow, sc *rsScope) (string, error) {
	s := &w.Steps[0]
	wt := s.Wait
	op, err := resolveRecipeOp(r.g.srcs, s.OperationID)
	if err != nil {
		return "", err
	}
	if op.src != r.src {
		return "", fmt.Errorf("the Rust backend reads one Thrift source; %s is of %s", s.OperationID, op.src.name)
	}
	respT := rtype{src: op.src, f: op.m.Result}
	page := &rsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: "Some(&response)", respT: &respT}
	var followArg *Field
	for k := range op.m.Args {
		if op.m.Args[k].Name == wt.Follow {
			followArg = &op.m.Args[k]
		}
	}
	if followArg == nil {
		return "", fmt.Errorf("x-oa-wait follow %s is no argument of %s", wt.Follow, op.m.Name)
	}
	var start json.RawMessage
	for _, p := range s.Parameters {
		if p.Name == wt.Follow {
			start = p.Value
		}
	}
	cursorT := rtype{src: op.src, f: *followArg}
	startExpr, err := r.param(start, cursorT, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-wait start: %w", err)
	}
	cursorRs, err := r.rsT(cursorT)
	if err != nil {
		return "", err
	}
	args, err := r.args(s.StepID, op.m, s.Parameters, sc, map[string]string{wt.Follow: "cursor.clone()"})
	if err != nil {
		return "", err
	}
	nextV, err := r.value(wt.Next, page)
	if err != nil {
		return "", err
	}
	nextExpr, err := r.owned(nextV, cursorT)
	if err != nil {
		return "", fmt.Errorf("x-oa-wait next: %w", err)
	}
	until, _, err := r.condition(wt.Until, page)
	if err != nil {
		return "", err
	}
	yv, err := r.value(wt.Yield, page)
	if err != nil {
		return "", err
	}
	yt, err := r.inner(yv.t)
	if err != nil {
		return "", err
	}
	restart := "false"
	if wt.Restart != "" {
		if restart, _, err = r.condition(wt.Restart, page); err != nil {
			return "", err
		}
	}
	ind := "            "
	var checks strings.Builder
	if err := r.checks(&checks, s.SuccessCriteria, page, ind+"    ", func(string) bool { return true }); err != nil {
		return "", err
	}
	svc := snakeName(op.svc.Name)
	fail := func(cause, err string) string {
		return fmt.Sprintf("StepError::new(%q, %q, %q, %s, %s)", w.WorkflowID, s.StepID, s.OperationID, cause, err)
	}
	var b strings.Builder
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	fmt.Fprintf(&b, "/// %s: %s\n///\n/// The iterator gives each value in turn; an error is its last item.\n", w.WorkflowID, doc)
	fmt.Fprintf(&b, "pub fn %s<T: ScopedTransport>(%s: &T, input: %sInput) -> impl ::std::iter::Iterator<Item = ::std::result::Result<%s, StepError<T::Error>>> {\n",
		snakeName(w.WorkflowID), svc, goName(w.WorkflowID), yt)
	fmt.Fprintf(&b, "    let mut client = None;\n    let mut failed = None;\n    match %s.call_scope() {\n        Ok(scope) => client = Some(%s::%sClient::new(scope)),\n        Err(error) => failed = Some(error),\n    }\n", svc, r.src.name, upperCamelName(op.svc.Name))
	fmt.Fprintf(&b, "    let mut cursor: %s = %s;\n    let mut done = false;\n    ::std::iter::from_fn(move || {\n        if done {\n            return None;\n        }\n", cursorRs, startExpr)
	fmt.Fprintf(&b, "        if let Some(error) = failed.take() {\n            done = true;\n            return Some(Err(%s));\n        }\n", fail("::std::string::String::new()", "Some("+r.src.name+"::CallError::Transport(error))"))
	fmt.Fprintf(&b, "        let %s_client = client.as_ref()?;\n        loop {\n", svc)
	var names []string
	for i, a := range args {
		fmt.Fprintf(&b, "%slet a%d = %s;\n", ind, i, a)
		names = append(names, "a"+strconv.Itoa(i))
	}
	fmt.Fprintf(&b, "%slet response = match %s_client.%s(%s) {\n%s    Ok(response) => response,\n%s    Err(error) => {\n%s        done = true;\n%s        return Some(Err(%s));\n%s    }\n%s};\n",
		ind, svc, snakeName(op.m.Name), strings.Join(names, ", "), ind, ind, ind, ind, fail("::std::string::String::new()", "Some(error)"), ind, ind)
	fmt.Fprintf(&b, "%sif %s {\n%s    cursor = %s;\n%s    continue;\n%s}\n", ind, restart, ind, startExpr, ind, ind)
	fmt.Fprintf(&b, "%slet outcome: ::std::result::Result<::std::string::String, ::std::convert::Infallible> = 'step: {\n%s%s    Ok(::std::string::String::new())\n%s};\n", ind, checks.String(), ind, ind)
	fmt.Fprintf(&b, "%slet cause = match outcome {\n%s    Ok(cause) => cause,\n%s    Err(never) => match never {},\n%s};\n", ind, ind, ind, ind)
	fmt.Fprintf(&b, "%sif !cause.is_empty() {\n%s    done = true;\n%s    return Some(Err(%s));\n%s}\n", ind, ind, ind, fail("cause", "None"), ind)
	fmt.Fprintf(&b, "%sif %s {\n%s    done = true;\n%s} else {\n%s    cursor = %s;\n%s}\n", ind, until, ind, ind, ind, nextExpr, ind)
	fmt.Fprintf(&b, "%sif let Some(value) = %s {\n%s    return Some(Ok(value.clone()));\n%s}\n%sif done {\n%s    return None;\n%s}\n", ind, yv.expr, ind, ind, ind, ind, ind)
	b.WriteString("        }\n    })\n}\n\n")
	return b.String(), nil
}
