package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The Python backend of short calls. Each workflow becomes one function
//
//	def <workflow>(<service>, ..., input) -> <Workflow>Output
//
// whose transports are the frame transports a facade resolved, one per
// service, named as the C++ parameters are. A transport with call_scope()
// gives the whole call one waiting budget, the caller's. The module holds
// each workflow as a table of steps whose expressions are functions of the
// run's scope, and one runner that walks the table, as the JavaScript module
// does. A step that fails raises StepError naming the workflow, the step, the
// operation and the step's own cause.

type recipePy struct {
	g *recipeGo
	// mods holds the module alias of every source the file reads.
	mods map[string]bool
	// streams marks the workflows whose one step yields.
	streams map[string]bool
}

// pyVal is a Python expression over the run's scope s: base and the fields
// read from it, its type, the pointer that names it in a cause, and the
// record that holds its last field.
type pyVal struct {
	base    string
	path    []string
	pointer string
	t       rtype
	parentT rtype
	parent  bool
}

func (v pyVal) expr() string {
	if len(v.path) == 0 {
		return v.base
	}
	return "_at(" + v.base + ", " + strings.Join(v.path, ", ") + ")"
}

func (v pyVal) parentExpr() string {
	return pyVal{base: v.base, path: v.path[:len(v.path)-1]}.expr()
}

type pyScope struct {
	flow      *recipeWorkflow
	inputs    map[string]rtype
	steps     map[string]map[string]rtype
	response  *rtype
	item      *rtype
	collected *rtype
	written   bool
}

func (p *recipePy) walk(v pyVal, pointer string) (pyVal, error) {
	if pointer == "" {
		return v, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return pyVal{}, fmt.Errorf("JSON pointer %q must start with /", pointer)
	}
	for _, seg := range strings.Split(pointer[1:], "/") {
		if v.t.src == nil || v.t.list != nil || v.t.obj != nil {
			return pyVal{}, fmt.Errorf("%s: %s is not a record", pointer, v.expr())
		}
		st := v.t.src.def.Struct(v.t.f.Type)
		if st == nil || len(st.Fields) == 0 {
			return pyVal{}, fmt.Errorf("%s: %s is not a record of its source", pointer, v.t.f.Type)
		}
		var field *Field
		for i := range st.Fields {
			if st.Fields[i].Name == seg {
				field = &st.Fields[i]
			}
		}
		if field == nil {
			return pyVal{}, fmt.Errorf("%s: record %s has no field %s", pointer, st.Name, seg)
		}
		v = pyVal{base: v.base, path: append(append([]string(nil), v.path...), strconv.Quote(field.Ident("python"))),
			pointer: v.pointer + "/" + seg, parentT: v.t, parent: true, t: rtype{src: v.t.src, f: *field}}
	}
	return v, nil
}

func (p *recipePy) value(e string, sc *pyScope) (pyVal, error) {
	if _, _, ok := splitStar(e); ok {
		return pyVal{}, fmt.Errorf("%s: a [*] path is not generated for Python", e)
	}
	head, pointer, _ := strings.Cut(e, "#")
	var v pyVal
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
			return pyVal{}, fmt.Errorf("%s: workflow %s has no input %s", e, sc.flow.WorkflowID, name)
		}
		v = pyVal{base: "s.input", path: []string{strconv.Quote(pyName(name))}, t: t}
	case strings.HasPrefix(head, "$steps."):
		step, out, ok := strings.Cut(strings.TrimPrefix(head, "$steps."), ".outputs.")
		if !ok {
			return pyVal{}, fmt.Errorf("%s: write $steps.<stepId>.outputs.<name>", e)
		}
		outs, known := sc.steps[step]
		if !known {
			return pyVal{}, fmt.Errorf("%s: step %s comes later or does not exist", e, step)
		}
		t, known := outs[out]
		if !known {
			return pyVal{}, fmt.Errorf("%s: step %s has no output %s", e, step, out)
		}
		v = pyVal{base: "s.out(" + strconv.Quote(step) + ", " + strconv.Quote(out) + ")", t: t}
	case head == "$response.body":
		if sc.response == nil {
			return pyVal{}, fmt.Errorf("%s: no response here", e)
		}
		v = pyVal{base: "s.response", t: *sc.response}
	case head == "$x-oa-item":
		if sc.item == nil {
			return pyVal{}, fmt.Errorf("%s: only x-oa-paginate's until, collect and outputs read the item in Python", e)
		}
		v = pyVal{base: "s.item", t: *sc.item}
	case head == "$x-oa-collected":
		if sc.collected == nil {
			return pyVal{}, fmt.Errorf("%s: only a step with x-oa-paginate collect reads it", e)
		}
		v = pyVal{base: "s.collected", t: *sc.collected}
	case head == "$x-oa-written":
		if !sc.written {
			return pyVal{}, fmt.Errorf("%s: only an x-oa-copy step reads the bytes written", e)
		}
		v = pyVal{base: "s.written", t: builtin("i64")}
	default:
		return pyVal{}, fmt.Errorf("%s is not a runtime expression the Python backend reads", e)
	}
	v.pointer = head
	return p.walk(v, pointer)
}

// literal is a literal of type t in Python: enums are their words.
func (p *recipePy) literal(t rtype, raw string) (string, error) {
	if t.src != nil && t.f.EnumType != nil && !t.f.EnumList {
		word := strings.Trim(raw, "'")
		for _, m := range t.f.EnumType.Members {
			if m.Name == word {
				return strconv.Quote(word), nil
			}
		}
		return "", fmt.Errorf("%s has no member %s", t.f.EnumType.Name, raw)
	}
	switch t.f.Type {
	case "bool":
		if raw == "true" {
			return "True", nil
		}
		if raw == "false" {
			return "False", nil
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

// condition is one simple condition as a pair (test, cause) of functions of
// s. A condition that reads the response holds only once the step got one.
func (p *recipePy) condition(c string, sc *pyScope) (string, error) {
	if alts := alternatives(c); len(alts) > 1 {
		var conds []string
		for _, a := range alts {
			cond, err := p.condition(a, sc)
			if err != nil {
				return "", err
			}
			conds = append(conds, cond)
		}
		return fmt.Sprintf("(lambda s: any(c[0](s) for c in (%s,)), lambda s: %s[1](s))", strings.Join(conds, ", "), conds[len(conds)-1]), nil
	}
	c = strings.TrimSpace(c)
	op, left, right := "", c, ""
	for _, o := range []string{"==", "!="} {
		if l, r, ok := strings.Cut(c, " "+o+" "); ok {
			op, left, right = o, strings.TrimSpace(l), strings.TrimSpace(r)
		}
	}
	negate := false
	if op == "" && strings.HasPrefix(left, "!") {
		negate, left = true, left[1:]
	}
	v, err := p.value(left, sc)
	if err != nil {
		return "", err
	}
	if right == "null" {
		// null holds for an absent value, an absent parent included.
		test, word := v.expr()+" is None", " is present"
		if op == "!=" {
			test, word = v.expr()+" is not None", " is absent"
		}
		if strings.Contains(left, "$response") {
			test = "s.ok and " + test
		}
		return fmt.Sprintf("(lambda s: %s, lambda s: %q)", test, strings.TrimPrefix(v.pointer, "$")+word), nil
	}
	var test string
	if op == "" {
		if v.t.f.Type != "bool" {
			return "", fmt.Errorf("%s: a condition without == or != reads a bool", c)
		}
		test = v.expr() + " is True"
		if negate {
			test = v.expr() + " is False"
		}
	} else {
		lit, err := p.literal(v.t, right)
		if strings.HasPrefix(right, "$") {
			var r pyVal
			if r, err = p.value(right, sc); err == nil && r.t.f.Type != v.t.f.Type {
				err = fmt.Errorf("%s is no value of type %s", right, v.t.f.Type)
			}
			lit = r.expr()
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", c, err)
		}
		test = v.expr() + " " + op + " " + lit
	}
	if strings.Contains(left, "$response") {
		test = "s.ok and " + test
	}
	reason := "None"
	if v.parent && v.parentT.src != nil {
		if st := v.parentT.src.def.Struct(v.parentT.f.Type); st != nil {
			for _, f := range st.Fields {
				if (f.Name == "reason" || f.Name == "cause") && f.Type == "string" && f.Omit != "absent" {
					reason = "_at(" + v.parentExpr() + ", " + strconv.Quote(f.Ident("python")) + ")"
				}
			}
		}
	}
	return fmt.Sprintf("(lambda s: %s, lambda s: _cause(%q, %s, %s))", test, strings.TrimPrefix(v.pointer, "$"), v.expr(), reason), nil
}

func (p *recipePy) criteria(cs []recipeCriterion, sc *pyScope) (string, error) {
	if len(cs) == 0 {
		return "lambda s: True", nil
	}
	var parts []string
	for _, c := range cs {
		cond, err := p.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		parts = append(parts, cond+"[0](s)")
	}
	return "lambda s: " + strings.Join(parts, " and "), nil
}

func (p *recipePy) checks(cs []recipeCriterion, sc *pyScope, keep func(string) bool) (string, error) {
	var parts []string
	for _, c := range cs {
		if !keep(c.Condition) {
			continue
		}
		cond, err := p.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		if c.Cause != "" {
			cond = fmt.Sprintf("(%s[0], lambda s: %q)", cond, c.Cause)
		}
		parts = append(parts, cond)
	}
	return "[" + strings.Join(parts, ", ") + "]", nil
}

// args is a call's arguments in the method's order, each a function of s. A
// wait in milliseconds ends before the deadline of the call's scope.
func (p *recipePy) args(where string, m Method, src *recipeSrc, params []recipeParam, sc *pyScope, override map[string]string, transport string) (string, error) {
	byName := map[string]json.RawMessage{}
	for _, prm := range params {
		if _, dup := byName[prm.Name]; dup {
			return "", fmt.Errorf("%s: parameter %s given twice", where, prm.Name)
		}
		byName[prm.Name] = prm.Value
	}
	var out []string
	for _, a := range m.Args {
		raw, ok := byName[a.Name]
		if !ok {
			return "", fmt.Errorf("%s: %s needs parameter %s", where, m.Name, a.Name)
		}
		delete(byName, a.Name)
		expr, ok := override[a.Name]
		if !ok {
			var err error
			if expr, err = p.param(raw, rtype{src: src, f: a}, sc); err != nil {
				return "", fmt.Errorf("%s: parameter %s: %w", where, a.Name, err)
			}
		}
		if a.Name == recipeWaitArg && a.Type == "i64" && transport != "" {
			expr = "_wait_within(s.scopes[" + strconv.Quote(transport) + "], " + expr + ")"
		}
		out = append(out, "lambda s: "+expr)
	}
	for name := range byName {
		return "", fmt.Errorf("%s: %s takes no parameter %s", where, m.Name, name)
	}
	return "[" + strings.Join(out, ", ") + "]", nil
}

func (p *recipePy) param(raw json.RawMessage, want rtype, sc *pyScope) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(s, "$") {
		v, err := p.value(s, sc)
		if err != nil {
			return "", err
		}
		wantGo, err := p.g.goT(want)
		if err != nil {
			return "", err
		}
		got, err := p.g.goT(v.t)
		if err != nil {
			return "", err
		}
		if got != wantGo {
			return "", fmt.Errorf("%s is %s; the argument is %s", s, got, wantGo)
		}
		return v.expr(), nil
	}
	var lit any
	if err := json.Unmarshal(raw, &lit); err != nil {
		return "", err
	}
	switch l := lit.(type) {
	case string:
		return p.literal(want, "'"+l+"'")
	case float64, bool:
		return p.literal(want, string(raw))
	}
	return "", fmt.Errorf("%s is no scalar literal", raw)
}

// pyTransport is the Python name of a service's transport parameter.
func pyTransport(svc Service) string { return snakeName(svc.Name) }

// step is one step's entry in its workflow's table.
func (p *recipePy) step(w *recipeWorkflow, s *recipeStep, sc *pyScope) (string, map[string]rtype, error) {
	if s.Submit != nil {
		return "", nil, fmt.Errorf("x-oa-submit is not generated for Python")
	}
	if s.WorkflowID != "" || s.Each != nil {
		return "", nil, fmt.Errorf("a workflow step and x-oa-each are not generated for Python; leave the workflow out with --workflows")
	}
	op, err := resolveRecipeOp(p.g.srcs, s.OperationID)
	if err != nil {
		return "", nil, err
	}
	p.mods[op.src.name] = true
	transport := pyTransport(op.svc)
	respT := rtype{src: op.src, f: op.m.Result}
	var b strings.Builder
	fmt.Fprintf(&b, "    {\n      \"id\": %q, \"op\": %q, \"client\": %q, \"method\": %q,\n", s.StepID, s.OperationID, transport, pyMethodName(op.m))
	run := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	override := map[string]string{}
	outScope := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
	pageOnly := func(c string) bool { return !strings.Contains(c, "$x-oa-item") }
	if wt := s.Wait; wt != nil {
		var cursorArg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == wt.Follow {
				cursorArg = &op.m.Args[i]
			}
		}
		if cursorArg == nil {
			return "", nil, fmt.Errorf("x-oa-wait follow %s is no argument of %s", wt.Follow, op.m.Name)
		}
		var start json.RawMessage
		for _, prm := range s.Parameters {
			if prm.Name == wt.Follow {
				start = prm.Value
			}
		}
		startExpr, err := p.param(start, rtype{src: op.src, f: *cursorArg}, run)
		if err != nil {
			return "", nil, fmt.Errorf("follow start: %w", err)
		}
		override[wt.Follow] = "s.cursor"
		page := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		next, err := p.value(wt.Next, page)
		if err != nil {
			return "", nil, err
		}
		var until []string
		for _, c := range waitUntil(wt.Until) {
			cond, err := p.condition(c, page)
			if err != nil {
				return "", nil, err
			}
			until = append(until, cond)
		}
		yield, restart := "None", "None"
		if wt.Yield != "" {
			v, err := p.value(wt.Yield, page)
			if err != nil {
				return "", nil, fmt.Errorf("x-oa-wait yield: %w", err)
			}
			yield = "lambda s: " + v.expr()
		}
		if wt.Restart != "" {
			if restart, err = p.condition(wt.Restart, page); err != nil {
				return "", nil, fmt.Errorf("x-oa-wait restart: %w", err)
			}
		}
		fmt.Fprintf(&b, "      \"wait\": {\"start\": lambda s: %s, \"next\": lambda s: %s, \"until\": [%s], \"yield\": %s, \"restart\": %s},\n", startExpr, next.expr(), strings.Join(until, ", "), yield, restart)
	}
	if c := s.Copy; c != nil {
		sink, err := p.value(c.To, run)
		if err != nil {
			return "", nil, err
		}
		if sink.t.f.Type != "sink" || sink.t.src != nil {
			return "", nil, fmt.Errorf("x-oa-copy to %s is no sink input", c.To)
		}
		stride := ""
		for _, prm := range s.Parameters {
			if prm.Name == c.Length {
				if stride, err = p.param(prm.Value, builtin("i64"), run); err != nil {
					return "", nil, fmt.Errorf("x-oa-copy length: %w", err)
				}
			}
		}
		if stride == "" {
			return "", nil, fmt.Errorf("x-oa-copy length %s is no parameter of the step", c.Length)
		}
		parallel := "1"
		if c.Parallel != "" {
			pv, err := p.value(c.Parallel, run)
			if err != nil {
				return "", nil, err
			}
			parallel = pv.expr()
		}
		page := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		var reads []string
		for _, e := range []string{c.Data, c.Total, c.EOF, c.Pin} {
			if e == "" {
				reads = append(reads, "lambda s: True")
				continue
			}
			v, err := p.value(e, page)
			if err != nil {
				return "", nil, err
			}
			reads = append(reads, "lambda s: "+v.expr())
		}
		override[c.Offset] = "s.offset"
		fmt.Fprintf(&b, "      \"copy\": {\"to\": lambda s: %s, \"stride\": lambda s: %s, \"parallel\": lambda s: %s, \"data\": %s, \"total\": %s, \"eof\": %s, \"pin\": %s},\n",
			sink.expr(), stride, parallel, reads[0], reads[1], reads[2], reads[3])
		outScope = &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT, written: true}
	}
	if pg := s.Paginate; pg != nil {
		var start json.RawMessage
		var cursorArg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == pg.InputToken {
				cursorArg = &op.m.Args[i]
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
		startExpr, err := p.param(start, rtype{src: op.src, f: *cursorArg}, run)
		if err != nil {
			return "", nil, fmt.Errorf("inputToken start: %w", err)
		}
		override[pg.InputToken] = "s.cursor"
		page := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		items, err := p.value(pg.Items, page)
		if err != nil {
			return "", nil, err
		}
		elem, ok := element(items.t)
		if !ok {
			return "", nil, fmt.Errorf("x-oa-paginate items %s is not a list", pg.Items)
		}
		next, err := p.value(pg.OutputToken, page)
		if err != nil {
			return "", nil, err
		}
		item := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT, item: &elem}
		until, err := p.condition(pg.Until, item)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "      \"paginate\": {\n        \"start\": lambda s: %s, \"next\": lambda s: %s, \"items\": lambda s: %s or [],\n        \"until\": %s,\n", startExpr, next.expr(), items.expr(), until)
		if pg.AtEnd != "" {
			end, err := p.condition(pg.AtEnd, page)
			if err != nil {
				return "", nil, err
			}
			fmt.Fprintf(&b, "        \"at_end\": %s, \"ended\": %q,\n", end, "the pages ended before "+pg.Until)
		}
		if pg.Collect != nil {
			cv, err := p.value(pg.Collect.Value, item)
			if err != nil {
				return "", nil, err
			}
			where := "lambda s: True"
			if pg.Collect.Where != "" {
				cond, err := p.condition(pg.Collect.Where, item)
				if err != nil {
					return "", nil, err
				}
				where = "lambda s: " + cond + "[0](s)"
			}
			fmt.Fprintf(&b, "        \"collect\": lambda s: %s, \"where\": %s,\n", cv.expr(), where)
			ct := rtype{list: &cv.t}
			item.collected = &ct
		}
		b.WriteString("      },\n")
		checks, err := p.checks(s.SuccessCriteria, item, func(c string) bool { return !pageOnly(c) })
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "      \"item_checks\": %s,\n", checks)
		outScope = item
		run = page
	}
	included := ""
	if in := s.Include; in != nil {
		param, pointer, _ := strings.Cut(in.Into, "#")
		var raw json.RawMessage
		var arg *Field
		for _, prm := range s.Parameters {
			if prm.Name == param {
				raw = prm.Value
			}
		}
		for i := range op.m.Args {
			if op.m.Args[i].Name == param {
				arg = &op.m.Args[i]
			}
		}
		if raw == nil || arg == nil || strings.Count(pointer, "/") != 1 {
			return "", nil, fmt.Errorf("x-oa-include into %s names no member of a parameter of %s", in.Into, op.m.Name)
		}
		want := rtype{src: op.src, f: *arg}
		base, err := p.param(raw, want, run)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-include into: %w", err)
		}
		member, err := p.walk(pyVal{base: "x", t: want}, pointer)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-include into: %w", err)
		}
		values, err := p.value(in.Values, run)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-include values: %w", err)
		}
		name := member.path[len(member.path)-1]
		override[param] = fmt.Sprintf("_include(s, %s, %s, %s)", base, name, values.expr())
		included = "_at(s.included, " + name + ")"
	}
	args, err := p.args(s.StepID, op.m, op.src, s.Parameters, run, override, transport)
	if err != nil {
		return "", nil, err
	}
	fmt.Fprintf(&b, "      \"args\": %s,\n", args)
	checkScope := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
	keep := func(string) bool { return true }
	if s.Paginate != nil {
		keep = pageOnly
	}
	checks, err := p.checks(s.SuccessCriteria, checkScope, keep)
	if err != nil {
		return "", nil, err
	}
	if s.Include != nil {
		kept, err := p.value(s.Include.Kept, checkScope)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-include kept: %w", err)
		}
		check := fmt.Sprintf("(lambda s: s.ok and _missing(%s, %s) is None, lambda s: %q + \": \" + str(_missing(%s, %s)))", kept.expr(), included, s.Include.Cause, kept.expr(), included)
		checks = strings.TrimSuffix(checks, "]")
		if checks != "[" {
			checks += ", "
		}
		checks += check + "]"
	}
	fmt.Fprintf(&b, "      \"checks\": %s,\n", checks)
	names := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	outs := map[string]rtype{}
	var outputs []string
	for _, n := range names {
		v, err := p.value(s.Outputs[n], outScope)
		if err != nil {
			return "", nil, fmt.Errorf("output %s: %w", n, err)
		}
		outs[n] = v.t
		outputs = append(outputs, fmt.Sprintf("%q: lambda s: %s", n, v.expr()))
	}
	fmt.Fprintf(&b, "      \"outputs\": {%s},\n", strings.Join(outputs, ", "))
	if s.OnLeave != nil && s.OnLeave.Policy == "cancel" {
		leaveOp, err := resolveRecipeOp(p.g.srcs, s.OnLeave.OperationID)
		if err != nil {
			return "", nil, err
		}
		after := &pyScope{flow: w, inputs: sc.inputs, steps: map[string]map[string]rtype{}}
		for k, v := range sc.steps {
			after.steps[k] = v
		}
		after.steps[s.StepID] = outs
		largs, err := p.args("x-oa-on-leave", leaveOp.m, leaveOp.src, s.OnLeave.Parameters, after, nil, "")
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "      \"leave\": {\"client\": %q, \"method\": %q, \"args\": %s},\n", pyTransport(leaveOp.svc), pyMethodName(leaveOp.m), largs)
	}
	act := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
	var onSuccess, onFailure []string
	for _, a := range s.OnSuccess {
		when, err := p.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		if a.Type == "end" {
			onSuccess = append(onSuccess, "{\"when\": "+when+", \"end\": True}")
		} else {
			onSuccess = append(onSuccess, fmt.Sprintf("{\"when\": %s, \"goto\": %d}", when, stepIndex(w, a.StepID)))
		}
	}
	for _, a := range s.OnFailure {
		when, err := p.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		onFailure = append(onFailure, fmt.Sprintf("{\"when\": %s, \"type\": %q, \"goto\": %d, \"limit\": %d}", when, a.Type, stepIndex(w, a.StepID), a.RetryLimit))
	}
	fmt.Fprintf(&b, "      \"on_success\": [%s],\n      \"on_failure\": [%s],\n    }", strings.Join(onSuccess, ", "), strings.Join(onFailure, ", "))
	return b.String(), outs, nil
}

// pyAnnotation is a type's Python annotation and the default of a field of
// that type.
func (p *recipePy) pyAnnotation(t rtype) (string, string, error) {
	if t.list != nil {
		e, _, err := p.pyAnnotation(*t.list)
		return "list[" + strings.TrimSuffix(e, " | None") + "]", "dataclasses.field(default_factory=list)", err
	}
	if t.obj != nil {
		return "", "", fmt.Errorf("an object input is not generated for Python")
	}
	if t.src != nil {
		p.mods[t.src.name] = true
	}
	if t.src != nil && t.src.def.Struct(t.f.Type) != nil {
		return t.src.name + "." + t.f.Type + " | None", "None", nil
	}
	if t.src != nil && t.f.EnumType != nil {
		return "str | None", "None", nil
	}
	switch t.f.Type {
	case "sink":
		return "object", "None", nil
	case "string":
		return "str", `""`, nil
	case "i64", "i32":
		return "int", "0", nil
	case "bool":
		return "bool", "False", nil
	case "binary":
		return "bytes", `b""`, nil
	}
	if e := listElement(t.f.Type); e != "" && t.src != nil {
		inner := e
		if t.src.def.Struct(e) != nil {
			inner = t.src.name + "." + e
		}
		return "list[" + inner + "]", "dataclasses.field(default_factory=list)", nil
	}
	return "", "", fmt.Errorf("no Python type for %s", t.f.Type)
}

func (p *recipePy) workflow(w *recipeWorkflow) (string, error) {
	sc := &pyScope{flow: w, inputs: map[string]rtype{}, steps: map[string]map[string]rtype{}}
	name := goName(w.WorkflowID)
	var inputs []string
	if w.Inputs != nil {
		for n := range w.Inputs.Properties {
			inputs = append(inputs, n)
		}
	}
	sort.Strings(inputs)
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n@dataclasses.dataclass(kw_only=True)\nclass %sInput:\n    \"\"\"What %s takes.\"\"\"\n", name, pyName(w.WorkflowID))
	for _, n := range inputs {
		prop := w.Inputs.Properties[n]
		t, err := p.g.schemaType(prop, n)
		if err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		sc.inputs[n] = t
		ann, def, err := p.pyAnnotation(t)
		if err != nil {
			return "", fmt.Errorf("input %s: %w", n, err)
		}
		if t.src != nil && t.src.def.Struct(t.f.Type) != nil {
			ann, def = t.src.name+"."+t.f.Type, "dataclasses.field(default_factory="+t.src.name+"."+t.f.Type+")"
		}
		if prop.Description != "" {
			fmt.Fprintf(&b, "\n    # %s\n", prop.Description)
		}
		fmt.Fprintf(&b, "    %s: %s = %s\n", pyName(n), ann, def)
	}
	var steps []string
	for i := range w.Steps {
		s := &w.Steps[i]
		text, outs, err := p.step(w, s, sc)
		if err != nil {
			return "", fmt.Errorf("step %s: %w", s.StepID, err)
		}
		sc.steps[s.StepID] = outs
		steps = append(steps, text)
	}
	ops, err := p.g.services(w)
	if err != nil {
		return "", err
	}
	var clients, params []string
	for _, op := range ops {
		clients = append(clients, fmt.Sprintf("%q: %s.%sClient", pyTransport(op.svc), op.src.name, pascalCase(op.svc.Name)))
		params = append(params, pyTransport(op.svc))
	}
	outNames := make([]string, 0, len(w.Outputs))
	for n := range w.Outputs {
		outNames = append(outNames, n)
	}
	sort.Strings(outNames)
	final := &pyScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	var outputs []string
	if len(w.Steps) != 1 || w.Steps[0].Wait == nil || w.Steps[0].Wait.Yield == "" {
		fmt.Fprintf(&b, "\n\n@dataclasses.dataclass(kw_only=True)\nclass %sOutput:\n    \"\"\"What %s returns.\"\"\"\n\n", name, pyName(w.WorkflowID))
	}
	for _, n := range outNames {
		v, err := p.value(w.Outputs[n], final)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		ann, def, err := p.pyAnnotation(v.t)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		fmt.Fprintf(&b, "    %s: %s = %s\n", pyName(n), ann, def)
		outputs = append(outputs, fmt.Sprintf("%q: lambda s: %s", pyName(n), v.expr()))
	}
	fmt.Fprintf(&b, "\n\n_%s_FLOW = {\n  \"clients\": {%s},\n  \"steps\": [\n%s,\n  ],\n  \"outputs\": {%s},\n}\n", screamingName(w.WorkflowID), strings.Join(clients, ", "), strings.Join(steps, ",\n"), strings.Join(outputs, ", "))
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	if w.Steps[0].Wait != nil && w.Steps[0].Wait.Yield != "" {
		p.streams[w.WorkflowID] = true
		fmt.Fprintf(&b, "\n\ndef %s(%s, input: %sInput):\n    \"\"\"%s: %s\n\n    A generator of the values it gives; an error ends it. Each transport\n    is the frame transport of one service: %s.\n    \"\"\"\n    yield from _stream_flow(%q, _%s_FLOW, {%s}, input)\n",
			pyName(w.WorkflowID), strings.Join(params, ", "), name, w.WorkflowID, doc, strings.Join(params, ", "), w.WorkflowID, screamingName(w.WorkflowID), pyTransportDict(params))
		return b.String(), nil
	}
	fmt.Fprintf(&b, "\n\ndef %s(%s, input: %sInput) -> %sOutput:\n    \"\"\"%s: %s\n\n    Each transport is the frame transport of one service: %s. A transport\n    with call_scope() gives the whole call one waiting budget.\n    \"\"\"\n    return %sOutput(**_run_flow(%q, _%s_FLOW, {%s}, input))\n",
		pyName(w.WorkflowID), strings.Join(params, ", "), name, name, w.WorkflowID, doc, strings.Join(params, ", "), name, w.WorkflowID, screamingName(w.WorkflowID), pyTransportDict(params))
	return b.String(), nil
}

func pyTransportDict(params []string) string {
	var out []string
	for _, n := range params {
		out = append(out, strconv.Quote(n)+": "+n)
	}
	return strings.Join(out, ", ")
}

// emitRecipesPython is the module of every workflow of doc.
func emitRecipesPython(doc *recipeDoc, srcs map[string]*recipeSrc) (string, []string, error) {
	p := &recipePy{g: newRecipeGo(doc, srcs), mods: map[string]bool{}, streams: map[string]bool{}}
	var body strings.Builder
	var names []string
	for i := range doc.Workflows {
		w := &doc.Workflows[i]
		text, err := p.workflow(w)
		if err != nil {
			return "", nil, fmt.Errorf("workflow %s: %w", w.WorkflowID, err)
		}
		body.WriteString(text)
		names = append(names, goName(w.WorkflowID)+"Input", pyName(w.WorkflowID))
		if !p.streams[w.WorkflowID] {
			names = append(names, goName(w.WorkflowID)+"Output")
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\"\"\"The short calls of %s: each function runs a sequence of\nexisting calls.\n\nPreview: short calls are a preview in 0.9.1; the file format and the\ngenerated functions may change in 0.9.2.\n\"\"\"\n\nimport collections\nimport concurrent.futures\nimport copy\nimport dataclasses\nimport enum\nimport time\n\n", doc.Info.Title)
	mods := make([]string, 0, len(p.mods))
	for n := range p.mods {
		mods = append(mods, n)
	}
	sort.Strings(mods)
	for _, n := range mods {
		ns := namespaceFor(srcs[n].def.Namespaces, "python")
		pkg, mod, _ := cutLast(ns, ".")
		fmt.Fprintf(&b, "from %s import %s as %s\n", pkg, mod, n)
	}
	names = append(names, "StepError")
	sort.Strings(names)
	b.WriteString(recipesPyRuntime)
	b.WriteString(body.String())
	return b.String(), names, nil
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", s, false
	}
	return s[:i], s[i+len(sep):], true
}

func quoteJoin(names []string) string {
	var out []string
	for _, n := range names {
		out = append(out, strconv.Quote(n))
	}
	return strings.Join(out, ", ")
}

// writeRecipesPython writes the Python package of a recipes file beside the
// first source's generated Python package: <package>/recipes/_recipes.py
// holds the calls and __init__.py re-exports them, as a generated package
// re-exports its _codec.py.
func writeRecipesPython(doc *recipeDoc, sources map[string]*recipeSrc, path, out string, stdout io.Writer) error {
	ns := ""
	for _, s := range doc.SourceDescriptions {
		if src := sources[s.Name]; src != nil && src.def != nil {
			ns = namespaceFor(src.def.Namespaces, "python")
			break
		}
	}
	if ns == "" {
		return fmt.Errorf("%s: the first source declares no Python namespace", path)
	}
	parts := strings.Split(ns, ".")
	parts[len(parts)-1] = "recipes"
	dir := "py/" + strings.Join(parts, "/")
	files := []string{dir + "/__init__.py", dir + "/_recipes.py"}
	if out == "--paths" {
		_, err := fmt.Fprintln(stdout, strings.Join(files, "\n"))
		return err
	}
	body, names, err := emitRecipesPython(doc, sources)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var lines []string
	for _, n := range names {
		lines = append(lines, "    "+n+",\n")
	}
	init := fmt.Sprintf("\"\"\"%s.recipes: the generated short calls.\"\"\"\n\nfrom ._recipes import (\n%s)\n\n__all__ = [%s]\n", strings.Join(parts[:len(parts)-1], "."), strings.Join(lines, ""), quoteJoin(names))
	for i, text := range []string{banner("python", path, init), banner("python", path, body)} {
		target := filepath.Join(out, filepath.FromSlash(files[i]))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "%-12s %-16s %5d lines  %s\n", "python", files[i], strings.Count(text, "\n"), "short calls"); err != nil {
			return err
		}
	}
	return nil
}

const recipesPyRuntime = `

# What a step says when its service answers unknown_method: the running
# OpenAbstractions is older than this short call.
_NEEDS_NEWER = "` + recipeNeedsNewer + `"


class StepError(Exception):
    """A short call that stopped at one step. cause is the step's own reason
    in the service's words; error is the call's exception when the call itself
    failed. response is the step's last response when it got one, and input
    the workflow's input."""

    def __init__(self, workflow, step, operation, cause, error, response=None, input=None):
        older = type(error).__name__ == "ServiceError" and getattr(error, "code", None) == "unknown_method" or isinstance(error, StepError) and error.cause == _NEEDS_NEWER
        if older:
            cause = _NEEDS_NEWER
        text = "OpenAbstractions: " + workflow + " stopped at step " + step + " (" + operation + ")"
        if cause:
            text += ": " + cause
        if error is not None and not older:
            text += ": " + str(error)
        super().__init__(text)
        self.workflow = workflow
        self.step = step
        self.operation = operation
        self.cause = cause
        self.error = error
        self.response = response
        self.input = input


def _at(value, *fields):
    for name in fields:
        if value is None:
            return None
        value = getattr(value, name, None)
    return value


def _text(value):
    if value is None:
        return "absent"
    if isinstance(value, enum.Enum):
        return str(value.value)
    if value is True or value is False:
        return "true" if value else "false"
    return str(value)


def _cause(pointer, value, reason):
    text = pointer + " is " + _text(value)
    return text + ": " + reason if reason else text


def _first_failure(checks, s):
    for test, cause in checks:
        if not test(s):
            return cause(s)
    return ""


def _include(s, record, member, values):
    """A copy of record whose list member holds every value, kept in
    s.included for the answer's check."""
    have = list(getattr(record, member) or [])
    for v in values or []:
        if v not in have:
            have.append(v)
    s.included = dataclasses.replace(record, **{member: have})
    return s.included


def _missing(kept, sent):
    """The first value of sent that a present kept leaves out."""
    if kept is None:
        return None
    for v in sent or []:
        if v not in kept:
            return v
    return None


def _scoped(transport):
    """The transport the whole call waits on: call_scope() when the transport
    has it, so every exchange shares the caller's one budget."""
    scope = getattr(transport, "call_scope", None)
    return scope() if callable(scope) else transport


def _unwaited(transport):
    """The transport a cancel goes out on: the caller's, without the caller's
    deadline and cancellation, so a caller that stopped waiting still has its
    work cancelled. A transport without with_waiting() is used as it is."""
    waiting = getattr(transport, "with_waiting", None)
    return waiting(deadline=None, cancellation=None) if callable(waiting) else transport


def _wait_within(transport, limit):
    """A wait of at most limit milliseconds that ends before the deadline of
    the call's scope."""
    deadline = getattr(transport, "deadline", None)
    if deadline is None:
        return limit
    left = int((deadline - time.monotonic()) * 1000)
    left -= left // 10
    return max(0, min(limit, left))


class _Run:
    """The scope a workflow's expressions read."""

    def __init__(self, input, scopes):
        self.input = input
        self.scopes = scopes
        self.steps = {}
        self.response = None
        self.ok = False
        self.item = None
        self.included = None
        self.cursor = None
        self.collected = None
        self.offset = 0
        self.written = 0

    def out(self, step, name):
        return self.steps.get(step, {}).get(name)


def _keep_outputs(step, s):
    s.steps[step["id"]] = {name: read(s) for name, read in step["outputs"].items()}


def _call(step, client, s):
    args = [arg(s) for arg in step["args"]]
    s.response = getattr(client, step["method"])(*args)
    s.ok = True


def _run_step(step, client, s):
    """Runs one step and returns its cause, empty on success."""
    wait = step.get("wait")
    if wait is not None:
        s.cursor = wait["start"](s)
        while True:
            _call(step, client, s)
            failed = _first_failure(step["checks"], s)
            if failed:
                return failed
            if any(test(s) for test, _ in wait["until"]):
                _keep_outputs(step, s)
                return ""
            s.cursor = wait["next"](s)
    if "copy" in step:
        return _run_copy(step, client, s)
    page = step.get("paginate")
    if page is not None:
        s.cursor = page["start"](s)
        s.collected = []
        while True:
            _call(step, client, s)
            failed = _first_failure(step["checks"], s)
            if failed:
                return failed
            for item in page["items"](s):
                s.item = item
                if "collect" in page and page["where"](s):
                    value = page["collect"](s)
                    if value is not None:
                        s.collected.append(value)
                if page["until"][0](s):
                    unmet = _first_failure(step["item_checks"], s)
                    if unmet:
                        return unmet
                    _keep_outputs(step, s)
                    return ""
            if "at_end" in page and page["at_end"][0](s):
                return page["ended"]
            s.cursor = page["next"](s)
    _call(step, client, s)
    failed = _first_failure(step["checks"], s)
    if failed:
        return failed
    _keep_outputs(step, s)
    return ""


def _run_copy(step, client, s):
    """Reads a whole result in ranges, at most parallel at once after the
    first, and writes them in order to the sink: a function of the bytes or an
    object with write(bytes). The first range fixes the pin and the total; a
    short range drops the reads in flight and reading continues after the
    bytes written."""
    c = step["copy"]
    sink = c["to"](s)
    if sink is None:
        return "no writer receives the bytes"
    write = sink if callable(sink) else sink.write
    stride = int(c["stride"](s))
    window = max(1, int(c["parallel"](s) or 1))
    fixed = {}
    s.written = 0

    def read(offset):
        r = copy.copy(s)
        r.offset, r.response, r.ok = offset, None, False
        _call(step, client, r)
        return r

    def accept(r):
        s.response, s.ok = r.response, True
        failed = _first_failure(step["checks"], r)
        if failed:
            return False, failed
        data = c["data"](r)
        if data is None:
            return False, "the range carries no data"
        if not fixed:
            fixed.update(pin=c["pin"](r), total=int(c["total"](r)))
        elif fixed["pin"] != c["pin"](r) or fixed["total"] != int(c["total"](r)):
            return False, "the result changed during the copy"
        if data:
            write(data)
            s.written += len(data)
        return bool(c["eof"](r)), ""

    eof, failed = accept(read(0))
    if failed:
        return failed
    flight = collections.deque()
    following = s.written
    with concurrent.futures.ThreadPoolExecutor(max_workers=window) as pool:
        try:
            while not eof:
                while len(flight) < window and following < fixed["total"]:
                    flight.append((following, pool.submit(read, following)))
                    following += stride
                if not flight:
                    return "the result ended before its total"
                offset, pending = flight.popleft()
                if offset != s.written:
                    return "a range came out of order"
                eof, failed = accept(pending.result())
                if failed:
                    return failed
                if not eof and s.written != offset + stride:
                    # A short range moves every later offset.
                    for _, dropped in flight:
                        dropped.cancel()
                    concurrent.futures.wait([f for _, f in flight])
                    flight.clear()
                    following = s.written
        finally:
            for _, dropped in flight:
                dropped.cancel()
    _keep_outputs(step, s)
    return ""


def _stream_flow(name, flow, transports, input):
    """Runs a workflow whose one step yields: each response that meets the
    step's checks gives its present value, the value that meets until is the
    last, and a response that meets restart starts the follow again."""
    clients, scopes = {}, {}
    for key, client in flow["clients"].items():
        transport = transports.get(key)
        if transport is None:
            raise TypeError(name + " needs the transport " + key)
        scopes[key] = _scoped(transport)
        clients[key] = client(scopes[key])
    s = _Run(input, scopes)
    step = flow["steps"][0]
    wait, client = step["wait"], clients[step["client"]]
    s.cursor = wait["start"](s)
    while True:
        s.response, s.ok = None, False
        reason, error = "", None
        try:
            _call(step, client, s)
            if wait["restart"] is not None and wait["restart"][0](s):
                s.cursor = wait["start"](s)
                continue
            reason = _first_failure(step["checks"], s)
        except Exception as thrown:
            error = thrown
        if reason or error is not None:
            raise StepError(name, step["id"], step["op"], reason, error, s.response if s.ok else None, s.input) from error
        value = wait["yield"](s)
        if value is not None:
            yield value
        if any(test(s) for test, _ in wait["until"]):
            return
        s.cursor = wait["next"](s)


def _run_flow(name, flow, transports, input):
    """Walks one workflow's steps. When the workflow ends before its last step
    succeeds, the cancels its steps registered run on the caller's transports
    with their own budget, after the caller's cancellation too."""
    clients, late, scopes = {}, {}, {}
    for key, client in flow["clients"].items():
        transport = transports.get(key)
        if transport is None:
            raise TypeError(name + " needs the transport " + key)
        scopes[key] = _scoped(transport)
        clients[key] = client(scopes[key])
        late[key] = client(_unwaited(transport))
    s = _Run(input, scopes)
    retries = [0] * len(flow["steps"])
    leaves = []
    finished = False
    try:
        pc = 0
        while pc < len(flow["steps"]):
            step = flow["steps"][pc]
            s.response, s.ok, s.item = None, False, None
            reason, error = "", None
            try:
                reason = _run_step(step, clients[step["client"]], s)
            except Exception as thrown:
                error = thrown
            if not reason and error is None:
                leave = step.get("leave")
                if leave is not None:
                    leaves.append((late[leave["client"]], leave["method"], [arg(s) for arg in leave["args"]]))
                for action in step["on_success"]:
                    if action["when"](s):
                        pc = len(flow["steps"]) if action.get("end") else action["goto"]
                        break
                else:
                    pc += 1
                continue
            moved = False
            for action in step["on_failure"]:
                if not action["when"](s):
                    continue
                if action["type"] == "end":
                    break
                if action["type"] == "goto":
                    pc, moved = action["goto"], True
                    break
                if action["type"] == "retry" and retries[pc] < action["limit"]:
                    retries[pc] += 1
                    moved = True
                    break
            if moved:
                continue
            raise StepError(name, step["id"], step["op"], reason, error, s.response if s.ok else None, s.input) from error
        finished = True
        return {key: read(s) for key, read in flow["outputs"].items()}
    finally:
        if not finished:
            # Nobody receives a cancel's answer: the short call has already
            # returned its own result or error.
            for client, method, args in leaves:
                try:
                    getattr(client, method)(*args)
                except Exception:
                    pass
`
