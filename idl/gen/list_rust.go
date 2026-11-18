package main

import (
	"fmt"
	"strings"
)

const rsListCommon = `
/// How a generated list helper stops or starts again.
#[derive(Debug)]
pub enum ListError<E, P> {
    /// A gap after items were given: the next step reads the list again from
    /// its first item. Drop what this reading gave.
    Restarted,
    /// A page answered this outcome, which is neither the list's page word nor
    /// gap, or "stalled": a page whose next cursor is the one just asked for,
    /// or a gap directly after a restart. The list ends; the page is the
    /// refusing record.
    Refused(&'static str, Box<P>),
    /// The call failed. The list ends.
    Call(E),
}
`

func rsListTypes(b *strings.Builder, s *Definition) {
	if hasList(s) {
		b.WriteString(rsListCommon)
	}
}

func rsList(b *strings.Builder, s *Definition, svc Service) {
	for _, m := range svc.Methods {
		if m.List == "" {
			continue
		}
		shape, err := listFields(s, m)
		if err != nil {
			panic(err) // Parsing validated every list method.
		}
		l := func(name string) string { return observeLocal(m, "rust", name) }
		cursor, held, items, last, done, page, item, out, step := l("_list_cursor"), l("_list_held"), l("_list_items"), l("_list_last"), l("_list_done"), l("_list_page"), l("_list_item"), l("_list_out"), l("_list_step")
		restarted, stalled := l("_list_restarted"), l("_list_stalled")
		next := shape.next.Ident("rust")
		// A page whose next cursor is the one just asked for ends the list
		// after its items: the page is kept for the refusal.
		keep := fmt.Sprintf("            if !%s && %s.%s == %s {\n                %s = Some(%s.clone());\n            }\n", last, page, next, cursor, stalled, page)
		refuse := fmt.Sprintf("            if let Some(%s) = %s.take() {\n                %s = true;\n                return Some(Err(ListError::Refused(\"stalled\", Box::new(%s))));\n            }\n", page, stalled, done, page)
		var call, names []string
		for _, f := range m.Args {
			if f.Name == m.List {
				call = append(call, cursor+".clone()")
				continue
			}
			arg := f.Ident("rust")
			names = append(names, arg)
			copy := f.Type == "i64" || f.Type == "bool" || (f.EnumType != nil && !f.EnumList && f.EnumType.Ann["unknown"] == "refuse")
			if !copy {
				arg += ".clone()"
			}
			call = append(call, arg)
		}
		pageT := rsServiceResult(s, m)
		errT := fmt.Sprintf("ListError<CallError<T::Error>, %s>", pageT)
		helpers := listHelperNames(m)[4]
		end := ""
		if shape.end != nil {
			end = fmt.Sprintf(" || %s.%s", page, shape.end.Ident("rust"))
		}
		fmt.Fprintf(b, "\nimpl<T: FrameTransport> %sClient<T> {\n", svc.Name)
		b.WriteString(commentLines("    /// ", listPagesDoc(m, helpers[2])))
		fmt.Fprintf(b, "    pub fn %s(&self%s) -> impl ::std::iter::Iterator<Item = ::std::result::Result<%s, %s>> + '_ {\n", helpers[2], rsServiceArgs(s, listRest(m)), pageT, errT)
		fmt.Fprintf(b, "        let mut %s = ::std::string::String::new();\n        let mut %s = false;\n        let mut %s = false;\n        let mut %s = false;\n        let mut %s = false;\n        let mut %s: ::std::option::Option<%s> = None;\n", cursor, held, last, done, restarted, stalled, pageT)
		fmt.Fprintf(b, "        ::std::iter::from_fn(move || loop {\n            if %s || %s {\n                %s = true;\n                return None;\n            }\n%s", done, last, done, refuse)
		fmt.Fprintf(b, "            let %s = match self.%s(%s) {\n                Ok(%s) => %s,\n                Err(e) => {\n                    %s = true;\n                    return Some(Err(ListError::Call(e)));\n                }\n            };\n", page, rustIdent(m.Name), strings.Join(call, ", "), page, page, done)
		fmt.Fprintf(b, "            match %s.%s.as_str() {\n                %q => %s = false,\n                \"gap\" => {\n                    if %s {\n                        %s = true;\n                        return Some(Err(ListError::Refused(\"stalled\", Box::new(%s))));\n                    }\n                    %s = true;\n                    %s.clear();\n                    if %s {\n                        %s = false;\n                        return Some(Err(ListError::Restarted));\n                    }\n                    continue;\n                }\n                outcome => {\n                    %s = true;\n                    return Some(Err(ListError::Refused(outcome, Box::new(%s))));\n                }\n            }\n", page, shape.outcome.Ident("rust"), shape.page, restarted, restarted, done, page, restarted, cursor, held, held, done, page)
		fmt.Fprintf(b, "            %s = %s.%s.is_empty()%s;\n%s            %s = %s.%s.clone();\n            %s = true;\n            return Some(Ok(%s));\n        })\n    }\n", last, page, next, end, keep, cursor, page, next, held, page)
		if shape.items.Name == "" {
			b.WriteString("}\n")
			continue
		}
		b.WriteString("\n")
		itemT := rsType(s, Field{Type: listElement(shape.items.Type), Omit: "never"})
		b.WriteString(commentLines("    /// ", listDoc(m, helpers[0])))
		fmt.Fprintf(b, "    pub fn %s(&self%s) -> impl ::std::iter::Iterator<Item = ::std::result::Result<%s, %s>> + '_ {\n", helpers[0], rsServiceArgs(s, listRest(m)), itemT, errT)
		fmt.Fprintf(b, "        let mut %s = ::std::string::String::new();\n        let mut %s = false;\n        let mut %s: ::std::vec::IntoIter<%s> = ::std::vec::Vec::new().into_iter();\n        let mut %s = false;\n        let mut %s = false;\n        let mut %s = false;\n        let mut %s: ::std::option::Option<%s> = None;\n", cursor, held, items, itemT, last, done, restarted, stalled, pageT)
		fmt.Fprintf(b, "        ::std::iter::from_fn(move || loop {\n            if let Some(%s) = %s.next() {\n                %s = true;\n                return Some(Ok(%s));\n            }\n            if %s || %s {\n                %s = true;\n                return None;\n            }\n%s", item, items, held, item, done, last, done, refuse)
		fmt.Fprintf(b, "            let %s = match self.%s(%s) {\n                Ok(%s) => %s,\n                Err(e) => {\n                    %s = true;\n                    return Some(Err(ListError::Call(e)));\n                }\n            };\n", page, rustIdent(m.Name), strings.Join(call, ", "), page, page, done)
		fmt.Fprintf(b, "            match %s.%s.as_str() {\n                %q => %s = false,\n                \"gap\" => {\n                    if %s {\n                        %s = true;\n                        return Some(Err(ListError::Refused(\"stalled\", Box::new(%s))));\n                    }\n                    %s = true;\n                    %s.clear();\n                    if %s {\n                        %s = false;\n                        return Some(Err(ListError::Restarted));\n                    }\n                    continue;\n                }\n                outcome => {\n                    %s = true;\n                    return Some(Err(ListError::Refused(outcome, Box::new(%s))));\n                }\n            }\n", page, shape.outcome.Ident("rust"), shape.page, restarted, restarted, done, page, restarted, cursor, held, held, done, page)
		fmt.Fprintf(b, "            %s = %s.%s.is_empty()%s;\n%s            %s = %s.%s.clone();\n            %s = %s.%s.into_iter();\n        })\n    }\n\n", last, page, next, end, keep, cursor, page, next, items, page, shape.items.Ident("rust"))
		b.WriteString(commentLines("    /// ", listAllDoc(m, helpers[1])))
		fmt.Fprintf(b, "    pub fn %s(&self%s) -> ::std::result::Result<::std::vec::Vec<%s>, %s> {\n", helpers[1], rsServiceArgs(s, listRest(m)), itemT, errT)
		fmt.Fprintf(b, "        let mut %s = ::std::vec::Vec::new();\n        for %s in self.%s(%s) {\n            match %s {\n                Ok(%s) => %s.push(%s),\n                Err(ListError::Restarted) => %s.clear(),\n                Err(e) => return Err(e),\n            }\n        }\n        Ok(%s)\n    }\n}\n", out, step, helpers[0], strings.Join(names, ", "), step, item, out, item, out, out)
	}
}
