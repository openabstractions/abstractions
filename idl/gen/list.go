package main

import (
	"fmt"
	"strings"
)

// A list method (CONV-L1) says so with list = "<cursor argument>". The
// annotation is compiler metadata: it changes no wire shape and no definition
// hash. It reads like observe:
//
//	list       the required string argument that carries the cursor
//	list_next  the required string result field that continues; default next
//	list_items the list field whose elements the iterator yields; default the
//	           result's only list field
//	list_page  the outcome member of a page that carries items; default page
//	list_end   a required bool result field that is true on the last page
//
// The result's outcome field is an enum with the list_page member and gap. An
// empty list_next is the end of the list as well. Every other outcome ends the
// list with ListRefusal.
var listAnnotations = []string{"list", "list_next", "list_items", "list_page", "list_end"}

func listAnnotation(k string) bool {
	for _, n := range listAnnotations {
		if k == n {
			return true
		}
	}
	return false
}

func parseListAnnotations(m *Method, ann map[string]string) error {
	m.List = ann["list"]
	if _, ok := ann["list"]; ok && m.List == "" {
		return fmt.Errorf("list names an input cursor argument")
	}
	for _, k := range listAnnotations[1:] {
		v, ok := ann[k]
		if !ok {
			continue
		}
		if m.List == "" || v == "" {
			return fmt.Errorf("%s needs list and a nonempty name", k)
		}
	}
	m.ListNext, m.ListItems, m.ListPage, m.ListEnd = ann["list_next"], ann["list_items"], ann["list_page"], ann["list_end"]
	if m.List != "" && m.ListNext == "" {
		m.ListNext = "next"
	}
	if m.List != "" && m.ListPage == "" {
		m.ListPage = "page"
	}
	return nil
}

// listShape is a list method's fields, resolved against its definition.
type listShape struct {
	cursor  Field   // the argument
	next    Field   // result field
	items   Field   // result field, a list; empty when the page has several lists
	outcome Field   // result field, an enum
	end     *Field  // result field, a bool; nil without list_end
	page    string  // outcome member that carries items
	result  *Struct // the result record
}

func listResult(s *Definition, m Method) *Struct {
	st := s.Struct(m.Result.Type)
	if imported, ok := s.importedRecord(m.Result.Type); ok {
		st = imported.Def.Struct(imported.Name)
	}
	return st
}

func listFields(s *Definition, m Method) (listShape, error) {
	var out listShape
	if m.Oneway {
		return out, fmt.Errorf("list needs a record reply")
	}
	if m.Observe != "" {
		return out, fmt.Errorf("a method is a list or an observation, not both")
	}
	out.result = listResult(s, m)
	if out.result == nil {
		return out, fmt.Errorf("list needs a record reply")
	}
	for _, f := range m.Args {
		if f.Name == m.List {
			out.cursor = f
		}
	}
	if out.cursor.Name == "" || out.cursor.Type != "string" || out.cursor.Omit != "never" {
		return out, fmt.Errorf("list needs required string argument %q", m.List)
	}
	var lists []Field
	for i, f := range out.result.Fields {
		switch {
		case f.Name == m.ListNext:
			out.next = f
		case f.Name == "outcome":
			out.outcome = f
		case f.Name == m.ListEnd:
			out.end = &out.result.Fields[i]
		}
		if listElement(f.Type) != "" {
			lists = append(lists, f)
			if f.Name == m.ListItems {
				out.items = f
			}
		}
	}
	if out.next.Name == "" || out.next.Type != "string" || out.next.Omit != "never" {
		return out, fmt.Errorf("list_next needs required string result field %q", m.ListNext)
	}
	if m.ListItems == "" && len(lists) == 1 {
		out.items = lists[0]
	}
	switch {
	case m.ListItems == "" && len(lists) == 0:
		return out, fmt.Errorf("list needs a list result field")
	case m.ListItems == "" && len(lists) > 1:
		// A page of several lists is read whole: only the pages helper.
	case out.items.Name == "" || out.items.Omit != "never":
		return out, fmt.Errorf("list_items needs required list result field %q", m.ListItems)
	}
	if m.ListEnd != "" && (out.end == nil || out.end.Type != "bool" || out.end.Omit != "never") {
		return out, fmt.Errorf("list_end needs required bool result field %q", m.ListEnd)
	}
	out.page = m.ListPage
	if out.outcome.Name == "" || out.outcome.Omit != "never" {
		return out, fmt.Errorf("list needs a required enum result field outcome")
	}
	return out, nil
}

// validateList checks a list method against the whole definition it was
// parsed in; emission reads the same fields through listFields.
func validateList(s *Definition, m Method) error {
	out, err := listFields(s, m)
	if err != nil {
		return err
	}
	en := s.Enum(out.outcome.Type)
	if en == nil || en.Ann["unknown"] != "refuse" {
		return fmt.Errorf("list needs a required closed enum result field outcome")
	}
	members := map[string]bool{}
	for _, mem := range en.Members {
		members[mem.Name] = true
	}
	if !members["gap"] || !members[m.ListPage] || m.ListPage == "gap" {
		return fmt.Errorf("list outcome %s needs members gap and %s", out.outcome.Type, m.ListPage)
	}
	return nil
}

// listHelperNames are the generated names of one list method in each
// language, in the order go, cpp, python, javascript, rust: items, all, pages.
func listHelperNames(m Method) [][3]string {
	var out [][3]string
	for _, name := range []func(string) string{
		func(n string) string { return goName(m.Name) + n },
		func(n string) string { return cppMethod(Method{Name: m.Name + n}) },
		func(n string) string { return pyMethodName(Method{Name: m.Name + n}) },
		func(n string) string { return camelCase(m.Name + n) },
		func(n string) string { return rustIdent(m.Name + n) },
	} {
		out = append(out, [3]string{name("Items"), name("All"), name("Pages")})
	}
	return out
}

// validateListNames refuses a generated list helper that would collide with a
// method or another helper in any language.
func validateListNames(svc Service) error {
	spelling := []func(Method) string{func(m Method) string { return goName(m.Name) }, cppMethod, pyMethodName, func(m Method) string { return camelCase(m.Name) }, func(m Method) string { return rustIdent(m.Name) }}
	for lane, name := range spelling {
		taken := map[string]bool{}
		for _, m := range svc.Methods {
			taken[name(m)] = true
			if m.Observe != "" {
				taken[name(Method{Name: m.Name + "Pages"})] = true
				if lane == 0 {
					taken[goName(m.Name)+"Pages"] = true
				}
			}
		}
		for _, m := range svc.Methods {
			if m.List == "" {
				continue
			}
			for _, helper := range listHelperNames(m)[lane] {
				if taken[helper] {
					return fmt.Errorf("generated list helper collides with %s", helper)
				}
				taken[helper] = true
			}
		}
	}
	return nil
}

// listTypeNames are the module-level names the list helpers share. They are
// reserved only in a definition that declares a list or an observation with
// observe_on.
var listTypeNames = []string{"ListRestart", "ListRefusal", "ListError"}

func hasList(s *Definition) bool {
	for _, svc := range s.Services {
		for _, m := range svc.Methods {
			if m.List != "" || len(m.ObserveOn) > 0 {
				return true
			}
		}
	}
	return false
}

// listDoc is the items helper's documentation, worded once for every language.
func listDoc(m Method, items string) []string {
	return []string{
		fmt.Sprintf("%s gives the items of every page of %s in order, from the first page.", items, m.Name),
		"It holds one page. A gap before any item starts the list again silently.",
		"A gap after items reports ListRestart, and the next step gives the list again",
		"from its first item: drop what this reading gave. Another outcome ends the list",
		"with ListRefusal, and a call's error ends it unchanged. A page whose next cursor",
		"is the one just asked for, or a gap directly after a restart, ends it with",
		"ListRefusal \"stalled\". The client's deadline and cancel apply; the helper adds",
		"no time and no limit.",
	}
}

// listPagesDoc is the pages helper's documentation.
func listPagesDoc(m Method, pages string) []string {
	return []string{
		fmt.Sprintf("%s gives every page of %s whole, in order, from the first page.", pages, m.Name),
		"A gap before any page starts the list again silently. A gap after pages reports",
		"ListRestart, and the next step gives the list again from its first page: drop",
		"what this reading gave. Another outcome ends the list with ListRefusal, and a",
		"call's error ends it unchanged. A page whose next cursor is the one just asked",
		"for, or a gap directly after a restart, ends it with ListRefusal \"stalled\".",
		"The client's deadline and cancel apply; the helper adds no time and no limit.",
	}
}

// listAllDoc is the all helper's documentation.
func listAllDoc(m Method, all string) []string {
	return []string{fmt.Sprintf("%s returns every item of one complete reading of %s. A gap discards", all, m.Name), "what it read and starts again."}
}

func commentLines(prefix string, lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(prefix + l + "\n")
	}
	return b.String()
}
