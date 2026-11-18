package main

import (
	"fmt"
	"strings"
)

func validateObserveNames(svc Service) error {
	spelling := []func(Method) string{func(m Method) string { return goName(m.Name) }, cppMethod, pyMethodName, func(m Method) string { return camelCase(m.Name) }, func(m Method) string { return rustIdent(m.Name) }}
	for lane, name := range spelling {
		helpers := map[string]bool{}
		for _, m := range svc.Methods {
			if m.Observe == "" {
				continue
			}
			helper := name(Method{Name: m.Name + "Pages"})
			if lane == 0 {
				helper = goName(m.Name) + "Pages"
			}
			if helpers[helper] {
				return fmt.Errorf("generated observe helper collides with %s", helper)
			}
			helpers[helper] = true
			for _, other := range svc.Methods {
				if name(other) == helper {
					return fmt.Errorf("generated observe helper collides with %s", helper)
				}
			}
		}
	}
	return nil
}

// An observation says how a follower reads its outcomes with observe_on, the
// comma-separated members of the result's closed outcome enum after which it
// asks again from the answer's cursor, and observe_gap, the member after which
// it asks again from a fresh snapshot. Like list and parked they are compiler
// metadata: no wire shape and no definition hash changes.
func parseObserveOutcomes(m *Method, ann map[string]string) error {
	on, hasOn := ann["observe_on"]
	gap, hasGap := ann["observe_gap"]
	if (hasOn || hasGap) && m.Observe == "" {
		return fmt.Errorf("observe_on and observe_gap need observe")
	}
	if hasGap && (!hasOn || gap == "") {
		return fmt.Errorf("observe_gap needs observe_on and a member name")
	}
	if hasOn {
		for _, w := range strings.Split(on, ",") {
			if w = strings.TrimSpace(w); w == "" || w == gap {
				return fmt.Errorf("observe_on names members other than the gap")
			} else {
				m.ObserveOn = append(m.ObserveOn, w)
			}
		}
	}
	m.ObserveGap = gap
	return nil
}

// observeOutcome is the closed outcome enum field an observation with
// observe_on reads.
func observeOutcome(s *Definition, m Method) (Field, error) {
	if st := listResult(s, m); st != nil {
		for _, f := range st.Fields {
			if f.Name == "outcome" && f.Omit == "never" {
				if en := s.Enum(f.Type); en != nil && en.Ann["unknown"] == "refuse" {
					members := map[string]bool{}
					for _, mem := range en.Members {
						members[mem.Name] = true
					}
					for _, w := range append(append([]string{}, m.ObserveOn...), m.ObserveGap) {
						if w != "" && !members[w] {
							return f, fmt.Errorf("observe outcome %s has no member %s", f.Type, w)
						}
					}
					return f, nil
				}
			}
		}
	}
	return Field{}, fmt.Errorf("observe_on needs a required closed enum result field outcome")
}

// observeOutcomeField is the outcome field emission reads; validateObserve
// checked it through observeOutcome when the definition was parsed.
func observeOutcomeField(s *Definition, m Method) Field {
	if st := listResult(s, m); st != nil {
		for _, f := range st.Fields {
			if f.Name == "outcome" {
				return f
			}
		}
	}
	panic("observe_on without an outcome field") // Parsing validated it.
}

// Observation metadata maps existing fields; it adds no wire carrier.
func validateObserve(s *Definition, m Method) error {
	if m.Oneway || s.Struct(m.Result.Type) == nil {
		return fmt.Errorf("observe needs a record reply")
	}
	cursor, next, wait := observeFields(s, m)
	if cursor.Name == "" || cursor.Type != "string" || cursor.Omit != "never" {
		return fmt.Errorf("observe needs required string argument %q", m.Observe)
	}
	if next.Name == "" || next.Type != "string" || next.Omit != "never" {
		return fmt.Errorf("observe_next needs required string result field %q", m.ObserveNext)
	}
	if wait.Name == "" || wait.Type != "i64" || wait.Omit != "never" {
		return fmt.Errorf("observe needs required i64 wait_ms argument")
	}
	if len(m.ObserveOn) > 0 {
		if _, err := observeOutcome(s, m); err != nil {
			return err
		}
	}
	return nil
}

var observeRangeExceptions = []struct{ wire, method, min, max string }{
	// Published @1 states this bound in its normative doc only; a range
	// annotation adds bad_value decoding to a published codec (CONV-V1).
	{"abstraction.config/observer@1", "Observe", "0", "30000"},
}

func observeWaitRange(svc Service, m Method, wait Field) (check, error) {
	var declared *check
	for i := range wait.Checks {
		if c := &wait.Checks[i]; c.Kind == checkRange && c.Element == "" {
			declared = c
			break
		}
	}
	for _, row := range observeRangeExceptions {
		if svc.WireName == row.wire && m.Name == row.method {
			if declared != nil {
				return check{}, fmt.Errorf("stale observation range exception %s.%s: method now declares a range", row.wire, row.method)
			}
			return check{Kind: checkRange, Min: row.min, Max: row.max}, nil
		}
	}
	if declared == nil {
		return check{}, fmt.Errorf("%s.%s: observe wait_ms requires a declared range or an exact published exception", svc.WireName, m.Name)
	}
	return *declared, nil
}

// Generation checks the complete definition before selected() projects it.
// Historical --hash/--compat parsing keeps its existing wire-shape language.
func validateObserveMethodRanges(s *Definition) error {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if m.Observe != "" {
				_, _, wait := observeFields(s, m)
				if _, err := observeWaitRange(svc, m, wait); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Every direct backend emission shares the same ordinary error boundary.
func checkedEmitter(emit func(*Definition) string) func(*Definition) (string, error) {
	return func(s *Definition) (string, error) {
		if err := validateObserveMethodRanges(s); err != nil {
			return "", err
		}
		return emit(s), nil
	}
}

func validateObserveRanges(s *Definition) error {
	if err := validateObserveMethodRanges(s); err != nil {
		return err
	}
	for _, row := range observeRangeExceptions {
		owner, _, _ := strings.Cut(row.wire, "/")
		owned := false
		for _, namespace := range s.Namespaces {
			owned = owned || namespace == owner
		}
		if !owned {
			continue
		}
		found := false
		for _, svc := range s.Services {
			for _, m := range svc.Methods {
				if svc.WireName == row.wire && m.Name == row.method && m.Observe != "" {
					found = true
					_, _, wait := observeFields(s, m)
					if _, err := observeWaitRange(svc, m, wait); err != nil {
						return err
					}
				}
			}
		}
		if !found {
			return fmt.Errorf("stale observation range exception %s.%s: owning definition no longer declares this observation", row.wire, row.method)
		}
	}
	return nil
}

func observeFields(s *Definition, m Method) (cursor, next, wait Field) {
	for _, f := range m.Args {
		if f.Name == m.Observe {
			cursor = f
		}
		if f.Name == "wait_ms" {
			wait = f
		}
	}
	st := s.Struct(m.Result.Type)
	if imported, ok := s.importedRecord(m.Result.Type); ok {
		st = imported.Def.Struct(imported.Name)
	}
	if st != nil {
		for _, f := range st.Fields {
			if f.Name == m.ObserveNext {
				next = f
			}
		}
	}
	return
}

func observeRangef(b *strings.Builder, svc Service, m Method, wait Field, lang, format string, args ...any) {
	c, err := observeWaitRange(svc, m, wait)
	if err != nil {
		panic(err)
	} // Generation validates the complete definition before emission.
	min, max := c.Min, c.Max
	if min == "" {
		min = "-9223372036854775808"
	}
	if max == "" {
		max = "9223372036854775807"
	}
	bounds := min + ".." + max
	if lang == "cpp" {
		if min == "-9223372036854775808" {
			min = cppInt64(min)
		}
		if max == "9223372036854775807" {
			max = cppInt64(max)
		}
	}
	invalid := "invalid_request"
	if strings.HasSuffix(svc.WireName, "@2") {
		for _, code := range svc.ErrorCodes {
			if code == "invalid" {
				invalid = code
			}
		}
	}
	if invalid == "invalid" {
		format = strings.ReplaceAll(format, "raise ValueError(", `raise ServiceError("invalid", `)
		format = strings.ReplaceAll(format, "throw new RangeError(", `throw new ServiceError("invalid", `)
		format = strings.ReplaceAll(format, "throw std::invalid_argument(", `throw ServiceError("invalid", `)
	}
	format = strings.NewReplacer("@min@", min, "@max@", max, "@range@", bounds, "@invalid@", invalid).Replace(format)
	fmt.Fprintf(b, format, args...)
}

func observeLocal(m Method, lang, name string) string {
	for {
		used := false
		for _, f := range m.Args {
			n := f.Ident(lang)
			if lang == "go" {
				n = goParam(f, goReservedLocals)
			}
			if lang == "cpp" {
				n = cppParam(f)
			}
			if n == name {
				used = true
			}
		}
		if !used {
			return name
		}
		name += "_"
	}
}

func goObserve(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.Observe == "" {
		return
	}
	cursor, next, wait := observeFields(s, m)
	yield, page, err := observeLocal(m, "go", "_observeYield"), observeLocal(m, "go", "_observePage"), observeLocal(m, "go", "_observeErr")
	var args []string
	for _, f := range m.Args {
		args = append(args, goParam(f, goReservedLocals))
	}
	result := goType(s, m.Result)
	if len(m.ObserveOn) > 0 {
		goFollow(b, s, svc, m)
		return
	}
	fmt.Fprintf(b, "// %sPages yields one bounded observation per request. A later range resumes\n// at the last successful cursor after an error; no call is retried inside a request.\nfunc(c *%sClient)%sPages(%s)func(func(%s,error)bool){return func(%s func(%s,error)bool){\n", goName(m.Name), svc.Name, goName(m.Name), goArgs(s, m, true), result, yield, result)
	observeRangef(b, svc, m, wait, "go", "if %s<@min@||%s>@max@{var %s %s;%s(%s,&ServiceError{Code:\"@invalid@\",Message:\"observe wait_ms is @range@\"});return}\n", goParam(wait, goReservedLocals), goParam(wait, goReservedLocals), page, result, yield, page)
	fmt.Fprintf(b, "for{%s,%s:=c.%s(%s);if %s==nil{%s=%s.%s};if !%s(%s,%s)||%s!=nil{return}}}}\n", page, err, goName(m.Name), strings.Join(args, ","), err, goParam(cursor, goReservedLocals), page, exported(next.Ident("go")), yield, page, err, err)
}

// observeFollowDoc is the documentation of an observation's pages helper with
// observe_on, worded once for every language.
func observeFollowDoc(m Method, pages string) []string {
	gap := "It has no gap outcome."
	if m.ObserveGap != "" {
		gap = fmt.Sprintf("After %s it asks again from an empty cursor, a fresh snapshot; when it gave", m.ObserveGap)
	}
	out := []string{
		fmt.Sprintf("%s gives every answer of %s that is %s, and asks again from its", pages, m.Name, strings.Join(m.ObserveOn, " or ")),
		"cursor. " + gap,
	}
	if m.ObserveGap != "" {
		out = append(out, "answers since the last fresh snapshot it reports ListRestart first: drop them.",
			fmt.Sprintf("A %s directly after a fresh snapshot ends it with ListRefusal \"stalled\".", m.ObserveGap))
	}
	return append(out, "Another outcome ends it with ListRefusal. A call's error comes back unchanged,",
		"and the next step asks again from the last answer's cursor; no call is retried",
		"inside a step. The client's deadline and cancel apply; the helper adds no time",
		"and no limit.")
}

// goFollow is the pages helper of an observation with observe_on.
func goFollow(b *strings.Builder, s *Definition, svc Service, m Method) {
	cursor, next, wait := observeFields(s, m)
	outcome := observeOutcomeField(s, m)
	l := func(name string) string { return observeLocal(m, "go", name) }
	yield, page, failure, zero, held, restarted := l("_observeYield"), l("_observePage"), l("_observeErr"), l("_observeZero"), l("_observeHeld"), l("_observeRestarted")
	var args []string
	for _, f := range m.Args {
		args = append(args, goParam(f, goReservedLocals))
	}
	result := goType(s, m.Result)
	helper := goName(m.Name) + "Pages"
	b.WriteString(commentLines("// ", observeFollowDoc(m, helper)))
	fmt.Fprintf(b, "func(c *%sClient)%s(%s)func(func(%s,error)bool){return func(%s func(%s,error)bool){\n", svc.Name, helper, goArgs(s, m, true), result, yield, result)
	observeRangef(b, svc, m, wait, "go", "if %s<@min@||%s>@max@{var %s %s;%s(%s,&ServiceError{Code:\"@invalid@\",Message:\"observe wait_ms is @range@\"});return}\n", goParam(wait, goReservedLocals), goParam(wait, goReservedLocals), page, result, yield, page)
	fmt.Fprintf(b, "var %s %s\n%s,%s:=false,false\n_,_=%s,%s\nfor{\n%s,%s:=c.%s(%s)\nif %s!=nil{%s(%s,%s);return}\n", zero, result, held, restarted, held, restarted, page, failure, goName(m.Name), strings.Join(args, ","), failure, yield, page, failure)
	fmt.Fprintf(b, "switch %s.%s.String(){\ncase %s:\n%s=false\n", page, exported(outcome.Ident("go")), goQuotedList(m.ObserveOn), restarted)
	if m.ObserveGap != "" {
		fmt.Fprintf(b, "case %q:\nif %s{%s(%s,&ListRefusal{Service:%q,Method:%q,Outcome:\"stalled\",Page:%s});return}\n%s,%s=true,\"\"\nif %s{%s=false;if !%s(%s,&ListRestart{Service:%q,Method:%q}){return}}\ncontinue\n", m.ObserveGap, restarted, yield, zero, svc.WireName, m.Name, page, restarted, goParam(cursor, goReservedLocals), held, held, yield, zero, svc.WireName, m.Name)
	}
	fmt.Fprintf(b, "default:\n%s(%s,&ListRefusal{Service:%q,Method:%q,Outcome:%s.%s.String(),Page:%s});return\n}\n", yield, zero, svc.WireName, m.Name, page, exported(outcome.Ident("go")), page)
	fmt.Fprintf(b, "%s=true\n%s=%s.%s\nif !%s(%s,nil){return}\n}}}\n", held, goParam(cursor, goReservedLocals), page, exported(next.Ident("go")), yield, page)
}

func goQuotedList(words []string) string {
	var q []string
	for _, w := range words {
		q = append(q, fmt.Sprintf("%q", w))
	}
	return strings.Join(q, ",")
}

func pyObserve(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.Observe == "" {
		return
	}
	cursor, next, wait := observeFields(s, m)
	client, page, iterator := observeLocal(m, "python", "_observe_client"), observeLocal(m, "python", "_observe_page"), observeLocal(m, "python", "_ObservePages")
	fmt.Fprintf(b, "\n    def %s(self", pyMethodName(Method{Name: m.Name + "Pages"}))
	var args []string
	for _, f := range m.Args {
		fmt.Fprintf(b, ", %s: %s", f.Ident("python"), pyServiceType(s, f))
		args = append(args, f.Ident("python"))
	}
	if len(m.ObserveOn) > 0 {
		follow := observeLocal(m, "python", "_observe_cursor")
		var call []string
		for _, f := range m.Args {
			if f.Name == cursor.Name {
				call = append(call, follow)
			} else {
				call = append(call, f.Ident("python"))
			}
		}
		var words []string
		for _, w := range m.ObserveOn {
			words = append(words, fmt.Sprintf("%q, ", w))
		}
		gap := "None"
		if m.ObserveGap != "" {
			gap = fmt.Sprintf("%q", m.ObserveGap)
		}
		observeRangef(b, svc, m, wait, "python", "):\n        \"\"\"%s\"\"\"\n        if type(%s) is not int or not @min@ <= %s <= @max@:\n            raise ValueError(\"observe wait_ms is @range@\")\n        return _ListItems(lambda %s: self.%s(%s), %q, %q, (%s), None, %q, None, %s, %s, True)\n", strings.Join(observeFollowDoc(m, pyMethodName(Method{Name: m.Name + "Pages"})), "\n        "), wait.Ident("python"), wait.Ident("python"), follow, pyMethodName(m), strings.Join(call, ", "), svc.WireName, m.Name, strings.Join(words, ""), next.Ident("python"), cursor.Ident("python"), gap)
		return
	}
	observeRangef(b, svc, m, wait, "python", "):\n        if type(%s) is not int or not @min@ <= %s <= @max@:\n            raise ValueError(\"observe wait_ms is @range@\")\n        %s = self\n        class %s:\n            def __iter__(self): return self\n            def __next__(self):\n                nonlocal %s\n                %s = %s.%s(%s)\n                %s = %s.%s\n                return %s\n        return %s()\n", wait.Ident("python"), wait.Ident("python"), client, iterator, cursor.Ident("python"), page, client, pyMethodName(m), strings.Join(args, ", "), cursor.Ident("python"), page, next.Ident("python"), page, iterator)
}

func jsObserve(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.Observe == "" {
		return
	}
	cursor, next, wait := observeFields(s, m)
	client, page, tail, closed := observeLocal(m, "javascript", "_observeClient"), observeLocal(m, "javascript", "_observePage"), observeLocal(m, "javascript", "_observeTail"), observeLocal(m, "javascript", "_observeClosed")
	pending := observeLocal(m, "javascript", "_observePending")
	if len(m.ObserveOn) > 0 {
		follow := observeLocal(m, "javascript", "_observeCursor")
		var call []string
		for _, f := range m.Args {
			if f.Name == cursor.Name {
				call = append(call, follow)
			} else {
				call = append(call, f.Ident("javascript"))
			}
		}
		gap := "null"
		if m.ObserveGap != "" {
			gap = fmt.Sprintf("%q", m.ObserveGap)
		}
		b.WriteString(commentLines("  // ", observeFollowDoc(m, camelCase(m.Name+"Pages"))))
		observeRangef(b, svc, m, wait, "javascript", "  %s(%s) {\n    if (typeof %s!==\"bigint\" || %s < @min@n || %s > @max@n) throw new RangeError(\"observe wait_ms is @range@\");\n    return new _ListItems((%s) => this.%s(%s), %q, %q, [%s], null, %q, null, %s, %s, true);\n  }\n", camelCase(m.Name+"Pages"), jsParams(m), wait.Ident("javascript"), wait.Ident("javascript"), wait.Ident("javascript"), follow, camelCase(m.Name), strings.Join(call, ", "), svc.WireName, m.Name, goQuotedList(m.ObserveOn), next.Ident("javascript"), cursor.Ident("javascript"), gap)
		return
	}
	observeRangef(b, svc, m, wait, "javascript", "\n  %s(%s) {\n    if (typeof %s!==\"bigint\" || %s < @min@n || %s > @max@n) throw new RangeError(\"observe wait_ms is @range@\");\n    const %s=this; let %s=Promise.resolve(), %s=false;\n    return { [Symbol.asyncIterator]() { return this; },\n      next() { const %s=%s.then(async()=>{ if(%s)return {done:true,value:undefined}; const %s=await %s.%s(%s); %s=%s[%q];return {done:false,value:%s}; }); %s=%s.catch(()=>{});return %s; },\n      async return() { %s=true;return {done:true,value:undefined}; } };\n  }\n", camelCase(m.Name+"Pages"), jsParams(m), wait.Ident("javascript"), wait.Ident("javascript"), wait.Ident("javascript"), client, tail, closed, pending, tail, closed, page, client, camelCase(m.Name), jsParams(m), cursor.Ident("javascript"), page, next.Ident("javascript"), page, tail, pending, pending, closed)
}

func rsObserve(b *strings.Builder, s *Definition, svc Service) {
	for _, m := range svc.Methods {
		if m.Observe == "" {
			continue
		}
		cursor, next, wait := observeFields(s, m)
		invalid, closed := observeLocal(m, "rust", "_observe_invalid"), observeLocal(m, "rust", "_observe_closed")
		result, page := observeLocal(m, "rust", "_observe_result"), observeLocal(m, "rust", "_observe_page")
		var args []string
		for _, f := range m.Args {
			arg := f.Ident("rust")
			copy := f.Type == "i64" || f.Type == "bool" || (f.EnumType != nil && !f.EnumList && f.EnumType.Ann["unknown"] == "refuse")
			if !copy {
				arg += ".clone()"
			}
			args = append(args, arg)
		}
		if len(m.ObserveOn) > 0 {
			rsFollow(b, s, svc, m)
			continue
		}
		fmt.Fprintf(b, "\nimpl<T: FrameTransport> %sClient<T> {\n    pub fn %s(&self%s) -> impl ::std::iter::Iterator<Item=::std::result::Result<%s,CallError<T::Error>>> + '_ {\n", svc.Name, rustIdent(m.Name+"Pages"), rsServiceArgs(s, m), rsServiceResult(s, m))
		observeRangef(b, svc, m, wait, "rust", "        let mut %s=%s; let mut %s=!(@min@..=@max@).contains(&%s); let mut %s=false;\n        ::std::iter::from_fn(move || {\n            if %s {return None;}\n            if %s {%s=false;%s=true;return Some(Err(CallError::Dispatch(\"@invalid@\")));}\n            let %s=self.%s(%s);\n            if let Ok(ref %s)=%s {%s=%s.%s.clone();}\n            Some(%s)\n        })\n    }\n}\n", cursor.Ident("rust"), cursor.Ident("rust"), invalid, wait.Ident("rust"), closed, closed, invalid, invalid, closed, result, rustIdent(m.Name), strings.Join(args, ","), page, result, cursor.Ident("rust"), page, next.Ident("rust"), result)
	}
}

// rsFollow is the pages helper of an observation with observe_on.
func rsFollow(b *strings.Builder, s *Definition, svc Service, m Method) {
	cursor, next, wait := observeFields(s, m)
	outcome := observeOutcomeField(s, m)
	l := func(name string) string { return observeLocal(m, "rust", name) }
	invalid, done, held, restarted, page := l("_observe_invalid"), l("_observe_done"), l("_observe_held"), l("_observe_restarted"), l("_observe_page")
	var args []string
	for _, f := range m.Args {
		arg := f.Ident("rust")
		copy := f.Type == "i64" || f.Type == "bool" || (f.EnumType != nil && !f.EnumList && f.EnumType.Ann["unknown"] == "refuse")
		if !copy {
			arg += ".clone()"
		}
		args = append(args, arg)
	}
	pageT := rsServiceResult(s, m)
	var words []string
	for _, w := range m.ObserveOn {
		words = append(words, fmt.Sprintf("%q", w))
	}
	fmt.Fprintf(b, "\nimpl<T: FrameTransport> %sClient<T> {\n", svc.Name)
	b.WriteString(commentLines("    /// ", observeFollowDoc(m, rustIdent(m.Name+"Pages"))))
	fmt.Fprintf(b, "    pub fn %s(&self%s) -> impl ::std::iter::Iterator<Item=::std::result::Result<%s,ListError<CallError<T::Error>,%s>>> + '_ {\n", rustIdent(m.Name+"Pages"), rsServiceArgs(s, m), pageT, pageT)
	observeRangef(b, svc, m, wait, "rust", "        let mut %s=%s; let mut %s=!(@min@..=@max@).contains(&%s);\n", cursor.Ident("rust"), cursor.Ident("rust"), invalid, wait.Ident("rust"))
	// Only a gap asks again within one step; without one the step is a block.
	repeat := ""
	if m.ObserveGap != "" {
		repeat = "loop "
	}
	fmt.Fprintf(b, "        let (mut %s, mut %s, mut %s) = (false, false, false);\n        ::std::iter::from_fn(move || %s{\n            if %s {return None;}\n", done, held, restarted, repeat, done)
	observeRangef(b, svc, m, wait, "rust", "            if %s {%s=false;%s=true;return Some(Err(ListError::Call(CallError::Dispatch(\"@invalid@\"))));}\n", invalid, invalid, done)
	// A call's error leaves the follower at the last cursor for its next step.
	fmt.Fprintf(b, "            let %s = match self.%s(%s) {\n                Ok(%s) => %s,\n                Err(e) => return Some(Err(ListError::Call(e))),\n            };\n", page, rustIdent(m.Name), strings.Join(args, ","), page, page)
	fmt.Fprintf(b, "            match %s.%s.as_str() {\n                %s => %s = false,\n", page, outcome.Ident("rust"), strings.Join(words, " | "), restarted)
	if m.ObserveGap != "" {
		fmt.Fprintf(b, "                %q => {\n                    if %s {\n                        %s = true;\n                        return Some(Err(ListError::Refused(\"stalled\", Box::new(%s))));\n                    }\n                    %s = true;\n                    %s.clear();\n                    if %s {\n                        %s = false;\n                        return Some(Err(ListError::Restarted));\n                    }\n                    continue;\n                }\n", m.ObserveGap, restarted, done, page, restarted, cursor.Ident("rust"), held, held)
	}
	fmt.Fprintf(b, "                outcome => {\n                    %s = true;\n                    return Some(Err(ListError::Refused(outcome, Box::new(%s))));\n                }\n            }\n", done, page)
	last := "Some(Ok(%s))\n"
	if repeat != "" {
		last = "return Some(Ok(%s));\n"
	}
	fmt.Fprintf(b, "            %s = true;\n            let _ = (%s, %s);\n            %s = %s.%s.clone();\n            "+last+"        })\n    }\n}\n", held, held, restarted, cursor.Ident("rust"), page, next.Ident("rust"), page)
}

func cppObserve(b *strings.Builder, s *Definition, svc Service) {
	for _, m := range svc.Methods {
		if m.Observe == "" {
			continue
		}
		cursor, next, wait := observeFields(s, m)
		var args []string
		for _, f := range m.Args {
			args = append(args, "args->"+f.Ident("cpp"))
		}
		local := observeLocal(m, "cpp", "_observe_args")
		if len(m.ObserveOn) > 0 {
			follow, read := observeLocal(m, "cpp", "observe_cursor"), observeLocal(m, "cpp", "observe_read")
			var captures, call []string
			for _, f := range m.Args {
				if f.Name == cursor.Name {
					call = append(call, follow)
					continue
				}
				captures = append(captures, cppParam(f))
				call = append(call, cppParam(f))
			}
			pageT := cppReturn(s, m)
			gap := "nullptr"
			if m.ObserveGap != "" {
				gap = fmt.Sprintf("%q", m.ObserveGap)
			}
			b.WriteString(commentLines("// ", observeFollowDoc(m, cppMethod(Method{Name: m.Name + "Pages"}))))
			observeRangef(b, svc, m, wait, "cpp", "auto %s(%s){if(%s<@min@||%s>@max@)throw std::invalid_argument(\"observe wait_ms is @range@\");", cppMethod(Method{Name: m.Name + "Pages"}), cppArgs(s, m), cppParam(wait), cppParam(wait))
			fmt.Fprintf(b, "auto %s=[%s](const std::string& %s){return this->%s(%s);};return detail::ListItems<%s,%s,decltype(%s)>(%s,%q,%q,{%s},[](std::vector<%s>& out,%s& page){out.clear();out.push_back(std::move(page));},&%s::%s,nullptr,%s,%s,true);}\n", read, strings.Join(append([]string{"this"}, captures...), ","), follow, cppMethod(m), strings.Join(call, ","), pageT, pageT, read, read, svc.WireName, m.Name, goQuotedList(m.ObserveOn), pageT, pageT, pageT, next.Ident("cpp"), cppParam(cursor), gap)
			continue
		}
		observeRangef(b, svc, m, wait, "cpp", "auto %s(%s){if(%s<@min@||%s>@max@)throw std::invalid_argument(\"observe wait_ms is @range@\");detail::%s %s;\n", cppMethod(Method{Name: m.Name + "Pages"}), cppArgs(s, m), cppParam(wait), cppParam(wait), argsName(svc, m), local)
		for _, f := range m.Args {
			fmt.Fprintf(b, "%s.%s=%s;\n", local, f.Ident("cpp"), cppParam(f))
		}
		fmt.Fprintf(b, "using PageType=%s;struct Range {struct End{};struct Iterator {%sClient* client;detail::%s* args;PageType* value;bool* closed;\nIterator& operator++(){if(!*closed){auto page=client->%s(%s);args->%s=page.%s;*value=page;}return *this;}\nconst PageType& operator*()const{return *value;}bool operator!=(End)const{return !*closed;}void close(){*closed=true;}\n};%sClient* client;detail::%s args;PageType value{};bool closed=false;Iterator begin(){Iterator it{client,&args,&value,&closed};++it;return it;}End end(){return {};}};return Range{this,%s};}\n", cppReturn(s, m), svc.Name, argsName(svc, m), cppMethod(m), strings.Join(args, ","), cursor.Ident("cpp"), next.Ident("cpp"), svc.Name, argsName(svc, m), local)
	}
}
