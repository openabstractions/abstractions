package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The JavaScript backend of short calls. Each workflow becomes one exported
// async function
//
//	export async function <Workflow>(transports, input)
//
// where transports holds one frame transport per service the workflow calls,
// named as the Go parameters are. The module holds each workflow as a table
// of steps whose expressions are compiled to functions of the run's scope,
// and one runner that walks the table. A step that fails rejects with a
// StepError naming the workflow, the step, the operation and the step's own
// cause. A binary input is read piece by piece from a Uint8Array or any
// async iterable of byte chunks, such as a Node.js stream.

type recipeJS struct {
	g       *recipeGo
	classes map[string]string // client class name -> source name
	// texts and outTypes hold each workflow once generated; busy marks the
	// workflows being generated.
	texts    map[string]string
	outTypes map[string]map[string]rtype
	busy     map[string]bool
}

// jsVal is a JavaScript expression over the run's scope s, its type, the
// pointer that names it in a cause, and the expression of the record that
// holds its last field.
type jsVal struct {
	expr, pointer, parent string
	t, parentT            rtype
}

// jsScope is what the expressions of one place in a workflow can read.
type jsScope struct {
	flow      *recipeWorkflow
	inputs    map[string]rtype
	steps     map[string]map[string]rtype
	response  *rtype
	item      *rtype
	offset    bool
	collected *rtype
	written   bool
	outputs   map[string]rtype
}

func (j *recipeJS) walk(v jsVal, pointer string) (jsVal, error) {
	if pointer == "" {
		return v, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return jsVal{}, fmt.Errorf("JSON pointer %q must start with /", pointer)
	}
	for _, seg := range strings.Split(pointer[1:], "/") {
		if v.t.obj != nil {
			p, ok := v.t.obj.props[seg]
			if !ok {
				return jsVal{}, fmt.Errorf("%s: the object has no property %s", pointer, seg)
			}
			v = jsVal{expr: v.expr + "?.[" + strconv.Quote(seg) + "]", pointer: v.pointer + "/" + seg, t: p}
			continue
		}
		if v.t.src == nil || v.t.list != nil {
			return jsVal{}, fmt.Errorf("%s: %s is not a record", pointer, v.expr)
		}
		st := v.t.src.def.Struct(v.t.f.Type)
		if st == nil || len(st.Fields) == 0 {
			return jsVal{}, fmt.Errorf("%s: %s is not a record of its source", pointer, v.t.f.Type)
		}
		var field *Field
		for i := range st.Fields {
			if st.Fields[i].Name == seg {
				field = &st.Fields[i]
			}
		}
		if field == nil {
			return jsVal{}, fmt.Errorf("%s: record %s has no field %s", pointer, st.Name, seg)
		}
		v = jsVal{expr: v.expr + "?." + field.Ident("javascript"), pointer: v.pointer + "/" + seg,
			parent: v.expr, parentT: v.t, t: rtype{src: v.t.src, f: *field}}
	}
	return v, nil
}

func (j *recipeJS) value(e string, sc *jsScope) (jsVal, error) {
	if base, member, ok := splitStar(e); ok {
		list, err := j.value(base, sc)
		if err != nil {
			return jsVal{}, err
		}
		elem, ok := element(list.t)
		if !ok {
			return jsVal{}, fmt.Errorf("%s: %s is not a list", e, base)
		}
		m, err := j.walk(jsVal{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return jsVal{}, err
		}
		return jsVal{expr: "(" + list.expr + " ?? []).map((x) => " + m.expr + ")", pointer: e, t: rtype{list: &m.t}}, nil
	}
	head, pointer, _ := strings.Cut(e, "#")
	var v jsVal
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
			return jsVal{}, fmt.Errorf("%s: workflow %s has no input %s", e, sc.flow.WorkflowID, name)
		}
		v = jsVal{expr: "s.in?.[" + strconv.Quote(name) + "]", t: t}
	case strings.HasPrefix(head, "$steps."):
		step, out, ok := strings.Cut(strings.TrimPrefix(head, "$steps."), ".outputs.")
		if !ok {
			return jsVal{}, fmt.Errorf("%s: write $steps.<stepId>.outputs.<name>", e)
		}
		outs, known := sc.steps[step]
		if !known {
			return jsVal{}, fmt.Errorf("%s: step %s comes later or does not exist", e, step)
		}
		t, known := outs[out]
		if !known {
			return jsVal{}, fmt.Errorf("%s: step %s has no output %s", e, step, out)
		}
		v = jsVal{expr: "s.steps[" + strconv.Quote(step) + "]?.[" + strconv.Quote(out) + "]", t: t}
	case strings.HasPrefix(head, "$outputs."):
		name := strings.TrimPrefix(head, "$outputs.")
		t, ok := sc.outputs[name]
		if !ok {
			return jsVal{}, fmt.Errorf("%s: only a workflow step reads the outputs of the workflow it calls, and only those it declares", e)
		}
		v = jsVal{expr: "s.outputs?.[" + strconv.Quote(name) + "]", t: t}
	case head == "$response.body":
		if sc.response == nil {
			return jsVal{}, fmt.Errorf("%s: no response here", e)
		}
		v = jsVal{expr: "s.response", t: *sc.response}
	case head == "$x-oa-item":
		if sc.item == nil {
			return jsVal{}, fmt.Errorf("%s: only x-oa-each, and x-oa-paginate's until, collect and outputs, read the item", e)
		}
		v = jsVal{expr: "s.item", t: *sc.item}
	case head == "$x-oa-offset":
		if !sc.offset {
			return jsVal{}, fmt.Errorf("%s: only an x-oa-each step reads the offset", e)
		}
		v = jsVal{expr: "s.offset", t: builtin("i64")}
	case head == "$x-oa-written":
		if !sc.written {
			return jsVal{}, fmt.Errorf("%s: only an x-oa-copy step reads the bytes written", e)
		}
		v = jsVal{expr: "s.written", t: builtin("i64")}
	case head == "$x-oa-collected":
		if sc.collected == nil {
			return jsVal{}, fmt.Errorf("%s: only a step with x-oa-paginate collect reads it", e)
		}
		v = jsVal{expr: "s.collected", t: *sc.collected}
	default:
		return jsVal{}, fmt.Errorf("%s is not a runtime expression this generator reads", e)
	}
	v.pointer = head
	return j.walk(v, pointer)
}

// literal is a literal of type t in JavaScript: enums are their words, 64-bit
// integers are BigInt.
func (j *recipeJS) literal(t rtype, raw string) (string, error) {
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
		if raw == "true" || raw == "false" {
			return raw, nil
		}
	case "i64":
		if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return raw + "n", nil
		}
	case "i32", "i16", "byte", "double":
		if _, err := strconv.ParseFloat(raw, 64); err == nil {
			return raw, nil
		}
	case "string":
		if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
			return strconv.Quote(raw[1 : len(raw)-1]), nil
		}
	}
	return "", fmt.Errorf("%s is no literal of type %s", raw, t.f.Type)
}

// condition is one simple condition as {test, cause}: test a function of s
// to a boolean, cause the function that words it when false. A condition
// that reads the response holds only once the step got one.
func (j *recipeJS) condition(c string, sc *jsScope) (string, error) {
	if alts := alternatives(c); len(alts) > 1 {
		var conds []string
		for _, a := range alts {
			cond, err := j.condition(a, sc)
			if err != nil {
				return "", err
			}
			conds = append(conds, cond)
		}
		last := conds[len(conds)-1]
		return fmt.Sprintf("{test: (s) => [%s].some((c) => c.test(s)), cause: (s) => (%s).cause(s)}", strings.Join(conds, ", "), last), nil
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
	v, err := j.value(left, sc)
	if err != nil {
		return "", err
	}
	if right == "null" {
		// null holds for an absent value, an absent parent included.
		test, word := v.expr+" == null", " is present"
		if op == "!=" {
			test, word = v.expr+" != null", " is absent"
		}
		if strings.Contains(left, "$response") {
			test = "s.ok && " + test
		}
		return fmt.Sprintf("{test: (s) => %s, cause: (s) => %q}", test, strings.TrimPrefix(v.pointer, "$")+word), nil
	}
	var test string
	if op == "" {
		if v.t.f.Type != "bool" {
			return "", fmt.Errorf("%s: a condition without == or != reads a bool", c)
		}
		test = v.expr + " === true"
		if negate {
			test = v.expr + " === false"
		}
	} else {
		left := v.expr
		if v.t.src == nil && v.t.f.Type == "string" && strings.HasPrefix(c, "$inputs.") {
			// An absent string input reads as empty, as Go's zero value does.
			left = "(" + v.expr + " ?? \"\")"
		}
		lit, err := j.literal(v.t, right)
		if strings.HasPrefix(right, "$") {
			var r jsVal
			if r, err = j.value(right, sc); err == nil && r.t.f.Type != v.t.f.Type {
				err = fmt.Errorf("%s is no value of type %s", right, v.t.f.Type)
			}
			lit, left = "BigInt("+r.expr+" ?? 0)", "BigInt("+v.expr+" ?? 0)"
			if r.t.f.Type != "i64" && r.t.f.Type != "i32" {
				lit, left = r.expr, v.expr
			}
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", c, err)
		}
		cmp := " === "
		if op == "!=" {
			cmp = " !== "
		}
		test = left + cmp + lit
	}
	if strings.Contains(left, "$response") {
		test = "s.ok && " + test
	}
	reason := "undefined"
	if v.parent != "" && v.parentT.src != nil {
		if st := v.parentT.src.def.Struct(v.parentT.f.Type); st != nil {
			for _, f := range st.Fields {
				if (f.Name == "reason" || f.Name == "cause") && f.Type == "string" && f.Omit != "absent" {
					reason = v.parent + "?." + f.Ident("javascript")
				}
			}
		}
	}
	return fmt.Sprintf("{test: (s) => %s, cause: (s) => cause(%q, %s, %s)}", test, strings.TrimPrefix(v.pointer, "$"), v.expr, reason), nil
}

func (j *recipeJS) criteria(cs []recipeCriterion, sc *jsScope) (string, error) {
	if len(cs) == 0 {
		return "(s) => true", nil
	}
	var parts []string
	for _, c := range cs {
		cond, err := j.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		parts = append(parts, "("+cond+").test(s)")
	}
	return "(s) => " + strings.Join(parts, " && "), nil
}

func (j *recipeJS) checks(cs []recipeCriterion, sc *jsScope, keep func(string) bool) (string, error) {
	var parts []string
	for _, c := range cs {
		if !keep(c.Condition) {
			continue
		}
		cond, err := j.condition(c.Condition, sc)
		if err != nil {
			return "", err
		}
		if c.Cause != "" {
			cond = fmt.Sprintf("Object.assign(%s, {cause: () => %q})", cond, c.Cause)
		}
		parts = append(parts, cond)
	}
	return "[" + strings.Join(parts, ", ") + "]", nil
}

// args is a call's arguments in the method's order, each a function of s.
func (j *recipeJS) args(where string, m Method, src *recipeSrc, params []recipeParam, sc *jsScope, override map[string]string) (string, error) {
	byName := map[string]json.RawMessage{}
	for _, p := range params {
		if _, dup := byName[p.Name]; dup {
			return "", fmt.Errorf("%s: parameter %s given twice", where, p.Name)
		}
		byName[p.Name] = p.Value
	}
	var out []string
	for _, a := range m.Args {
		raw, ok := byName[a.Name]
		if !ok {
			return "", fmt.Errorf("%s: %s needs parameter %s", where, m.Name, a.Name)
		}
		delete(byName, a.Name)
		if o, ok := override[a.Name]; ok {
			out = append(out, "(s) => "+o)
			continue
		}
		expr, err := j.param(raw, rtype{src: src, f: a}, sc)
		if err != nil {
			return "", fmt.Errorf("%s: parameter %s: %w", where, a.Name, err)
		}
		out = append(out, "(s) => "+expr)
	}
	for name := range byName {
		return "", fmt.Errorf("%s: %s takes no parameter %s", where, m.Name, name)
	}
	return "[" + strings.Join(out, ", ") + "]", nil
}

func (j *recipeJS) param(raw json.RawMessage, want rtype, sc *jsScope) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil && strings.HasPrefix(s, "$") {
		v, err := j.value(s, sc)
		if err != nil {
			return "", err
		}
		wantGo, err := j.g.goT(want)
		if err != nil {
			return "", err
		}
		got, err := j.g.goT(v.t)
		if err != nil {
			return "", err
		}
		if got != wantGo {
			return "", fmt.Errorf("%s is %s; the argument is %s", s, got, wantGo)
		}
		return v.expr, nil
	}
	var lit any
	if err := json.Unmarshal(raw, &lit); err != nil {
		return "", err
	}
	switch l := lit.(type) {
	case string:
		return j.literal(want, "'"+l+"'")
	case float64, bool:
		return j.literal(want, string(raw))
	}
	return "", fmt.Errorf("%s is no scalar literal", raw)
}

// client is the generated client class of an operation's service.
func (j *recipeJS) client(op recipeOp) string {
	name := op.svc.Name + "Client"
	j.classes[name] = op.src.name
	return name
}

// step is one step's entry in its workflow's table.
func (j *recipeJS) step(w *recipeWorkflow, s *recipeStep, sc *jsScope) (string, map[string]rtype, error) {
	if s.Submit != nil {
		return "", nil, fmt.Errorf("x-oa-submit is not generated for JavaScript")
	}
	if s.WorkflowID != "" {
		return j.flowStep(w, s, sc)
	}
	op, err := resolveRecipeOp(j.g.srcs, s.OperationID)
	if err != nil {
		return "", nil, err
	}
	respT := rtype{src: op.src, f: op.m.Result}
	var b strings.Builder
	fmt.Fprintf(&b, "    {\n      id: %q, op: %q, client: %q, method: %q,\n", s.StepID, s.OperationID, transportName(op.svc), camelCase(op.m.Name))
	j.client(op)
	run := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	override := map[string]string{}
	outs := map[string]rtype{}
	outScope := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
	pageOnly := func(c string) bool { return !strings.Contains(c, "$x-oa-item") }
	switch {
	case s.Each != nil:
		e := s.Each
		if e.Parallel != "" {
			return "", nil, fmt.Errorf("x-oa-each parallel is not generated for JavaScript")
		}
		items, err := j.value(e.Items, run)
		if err != nil {
			return "", nil, err
		}
		run.offset = true
		among, err := j.among(e, items, run)
		if err != nil {
			return "", nil, err
		}
		if e.CutEncoded == "call" {
			call, bound, err := j.cutCall(s, op, items, among)
			if err != nil {
				return "", nil, err
			}
			run.item = &items.t
			if bound != "" {
				override[bound] = "s.item"
			}
			fmt.Fprintf(&b, "      each: {cut: 0, call: %s},\n", call)
			break
		}
		if e.Cut > 0 {
			if items.t.list != nil || items.t.src != nil || items.t.f.Type != "stream" {
				return "", nil, fmt.Errorf("x-oa-each cut reads a binary input; %s is not one", e.Items)
			}
			bin := builtin("binary")
			run.item = &bin
		} else {
			elem, ok := element(items.t)
			if !ok {
				return "", nil, fmt.Errorf("x-oa-each items %s is not a list", e.Items)
			}
			run.item = &elem
		}
		fmt.Fprintf(&b, "      each: {items: (s) => %s, cut: %d, among: %s},\n", items.expr, e.Cut, among)
	case s.Wait != nil:
		wt := s.Wait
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
		startExpr, err := j.param(start, rtype{src: op.src, f: *cursorArg}, run)
		if err != nil {
			return "", nil, fmt.Errorf("follow start: %w", err)
		}
		override[wt.Follow] = "s.cursor"
		page := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		next, err := j.value(wt.Next, page)
		if err != nil {
			return "", nil, err
		}
		var any []string
		for _, c := range waitUntil(wt.Until) {
			cond, err := j.condition(c, page)
			if err != nil {
				return "", nil, err
			}
			any = append(any, cond)
		}
		yield := "null"
		if wt.Yield != "" {
			v, err := j.value(wt.Yield, page)
			if err != nil {
				return "", nil, fmt.Errorf("x-oa-wait yield: %w", err)
			}
			yield = "(s) => " + v.expr
		}
		restart := "null"
		if wt.Restart != "" {
			cond, err := j.condition(wt.Restart, page)
			if err != nil {
				return "", nil, fmt.Errorf("x-oa-wait restart: %w", err)
			}
			restart = cond
		}
		fmt.Fprintf(&b, "      wait: {start: (s) => %s, next: (s) => %s, until: [%s], yield: %s, restart: %s},\n", startExpr, next.expr, strings.Join(any, ", "), yield, restart)
	case s.Copy != nil:
		c := s.Copy
		sink, err := j.value(c.To, run)
		if err != nil {
			return "", nil, err
		}
		if sink.t.f.Type != "sink" || sink.t.src != nil {
			return "", nil, fmt.Errorf("x-oa-copy to %s is no sink input", c.To)
		}
		var stride string
		for _, prm := range s.Parameters {
			if prm.Name == c.Length {
				if stride, err = j.param(prm.Value, builtin("i64"), run); err != nil {
					return "", nil, fmt.Errorf("x-oa-copy length: %w", err)
				}
			}
		}
		if stride == "" {
			return "", nil, fmt.Errorf("x-oa-copy length %s is no parameter of the step", c.Length)
		}
		parallel := "1n"
		if c.Parallel != "" {
			pv, err := j.value(c.Parallel, run)
			if err != nil {
				return "", nil, err
			}
			parallel = pv.expr
		}
		page := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		var reads []string
		for _, e := range []string{c.Data, c.Total, c.EOF, c.Pin} {
			if e == "" {
				reads = append(reads, "(s) => true")
				continue
			}
			v, err := j.value(e, page)
			if err != nil {
				return "", nil, err
			}
			reads = append(reads, "(s) => "+v.expr)
		}
		override[c.Offset] = "s.offset"
		fmt.Fprintf(&b, "      copy: {to: (s) => %s, stride: (s) => %s, parallel: (s) => %s, data: %s, total: %s, eof: %s, pin: %s},\n",
			sink.expr, stride, parallel, reads[0], reads[1], reads[2], reads[3])
		outScope = &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT, written: true}
	case s.Paginate != nil:
		p := s.Paginate
		var start json.RawMessage
		var cursorArg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == p.InputToken {
				cursorArg = &op.m.Args[i]
			}
		}
		if cursorArg == nil {
			return "", nil, fmt.Errorf("x-oa-paginate inputToken %s is no argument of %s", p.InputToken, op.m.Name)
		}
		for _, prm := range s.Parameters {
			if prm.Name == p.InputToken {
				start = prm.Value
			}
		}
		startExpr, err := j.param(start, rtype{src: op.src, f: *cursorArg}, run)
		if err != nil {
			return "", nil, fmt.Errorf("inputToken start: %w", err)
		}
		override[p.InputToken] = "s.cursor"
		page := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
		items, err := j.value(p.Items, page)
		if err != nil {
			return "", nil, err
		}
		elem, ok := element(items.t)
		if !ok {
			return "", nil, fmt.Errorf("x-oa-paginate items %s is not a list", p.Items)
		}
		next, err := j.value(p.OutputToken, page)
		if err != nil {
			return "", nil, err
		}
		item := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT, item: &elem}
		fmt.Fprintf(&b, "      paginate: {\n        start: (s) => %s, next: (s) => %s, items: (s) => %s ?? [],\n", startExpr, next.expr, items.expr)
		until, err := j.condition(p.Until, item)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "        until: %s,\n", until)
		if p.AtEnd != "" {
			end, err := j.condition(p.AtEnd, page)
			if err != nil {
				return "", nil, err
			}
			fmt.Fprintf(&b, "        atEnd: %s, ended: %q,\n", end, "the pages ended before "+p.Until)
		}
		if p.Collect != nil {
			cv, err := j.value(p.Collect.Value, item)
			if err != nil {
				return "", nil, err
			}
			where := "(s) => true"
			if p.Collect.Where != "" {
				cond, err := j.condition(p.Collect.Where, item)
				if err != nil {
					return "", nil, err
				}
				where = "(s) => (" + cond + ").test(s)"
			}
			fmt.Fprintf(&b, "        collect: (s) => %s, where: %s,\n", cv.expr, where)
			ct := rtype{list: &cv.t}
			item.collected = &ct
		}
		b.WriteString("      },\n")
		checks, err := j.checks(s.SuccessCriteria, item, func(c string) bool { return !pageOnly(c) })
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "      itemChecks: %s,\n", checks)
		outScope = item
		run = page
	}
	included, err := j.include(s, op, run, override)
	if err != nil {
		return "", nil, err
	}
	args, err := j.args(s.StepID, op.m, op.src, s.Parameters, run, override)
	if err != nil {
		return "", nil, err
	}
	fmt.Fprintf(&b, "      args: %s,\n", args)
	checkScope := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT, item: run.item, offset: run.offset}
	keep := func(string) bool { return true }
	if s.Paginate != nil {
		keep = pageOnly
	}
	checks, err := j.checks(s.SuccessCriteria, checkScope, keep)
	if err != nil {
		return "", nil, err
	}
	if s.Include != nil {
		kept, err := j.value(s.Include.Kept, checkScope)
		if err != nil {
			return "", nil, fmt.Errorf("x-oa-include kept: %w", err)
		}
		check := fmt.Sprintf("{test: (s) => s.ok && missing(%s, %s) === undefined, cause: (s) => %q + ': ' + missing(%s, %s)}", kept.expr, included, s.Include.Cause, kept.expr, included)
		checks = strings.TrimSuffix(checks, "]")
		if checks != "[" {
			checks += ", "
		}
		checks += check + "]"
	}
	fmt.Fprintf(&b, "      checks: %s,\n", checks)
	names := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	var outputs []string
	for _, n := range names {
		v, err := j.value(s.Outputs[n], outScope)
		if err != nil {
			return "", nil, fmt.Errorf("output %s: %w", n, err)
		}
		outs[n] = v.t
		if s.Each != nil && slices.Contains(s.Each.PerRun, n) {
			outs[n] = rtype{list: &v.t}
		}
		outputs = append(outputs, fmt.Sprintf("%q: (s) => %s", n, v.expr))
	}
	fmt.Fprintf(&b, "      outputs: {%s},\n", strings.Join(outputs, ", "))
	if s.OnLeave != nil && s.OnLeave.Policy == "cancel" {
		leaveOp, err := resolveRecipeOp(j.g.srcs, s.OnLeave.OperationID)
		if err != nil {
			return "", nil, err
		}
		after := &jsScope{flow: w, inputs: sc.inputs, steps: map[string]map[string]rtype{}}
		for k, v := range sc.steps {
			after.steps[k] = v
		}
		after.steps[s.StepID] = outs
		largs, err := j.args("x-oa-on-leave", leaveOp.m, leaveOp.src, s.OnLeave.Parameters, after, nil)
		if err != nil {
			return "", nil, err
		}
		j.client(leaveOp)
		fmt.Fprintf(&b, "      leave: {client: %q, method: %q, args: %s},\n", transportName(leaveOp.svc), camelCase(leaveOp.m.Name), largs)
	}
	act := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, response: &respT}
	var onSuccess, onFailure []string
	for _, a := range s.OnSuccess {
		when, err := j.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		if a.Type == "end" {
			onSuccess = append(onSuccess, "{when: "+when+", end: true}")
		} else {
			onSuccess = append(onSuccess, fmt.Sprintf("{when: %s, goto: %d}", when, stepIndex(w, a.StepID)))
		}
	}
	for _, a := range s.OnFailure {
		when, err := j.criteria(a.Criteria, act)
		if err != nil {
			return "", nil, err
		}
		onFailure = append(onFailure, fmt.Sprintf("{when: %s, type: %q, goto: %d, limit: %d}", when, a.Type, stepIndex(w, a.StepID), a.RetryLimit))
	}
	fmt.Fprintf(&b, "      onSuccess: [%s],\n      onFailure: [%s],\n    }", strings.Join(onSuccess, ", "), strings.Join(onFailure, ", "))
	return b.String(), outs, nil
}

// include sets override to the x-oa-include parameter with the values
// added, kept in s.included for the answer's check, and returns the
// JavaScript expression of the list sent. into names one member.
func (j *recipeJS) include(s *recipeStep, op recipeOp, sc *jsScope, override map[string]string) (string, error) {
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
	if raw == nil || arg == nil || strings.Count(pointer, "/") != 1 {
		return "", fmt.Errorf("x-oa-include into %s names no member of a parameter of %s", in.Into, op.m.Name)
	}
	want := rtype{src: op.src, f: *arg}
	base, err := j.param(raw, want, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	member, err := j.walk(jsVal{expr: "x", t: want}, pointer)
	if err != nil {
		return "", fmt.Errorf("x-oa-include into: %w", err)
	}
	values, err := j.value(in.Values, sc)
	if err != nil {
		return "", fmt.Errorf("x-oa-include values: %w", err)
	}
	name := strings.TrimPrefix(member.expr, "x?.")
	override[param] = fmt.Sprintf("(s.included = includeValues(%s, %q, %s))", base, name, values.expr)
	return "s.included?." + name, nil
}

// among is the among member of an x-oa-each step: the member and the
// function of s to the values it keeps, or null.
func (j *recipeJS) among(e *recipeEach, items jsVal, sc *jsScope) (string, error) {
	for member, listExpr := range e.Among {
		elem, ok := element(items.t)
		if !ok {
			return "", fmt.Errorf("x-oa-each among: items %s is not a list", e.Items)
		}
		m, err := j.walk(jsVal{expr: "x", t: elem}, "/"+member)
		if err != nil {
			return "", fmt.Errorf("x-oa-each among: %w", err)
		}
		values, err := j.value(listExpr, sc)
		if err != nil {
			return "", err
		}
		if _, ok := element(values.t); !ok {
			return "", fmt.Errorf("x-oa-each among: %s is not a list", listExpr)
		}
		return fmt.Sprintf("{member: (x) => %s, values: (s) => %s}", m.expr, values.expr), nil
	}
	return "null", nil
}

// cutCall is the call member of an x-oa-each step with cutEncoded call. The
// run goes to the parameter whose value is $x-oa-item, returned as bound, or
// into one list field of a record argument; the member holds the argument's
// index, the field, the record's encoder, the field's declared length, the
// items, and how each output joins over the runs.
func (j *recipeJS) cutCall(s *recipeStep, op recipeOp, items jsVal, among string) (string, string, error) {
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
		if rest, ok := strings.CutPrefix(s.Each.Items, v); ok && len(rest) > 1 && (rest[0] == '.' || rest[0] == '#') {
			param, field = p.Name, strings.TrimPrefix(rest[1:], "/")
		}
	}
	elem, ok := element(items.t)
	if !ok {
		return "", "", fmt.Errorf("x-oa-each cutEncoded call: items %s is not a list", s.Each.Items)
	}
	respT := rtype{src: op.src, f: op.m.Result}
	probe := &jsScope{flow: nil, inputs: map[string]rtype{}, steps: map[string]map[string]rtype{}, response: &respT}
	names := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	perRun := map[string]bool{}
	for _, n := range s.Each.PerRun {
		perRun[n] = true
	}
	var kinds []string
	for _, n := range names {
		v, err := j.value(s.Outputs[n], probe)
		if err != nil {
			return "", "", fmt.Errorf("output %s: %w", n, err)
		}
		kind := "first"
		if perRun[n] {
			kind = "each"
		} else if _, isList := element(v.t); isList {
			kind = "join"
		} else if v.t.src != nil && (v.t.f.Type == "i64" || v.t.f.Type == "i32") {
			kind = "sum"
		}
		kinds = append(kinds, fmt.Sprintf("%q: %q", n, kind))
	}
	join := strings.Join(kinds, ", ")
	if bound != "" {
		var arg *Field
		for i := range op.m.Args {
			if op.m.Args[i].Name == bound {
				arg = &op.m.Args[i]
			}
		}
		if arg == nil {
			return "", "", fmt.Errorf("x-oa-each cutEncoded call: %s is no argument of %s", bound, op.m.Name)
		}
		if elem.f.Type != "string" && elem.f.Type != "binary" || elem.list != nil || elem.obj != nil {
			return "", "", fmt.Errorf("x-oa-each cutEncoded call: a run bound to $x-oa-item is a list of strings or binaries")
		}
		return fmt.Sprintf("{arg: -1, items: (s) => %s, among: %s, limit: %d, kinds: {%s}}", items.expr, among, listLimit(*arg), join), bound, nil
	}
	if param == "" || strings.ContainsAny(field, "./#[") || among != "null" {
		return "", "", fmt.Errorf("x-oa-each cutEncoded call: items %s must be one field of a record parameter of the step, or a parameter takes $x-oa-item", s.Each.Items)
	}
	index := -1
	var arg Field
	for i, a := range op.m.Args {
		if a.Name == param {
			index, arg = i, a
		}
	}
	if index < 0 || op.src.def.Struct(arg.Type) == nil {
		return "", "", fmt.Errorf("x-oa-each cutEncoded call: %s is not a record argument of %s", param, op.m.Name)
	}
	st := op.src.def.Struct(arg.Type)
	ident, limit := "", 0
	for _, f := range st.Fields {
		if f.Name == field {
			ident, limit = f.Ident("javascript"), listLimit(f)
		}
	}
	encode := "encode" + goName(arg.Type)
	j.classes[encode] = op.src.name
	return fmt.Sprintf("{arg: %d, field: %q, encode: %s, limit: %d, kinds: {%s}}", index, ident, encode, limit, join), "", nil
}

// flowStep is the table entry of a step that calls another workflow of the
// file with the step's parameters as its inputs.
func (j *recipeJS) flowStep(w *recipeWorkflow, s *recipeStep, sc *jsScope) (string, map[string]rtype, error) {
	if s.Paginate != nil || s.OnLeave != nil || s.Each != nil && (s.Each.CutEncoded != "" || s.Each.Cut != 0 || len(s.Outputs) != 0) {
		return "", nil, fmt.Errorf("a workflow step takes no x-oa-paginate or x-oa-on-leave, and its x-oa-each runs over a list and keeps no outputs")
	}
	callee, owner, src, err := j.g.callee(s.WorkflowID)
	if err != nil {
		return "", nil, err
	}
	outTypes := j.outTypes[callee.WorkflowID]
	flow := fmt.Sprintf("flow: () => [%q, %sFlow]", s.WorkflowID, s.WorkflowID)
	if src != "" {
		if j.g.srcs[src].js == "" {
			return "", nil, fmt.Errorf("source %s has no --js-import", src)
		}
		j.classes[callee.WorkflowID] = src
		outTypes = owner.outTypes[callee.WorkflowID]
		flow = "call: " + callee.WorkflowID
	} else if err := j.ensure(s.WorkflowID); err != nil {
		return "", nil, err
	}
	each := ""
	if e := s.Each; e != nil {
		items, err := j.value(e.Items, sc)
		if err != nil {
			return "", nil, err
		}
		elem, ok := element(items.t)
		if !ok {
			return "", nil, fmt.Errorf("x-oa-each items %s is not a list", e.Items)
		}
		among, err := j.among(e, items, sc)
		if err != nil {
			return "", nil, err
		}
		parallel := "1"
		switch p := e.Parallel; {
		case p == "":
		case strings.HasPrefix(p, "$"):
			v, err := j.value(p, sc)
			if err != nil || v.t.f.Type != "i64" {
				return "", nil, fmt.Errorf("x-oa-each parallel %s is no integer input", p)
			}
			parallel = "Number(" + v.expr + " ?? 1)"
		default:
			if n, err := strconv.Atoi(p); err != nil || n < 1 {
				return "", nil, fmt.Errorf("x-oa-each parallel %q is a positive integer or an integer input", p)
			}
			parallel = p
		}
		each = fmt.Sprintf("\n      each: {items: (s) => %s, among: %s, parallel: (s) => %s},", items.expr, among, parallel)
		sc = &jsScope{flow: sc.flow, inputs: sc.inputs, steps: sc.steps, item: &elem, offset: true}
	}
	var inputs []string
	for _, p := range s.Parameters {
		var prop *recipeSchema
		if callee.Inputs != nil {
			prop = callee.Inputs.Properties[p.Name]
		}
		if prop == nil {
			return "", nil, fmt.Errorf("workflow %s has no input %s", callee.WorkflowID, p.Name)
		}
		t, err := j.g.schemaType(prop, p.Name)
		if err != nil {
			return "", nil, err
		}
		expr, err := j.param(p.Value, t, sc)
		if err != nil {
			return "", nil, fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		inputs = append(inputs, fmt.Sprintf("%q: %s", p.Name, expr))
	}
	sort.Strings(inputs)
	res := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps, outputs: outTypes, item: sc.item, offset: sc.offset}
	checks, err := j.checks(s.SuccessCriteria, res, func(string) bool { return true })
	if err != nil {
		return "", nil, err
	}
	names := make([]string, 0, len(s.Outputs))
	for n := range s.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	outs := map[string]rtype{}
	var outputs []string
	for _, n := range names {
		v, err := j.value(s.Outputs[n], res)
		if err != nil {
			return "", nil, fmt.Errorf("output %s: %w", n, err)
		}
		outs[n] = v.t
		outputs = append(outputs, fmt.Sprintf("%q: (s) => %s", n, v.expr))
	}
	var onSuccess, onFailure []string
	for _, a := range s.OnSuccess {
		when, err := j.criteria(a.Criteria, res)
		if err != nil {
			return "", nil, err
		}
		if a.Type == "end" {
			onSuccess = append(onSuccess, "{when: "+when+", end: true}")
		} else {
			onSuccess = append(onSuccess, fmt.Sprintf("{when: %s, goto: %d}", when, stepIndex(w, a.StepID)))
		}
	}
	for _, a := range s.OnFailure {
		when, err := j.criteria(a.Criteria, res)
		if err != nil {
			return "", nil, err
		}
		onFailure = append(onFailure, fmt.Sprintf("{when: %s, type: %q, goto: %d, limit: %d}", when, a.Type, stepIndex(w, a.StepID), a.RetryLimit))
	}
	text := fmt.Sprintf("    {\n      id: %q, op: %q, %s,%s\n      inputs: (s) => ({%s}),\n      checks: %s,\n      outputs: {%s},\n      onSuccess: [%s],\n      onFailure: [%s],\n    }",
		s.StepID, "workflow "+s.WorkflowID, flow, each, strings.Join(inputs, ", "), checks, strings.Join(outputs, ", "), strings.Join(onSuccess, ", "), strings.Join(onFailure, ", "))
	return text, outs, nil
}

// ensure generates one workflow, once, before any workflow that calls it.
func (j *recipeJS) ensure(id string) error {
	if _, done := j.texts[id]; done {
		return nil
	}
	if j.busy[id] {
		return fmt.Errorf("workflow %s calls itself through its steps", id)
	}
	j.busy[id] = true
	text, err := j.workflow(j.g.flows[id])
	if err != nil {
		return fmt.Errorf("workflow %s: %w", id, err)
	}
	j.texts[id] = text
	return nil
}

func (j *recipeJS) workflow(w *recipeWorkflow) (string, error) {
	sc := &jsScope{flow: w, inputs: map[string]rtype{}, steps: map[string]map[string]rtype{}}
	if w.Inputs != nil {
		for n, p := range w.Inputs.Properties {
			t, err := j.g.schemaType(p, n)
			if err != nil {
				return "", fmt.Errorf("input %s: %w", n, err)
			}
			sc.inputs[n] = t
		}
	}
	var steps []string
	for i := range w.Steps {
		s := &w.Steps[i]
		text, outs, err := j.step(w, s, sc)
		if err != nil {
			return "", fmt.Errorf("step %s: %w", s.StepID, err)
		}
		sc.steps[s.StepID] = outs
		steps = append(steps, text)
	}
	ops, err := j.g.services(w)
	if err != nil {
		return "", err
	}
	var clients []string
	for _, op := range ops {
		clients = append(clients, fmt.Sprintf("%s: %s", transportName(op.svc), j.client(op)))
	}
	names := make([]string, 0, len(w.Outputs))
	for n := range w.Outputs {
		names = append(names, n)
	}
	sort.Strings(names)
	final := &jsScope{flow: w, inputs: sc.inputs, steps: sc.steps}
	var outputs []string
	j.outTypes[w.WorkflowID] = map[string]rtype{}
	for _, n := range names {
		v, err := j.value(w.Outputs[n], final)
		if err != nil {
			return "", fmt.Errorf("output %s: %w", n, err)
		}
		j.outTypes[w.WorkflowID][n] = v.t
		outputs = append(outputs, fmt.Sprintf("%q: (s) => %s", n, v.expr))
	}
	doc := strings.TrimSpace(w.Summary + " " + w.Description)
	var b strings.Builder
	fmt.Fprintf(&b, "\nconst %sFlow = {\n  clients: {%s},\n  steps: [\n%s,\n  ],\n  outputs: {%s},\n};\n\n", w.WorkflowID, strings.Join(clients, ", "), strings.Join(steps, ",\n"), strings.Join(outputs, ", "))
	var inputs []string
	for n := range sc.inputs {
		inputs = append(inputs, n)
	}
	sort.Strings(inputs)
	runner, gives := "runFlow", ""
	if w.Steps[0].Wait != nil && w.Steps[0].Wait.Yield != "" {
		runner, gives = "streamFlow", " It returns an async iterator of the values it gives; an error ends it."
	}
	fmt.Fprintf(&b, "/** %s: %s\n *\n * transports names one frame transport per service: %s. input holds %s.%s */\nexport function %s(transports, input) {\n  return %s(%q, %sFlow, transports, input);\n}\n",
		w.WorkflowID, doc, strings.Join(transportNames(ops), ", "), strings.Join(inputs, ", "), gives, w.WorkflowID, runner, w.WorkflowID, w.WorkflowID)
	return b.String(), nil
}

func transportNames(ops []recipeOp) []string {
	var out []string
	for _, op := range ops {
		out = append(out, transportName(op.svc))
	}
	return out
}

// emitRecipesJS is the module of every workflow of doc. imports maps each
// source to the module specifier of its generated client.
func emitRecipesJS(doc *recipeDoc, srcs map[string]*recipeSrc, imports map[string]string) (string, error) {
	j := &recipeJS{g: newRecipeGo(doc, srcs), classes: map[string]string{},
		texts: map[string]string{}, outTypes: map[string]map[string]rtype{}, busy: map[string]bool{}}
	if err := j.g.loadSubs(); err != nil {
		return "", err
	}
	var body strings.Builder
	for i := range doc.Workflows {
		if err := j.ensure(doc.Workflows[i].WorkflowID); err != nil {
			return "", err
		}
		body.WriteString(j.texts[doc.Workflows[i].WorkflowID])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// The short calls of %s: each function runs a sequence of\n// existing calls.\n//\n// Preview: short calls are a preview in 0.9.1; the file format and the\n// generated functions may change in 0.9.2.\n", doc.Info.Title)
	bySource := map[string][]string{}
	for class, src := range j.classes {
		bySource[src] = append(bySource[src], class)
	}
	srcNames := make([]string, 0, len(bySource))
	for n := range bySource {
		srcNames = append(srcNames, n)
	}
	sort.Strings(srcNames)
	for _, n := range srcNames {
		sort.Strings(bySource[n])
		fmt.Fprintf(&b, "import {%s} from %q;\n", strings.Join(bySource[n], ", "), imports[n])
	}
	b.WriteString(recipesJSRuntime)
	b.WriteString(recipesJSFrame)
	b.WriteString(body.String())
	return b.String(), nil
}

const recipesJSRuntime = `
const NEEDS_NEWER = '` + recipeNeedsNewer + `';

/** A short call that stopped at one step. cause is the step's own reason in
 * the service's words; error is the call's error when the call itself failed.
 * response is the step's last response when it got one, and input the
 * workflow's input. */
export class StepError extends Error {
  constructor(workflow, step, operation, cause, error) {
    // A service that answers unknown_method runs an OpenAbstractions older
    // than this short call.
    const older = error?.name === 'ServiceError' && error.code === 'unknown_method' || error?.name === 'StepError' && error.reason === NEEDS_NEWER;
    if (older) cause = NEEDS_NEWER;
    let text = 'OpenAbstractions: ' + workflow + ' stopped at step ' + step + ' (' + operation + ')';
    if (cause) text += ': ' + cause;
    if (error && !older) text += ': ' + (error?.message ?? String(error));
    super(text, error ? {cause: error} : undefined);
    this.name = 'StepError';
    this.workflow = workflow;
    this.step = step;
    this.operation = operation;
    this.reason = cause;
    this.error = error;
  }
}

function cause(pointer, value, reason) {
  const text = pointer + ' is ' + (value === undefined || value === null ? 'absent' : String(value));
  return reason ? text + ': ' + reason : text;
}

function firstFailure(checks, s) {
  for (const check of checks) if (!check.test(s)) return check.cause(s);
  return '';
}

// includeValues is a copy of record whose list member holds every value.
function includeValues(record, member, values) {
  const list = [...(record?.[member] ?? [])];
  for (const v of values ?? []) if (!list.includes(v)) list.push(v);
  return {...record, [member]: list};
}

// missing is the first value of sent that a present kept leaves out.
function missing(kept, sent) {
  if (kept === undefined || kept === null) return undefined;
  return (sent ?? []).find((v) => !kept.includes(v));
}

function flowClients(name, flow, transports) {
  const clients = {};
  for (const [key, Client] of Object.entries(flow.clients)) {
    if (!transports?.[key]) throw new TypeError(name + ' needs transports.' + key);
    clients[key] = new Client(transports[key]);
  }
  return clients;
}

// streamFlow runs a workflow whose one step yields: each response that
// meets the step's checks gives its present value, and the value that meets
// until is the last. A response that meets restart starts the follow again.
async function* streamFlow(name, flow, transports, input) {
  const clients = flowClients(name, flow, transports);
  const step = flow.steps[0], w = step.wait, client = clients[step.client];
  const s = {in: input ?? {}, steps: {}};
  s.cursor = w.start(s);
  for (;;) {
    let reason = '', error = null;
    s.ok = false;
    try {
      s.response = await client[step.method](...step.args.map((arg) => arg(s)));
      s.ok = true;
      if (w.restart?.test(s)) {
        s.cursor = w.start(s);
        continue;
      }
      reason = firstFailure(step.checks, s);
    } catch (thrown) {
      error = thrown;
    }
    if (reason || error) throw Object.assign(new StepError(name, step.id, step.op, reason, error), {response: s.ok ? s.response : undefined, input: s.in});
    const value = w.yield(s);
    if (value !== undefined && value !== null) yield value;
    if (w.until.some((c) => c.test(s))) return;
    s.cursor = w.next(s);
  }
}

// pieces yields source in pieces of at most cut bytes, holding one piece at
// a time: a Uint8Array is cut in place, an async iterable is read chunk by
// chunk.
async function* pieces(source, cut) {
  if (source instanceof Uint8Array) {
    for (let at = 0; at < source.length; at += cut) yield source.subarray(at, at + cut);
    return;
  }
  if (source == null || typeof source[Symbol.asyncIterator] !== 'function' && typeof source[Symbol.iterator] !== 'function') {
    throw new TypeError('a binary input is a Uint8Array or an async iterable of byte chunks');
  }
  let piece = new Uint8Array(cut), filled = 0;
  for await (let chunk of source) {
    if (typeof chunk === 'string') chunk = new TextEncoder().encode(chunk);
    while (chunk.length) {
      const take = Math.min(cut - filled, chunk.length);
      piece.set(chunk.subarray(0, take), filled);
      filled += take;
      chunk = chunk.subarray(take);
      if (filled === cut) {
        yield piece;
        piece = new Uint8Array(cut);
        filled = 0;
      }
    }
  }
  if (filled) yield piece.subarray(0, filled);
}

function keepOutputs(step, s) {
  const out = {};
  for (const [name, read] of Object.entries(step.outputs)) out[name] = read(s);
  s.steps[step.id] = out;
}

// runStep runs one step and returns its cause, empty on success.
async function runStep(step, client, s) {
  const call = async () => {
    const response = await client[step.method](...step.args.map((arg) => arg(s)));
    s.response = response;
    s.ok = true;
  };
  if (step.each?.call) return runCut(step, client, s);
  if (step.each) {
    s.offset = 0n;
    const source = among(step.each.among, step.each.items(s), s);
    const runs = step.each.cut ? pieces(source, step.each.cut) : (source ?? []);
    for await (const item of runs) {
      s.item = item;
      await call();
      const failed = firstFailure(step.checks, s);
      if (failed) return failed;
      s.offset += step.each.cut ? BigInt(item.length) : 1n;
    }
    keepOutputs(step, s);
    return '';
  }
  if (step.wait) {
    const w = step.wait;
    s.cursor = w.start(s);
    for (;;) {
      await call();
      const failed = firstFailure(step.checks, s);
      if (failed) return failed;
      if (w.until.some((c) => c.test(s))) {
        keepOutputs(step, s);
        return '';
      }
      s.cursor = w.next(s);
    }
  }
  if (step.copy) return runCopy(step, client, s);
  if (step.paginate) {
    const p = step.paginate;
    s.cursor = p.start(s);
    s.collected = [];
    for (;;) {
      await call();
      const failed = firstFailure(step.checks, s);
      if (failed) return failed;
      for (const item of p.items(s)) {
        s.item = item;
        if (p.collect && p.where(s)) {
          const value = p.collect(s);
          if (value !== undefined && value !== null) s.collected.push(value);
        }
        if (p.until.test(s)) {
          const unmet = firstFailure(step.itemChecks, s);
          if (unmet) return unmet;
          keepOutputs(step, s);
          return '';
        }
      }
      if (p.atEnd && p.atEnd.test(s)) return p.ended;
      s.cursor = p.next(s);
    }
  }
  await call();
  const failed = firstFailure(step.checks, s);
  if (failed) return failed;
  keepOutputs(step, s);
  return '';
}

// runCopy reads a whole result in ranges, at most parallel at once after
// the first, and writes them in order to the sink: a function or an object
// whose write(bytes) may return a promise. The first range fixes the pin and
// the total; a short range drops the reads in flight and reading continues
// after the bytes written.
async function runCopy(step, client, s) {
  const c = step.copy;
  const sink = c.to(s);
  if (sink == null) return 'no writer receives the bytes';
  const write = typeof sink === 'function' ? sink : (bytes) => sink.write(bytes);
  const stride = BigInt(c.stride(s));
  const window = Math.max(1, Number(c.parallel(s) ?? 1n));
  const read = async (offset) => {
    const r = {...s, offset};
    r.response = await client[step.method](...step.args.map((arg) => arg(r)));
    r.ok = true;
    return r;
  };
  let pin, total, first = true;
  s.written = 0n;
  const accept = async (r) => {
    s.response = r.response;
    s.ok = true;
    const failed = firstFailure(step.checks, r);
    if (failed) return [false, failed];
    const data = c.data(r);
    if (data == null) return [false, 'the range carries no data'];
    if (first) {
      [pin, total, first] = [c.pin(r), BigInt(c.total(r)), false];
    } else if (pin !== c.pin(r) || total !== BigInt(c.total(r))) {
      return [false, 'the result changed during the copy'];
    }
    if (data.length) {
      await write(data);
      s.written += BigInt(data.length);
    }
    return [Boolean(c.eof(r)), ''];
  };
  let [eof, failed] = await accept(await read(0n));
  if (failed) return failed;
  let flight = [];
  let next = s.written;
  try {
    while (!eof) {
      while (flight.length < window && next < total) {
        const offset = next;
        const pending = read(offset);
        pending.catch(() => {});
        flight.push({offset, pending});
        next += stride;
      }
      if (!flight.length) return 'the result ended before its total';
      const {offset, pending} = flight.shift();
      if (offset !== s.written) return 'a range came out of order';
      [eof, failed] = await accept(await pending);
      if (failed) return failed;
      if (!eof && s.written !== offset + stride) {
        // A short range moves every later offset.
        await Promise.allSettled(flight.map((f) => f.pending));
        flight = [];
        next = s.written;
      }
    }
  } finally {
    await Promise.allSettled(flight.map((f) => f.pending));
  }
  keepOutputs(step, s);
  return '';
}

// runCalled runs a step that calls another workflow of the module with the
// same transports and returns its cause, empty on success.
async function runCalled(step, transports, s) {
  const called = (input) => {
    if (step.call) return step.call(transports, input);
    const [name, flow] = step.flow();
    return runFlow(name, flow, transports, input);
  };
  if (step.each) {
    // At most parallel runs at once; the first failure stops new runs and
    // is the step's failure once the running ones end.
    const items = among(step.each.among, step.each.items(s), s) ?? [];
    let next = 0, reason = '', error = null;
    const worker = async () => {
      while (!reason && !error && next < items.length) {
        const at = next++;
        const r = {...s, item: items[at], offset: BigInt(at)};
        try {
          r.outputs = await called(step.inputs(r));
          const failed = firstFailure(step.checks, r);
          if (failed && !reason && !error) reason = failed;
        } catch (thrown) {
          if (!reason && !error) error = thrown;
        }
      }
    };
    await Promise.all(Array.from({length: Math.max(1, step.each.parallel(s))}, worker));
    if (error) throw error;
    if (reason) return reason;
    keepOutputs(step, s);
    return '';
  }
  s.outputs = await called(step.inputs(s));
  const failed = firstFailure(step.checks, s);
  if (failed) return failed;
  keepOutputs(step, s);
  return '';
}

// runFlow walks one workflow's steps. When the workflow ends before its
// last step succeeds, the cancels its steps registered run unawaited, on the
// caller's transports without the caller's deadline and cancellation, so a
// caller that stopped waiting still has its work cancelled.
async function runFlow(name, flow, transports, input) {
  const clients = flowClients(name, flow, transports), late = {};
  for (const [key, Client] of Object.entries(flow.clients)) {
    late[key] = new Client(typeof transports[key].withWaiting === 'function' ? transports[key].withWaiting({}) : transports[key]);
  }
  const s = {in: input ?? {}, steps: {}};
  const retries = flow.steps.map(() => 0);
  const leaves = [];
  let finished = false;
  try {
    let pc = 0;
    steps: while (pc < flow.steps.length) {
      const step = flow.steps[pc];
      s.response = undefined;
      s.ok = false;
      s.item = undefined;
      s.outputs = undefined;
      let reason = '', error = null;
      try {
        reason = step.flow ? await runCalled(step, transports, s) : await runStep(step, clients[step.client], s);
      } catch (thrown) {
        error = thrown;
      }
      if (!reason && !error) {
        if (step.leave) {
          const leave = step.leave, args = leave.args.map((arg) => arg(s));
          leaves.push(() => late[leave.client][leave.method](...args));
        }
        for (const action of step.onSuccess) {
          if (!action.when(s)) continue;
          if (action.end) break steps;
          pc = action.goto;
          continue steps;
        }
        pc++;
        continue;
      }
      for (const action of step.onFailure) {
        if (!action.when(s)) continue;
        if (action.type === 'end') break;
        if (action.type === 'goto') {
          pc = action.goto;
          continue steps;
        }
        if (action.type === 'retry' && retries[pc] < action.limit) {
          retries[pc]++;
          continue steps;
        }
      }
      throw Object.assign(new StepError(name, step.id, step.op, reason, error), {response: s.ok ? s.response : undefined, input: s.in});
    }
    finished = true;
    const out = {};
    for (const [key, read] of Object.entries(flow.outputs)) out[key] = read(s);
    return out;
  } finally {
    if (!finished) {
      // Nobody receives a cancel's answer: the short call has already
      // returned its own result or error.
      for (const leave of leaves) Promise.resolve().then(leave).catch(() => {});
    }
  }
}
`

// recipesJSFrame is the runner of a step that cuts its items by encoded size.
const recipesJSFrame = `
// frameBytes is one IPC frame: identity's ipc_default_max_frame.
const frameBytes = ` + "1048576" + `;

// among keeps the items whose member holds one of the values a, or every
// item with no a.
function among(a, items, s) {
  if (!a) return items;
  const keep = new Set(a.values(s) ?? []);
  return (items ?? []).filter((x) => keep.has(a.member(x)));
}

// listBytes is at most the bytes a list of strings or byte arrays takes in
// the compact encoding.
function listBytes(run) {
  let n = 6;
  for (const x of run) n += 5 + (typeof x === 'string' ? new TextEncoder().encode(x).length : x.length);
  return n;
}

// runCut runs a step once per run of its items. A run closes when the next
// item would make the request fail to encode within one frame or pass the
// field's declared length; an item that fails alone is a run of its own. A
// list output joins the runs' lists, an integer output sums them, an "each"
// output lists every run's value, and any other output is the first run's.
async function runCut(step, client, s) {
  const c = step.each.call;
  const bound = c.arg < 0;
  const whole = bound ? undefined : step.args[c.arg](s);
  const all = bound ? among(c.among, c.items(s), s) ?? [] : whole?.[c.field] ?? [];
  const fits = (run) => {
    if (c.limit && run.length > c.limit) return false;
    if (bound) return listBytes(run) <= frameBytes;
    try { return c.encode({...whole, [c.field]: run}).length <= frameBytes; }
    catch (error) { if (error?.word === 'encoded_size' || error?.word === 'bad_value') return false; throw error; }
  };
  const out = {};
  for (const [name, kind] of Object.entries(c.kinds)) out[name] = kind === 'join' || kind === 'each' ? [] : kind === 'sum' ? 0n : undefined;
  s.offset = 0n;
  for (let start = 0; start < all.length;) {
    let end = start + 1;
    while (end < all.length && fits(all.slice(start, end + 1))) end++;
    s.item = all.slice(start, end);
    const request = bound ? undefined : {...whole, [c.field]: s.item};
    s.response = await client[step.method](...step.args.map((arg, i) => (i === c.arg ? request : arg(s))));
    s.ok = true;
    const failed = firstFailure(step.checks, s);
    if (failed) return failed;
    for (const [name, read] of Object.entries(step.outputs)) {
      const value = read(s);
      if (c.kinds[name] === 'join') for (const v of value ?? []) out[name].push(v);
      else if (c.kinds[name] === 'sum') out[name] += BigInt(value ?? 0);
      else if (c.kinds[name] === 'each') out[name].push(value);
      else if (start === 0) out[name] = value;
    }
    s.offset += BigInt(end - start);
    start = end;
  }
  s.steps[step.id] = out;
  return '';
}
`
