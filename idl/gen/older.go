package main

import (
	"fmt"
	"strings"
)

// A method's older annotation names the method of the same service an
// earlier receiver serves in its place. When the receiver answers the newer
// call unknown_method, which it does before it acts on anything, the
// generated call sends the older method once, with the arguments of the
// same names, and returns its answer. Any other answer, an unclear one
// included, is returned as it is: the older method is never sent after a
// reply that may have acted. The older method takes a subset of the newer
// one's arguments, each of the same type, and returns the same result.

// olderMethod is the method m names in its older annotation.
func olderMethod(svc Service, m Method) (Method, bool) {
	if m.Older == "" {
		return Method{}, false
	}
	for _, o := range svc.Methods {
		if o.Name == m.Older {
			return o, true
		}
	}
	panic(fmt.Sprintf("%s %s: older names no method", svc.WireName, m.Name))
}

// olderArgs is the call of older's arguments, each named from m's by expr.
func olderArgs(m, older Method, expr func(Field) string) string {
	parts := make([]string, 0, len(older.Args))
	for _, a := range older.Args {
		for _, f := range m.Args {
			if f.Name == a.Name {
				parts = append(parts, expr(f))
			}
		}
	}
	return strings.Join(parts, ", ")
}

// validateOlder checks every older annotation of svc.
func validateOlder(svc Service) error {
	for _, m := range svc.Methods {
		if m.Older == "" {
			continue
		}
		if m.Oneway {
			return fmt.Errorf("method %s: a oneway method has no answer to fall back on", m.Name)
		}
		var older *Method
		for i := range svc.Methods {
			if svc.Methods[i].Name == m.Older && m.Older != m.Name {
				older = &svc.Methods[i]
			}
		}
		if older == nil || older.Oneway {
			return fmt.Errorf("method %s: older names %q, which is no other two-way method of %s", m.Name, m.Older, svc.Name)
		}
		if older.Older != "" {
			return fmt.Errorf("method %s: older names %s, which names an older method itself", m.Name, older.Name)
		}
		if older.Result.Type != m.Result.Type {
			return fmt.Errorf("method %s: older %s returns %s, not %s", m.Name, older.Name, older.Result.Type, m.Result.Type)
		}
		for _, a := range older.Args {
			found := false
			for _, f := range m.Args {
				if f.Name == a.Name && f.Type == a.Type {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("method %s: older %s takes %s, which %s does not take with the same type", m.Name, older.Name, a.Name, m.Name)
			}
		}
	}
	return nil
}

// callWaitField is m's declared wait: its i64 wait_ms argument, the
// argument a resolver widens a service's time limit by (resolve.go). The
// generated call widens the transport's own limit by its value.
func callWaitField(m Method) *Field {
	if m.Oneway {
		return nil
	}
	for i := range m.Args {
		if m.Args[i].Name == "wait_ms" && m.Args[i].Type == "i64" {
			return &m.Args[i]
		}
	}
	return nil
}
