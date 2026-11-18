package main

import (
	"fmt"
	"strings"
)

// listRest is m without its cursor argument: the arguments a list helper takes.
func listRest(m Method) Method {
	rest := m
	rest.Args = nil
	for _, f := range m.Args {
		if f.Name != m.List {
			rest.Args = append(rest.Args, f)
		}
	}
	return rest
}

func goListTypes(b *strings.Builder, s *Definition) {
	if !hasList(s) {
		return
	}
	b.WriteString(`// ListRestart is a list helper's report of a gap after it gave items: the next
// step reads the list again from its first item. Drop what this reading gave.
type ListRestart struct{ Service, Method string }

func (e *ListRestart) Error() string {
	return e.Service + " " + e.Method + ": the list restarts after a gap"
}

// ListRefusal ends a list helper when a page answers Outcome, which is neither
// the list's page word nor gap, or "stalled": a page whose next cursor is the
// one just asked for, or a gap directly after a restart. Page is that page
// record.
type ListRefusal struct {
	Service, Method, Outcome string
	Page                     interface{}
}

func (e *ListRefusal) Error() string {
	return e.Service + " " + e.Method + ": list refused: " + e.Outcome
}
`)
}

func goList(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.List == "" {
		return
	}
	shape, err := listFields(s, m)
	if err != nil {
		panic(err) // Parsing validated every list method.
	}
	l := func(name string) string { return observeLocal(m, "go", name) }
	yield, zero, cursor, held, page, failure, item, out := l("_listYield"), l("_listZero"), l("_listCursor"), l("_listHeld"), l("_listPage"), l("_listErr"), l("_listItem"), l("_listOut")
	restarted := l("_listRestarted")
	// A gap directly after a restart, with no page between, ends the list.
	gap := func(outcome string) string {
		return fmt.Sprintf("switch %s.%s.String() {\ncase %q:\n%s = false\ncase \"gap\":\nif %s {\n%s(%s, &ListRefusal{Service: %q, Method: %q, Outcome: \"stalled\", Page: %s})\nreturn\n}\n%s, %s = true, \"\"\nif %s {\n%s = false\nif !%s(%s, &ListRestart{Service: %q, Method: %q}) {\nreturn\n}\n}\ncontinue\n", page, outcome, shape.page, restarted, restarted, yield, zero, svc.WireName, m.Name, page, restarted, cursor, held, held, yield, zero, svc.WireName, m.Name)
	}
	// A page whose next cursor is the one just asked for ends the list.
	stalled := func(next string) string {
		return fmt.Sprintf("if %s.%s == %s {\n%s(%s, &ListRefusal{Service: %q, Method: %q, Outcome: \"stalled\", Page: %s})\nreturn\n}\n", page, next, cursor, yield, zero, svc.WireName, m.Name, page)
	}
	rest := listRest(m)
	var call, names []string
	for _, f := range m.Args {
		if f.Name == m.List {
			call = append(call, cursor)
			continue
		}
		call = append(call, goParam(f, goReservedLocals))
		names = append(names, goParam(f, goReservedLocals))
	}
	helpers := listHelperNames(m)[0]
	end := ""
	if shape.end != nil {
		end = fmt.Sprintf("%s.%s || ", page, exported(shape.end.Ident("go")))
	}
	outcome, next := exported(shape.outcome.Ident("go")), exported(shape.next.Ident("go"))
	pageT := goType(s, m.Result)
	b.WriteString(commentLines("// ", listPagesDoc(m, helpers[2])))
	fmt.Fprintf(b, "func (c *%sClient) %s(%s) func(func(%s, error) bool) {\n", svc.Name, helpers[2], goArgs(s, rest, true), pageT)
	fmt.Fprintf(b, "return func(%s func(%s, error) bool) {\nvar %s %s\n%s, %s, %s := \"\", false, false\nfor {\n", yield, pageT, zero, pageT, cursor, held, restarted)
	fmt.Fprintf(b, "%s, %s := c.%s(%s)\nif %s != nil {\n%s(%s, %s)\nreturn\n}\n", page, failure, goName(m.Name), strings.Join(call, ", "), failure, yield, zero, failure)
	b.WriteString(gap(outcome))
	fmt.Fprintf(b, "default:\n%s(%s, &ListRefusal{Service: %q, Method: %q, Outcome: %s.%s.String(), Page: %s})\nreturn\n}\n", yield, zero, svc.WireName, m.Name, page, outcome, page)
	fmt.Fprintf(b, "%s = true\nif !%s(%s, nil) || %s%s.%s == \"\" {\nreturn\n}\n%s%s = %s.%s\n}\n}\n}\n", held, yield, page, end, page, next, stalled(next), cursor, page, next)
	if shape.items.Name == "" {
		return
	}
	itemT := strings.TrimPrefix(goType(s, shape.items), "[]")
	b.WriteString(commentLines("// ", listDoc(m, helpers[0])))
	fmt.Fprintf(b, "func (c *%sClient) %s(%s) func(func(%s, error) bool) {\n", svc.Name, helpers[0], goArgs(s, rest, true), itemT)
	fmt.Fprintf(b, "return func(%s func(%s, error) bool) {\nvar %s %s\n%s, %s, %s := \"\", false, false\nfor {\n", yield, itemT, zero, itemT, cursor, held, restarted)
	fmt.Fprintf(b, "%s, %s := c.%s(%s)\nif %s != nil {\n%s(%s, %s)\nreturn\n}\n", page, failure, goName(m.Name), strings.Join(call, ", "), failure, yield, zero, failure)
	b.WriteString(gap(exported(shape.outcome.Ident("go"))))
	fmt.Fprintf(b, "default:\n%s(%s, &ListRefusal{Service: %q, Method: %q, Outcome: %s.%s.String(), Page: %s})\nreturn\n}\n", yield, zero, svc.WireName, m.Name, page, exported(shape.outcome.Ident("go")), page)
	fmt.Fprintf(b, "for _, %s := range %s.%s {\n%s = true\nif !%s(%s, nil) {\nreturn\n}\n}\n", item, page, exported(shape.items.Ident("go")), held, yield, item)
	fmt.Fprintf(b, "if %s%s.%s == \"\" {\nreturn\n}\n%s%s = %s.%s\n}\n}\n}\n", end, page, exported(shape.next.Ident("go")), stalled(exported(shape.next.Ident("go"))), cursor, page, exported(shape.next.Ident("go")))
	b.WriteString(commentLines("// ", listAllDoc(m, helpers[1])))
	fmt.Fprintf(b, "func (c *%sClient) %s(%s) ([]%s, error) {\n%s, %s := []%s{}, error(nil)\n", svc.Name, helpers[1], goArgs(s, rest, true), itemT, out, failure, itemT)
	fmt.Fprintf(b, "c.%s(%s)(func(%s %s, err error) bool {\nif _, restart := err.(*ListRestart); restart {\n%s = []%s{}\nreturn true\n}\nif err != nil {\n%s = err\nreturn false\n}\n%s = append(%s, %s)\nreturn true\n})\n", helpers[0], strings.Join(names, ", "), item, itemT, out, itemT, failure, out, out, item)
	fmt.Fprintf(b, "if %s != nil {\nreturn nil, %s\n}\nreturn %s, nil\n}\n", failure, failure, out)
}
