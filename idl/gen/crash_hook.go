package main

import (
	"fmt"
	"strconv"
	"strings"
)

// crash_hook = "true" marks a replying method whose one argument is the
// crash record a process sends about itself (logging.thrift Crash,
// LOG-S18). Each backend emits, on that method's generated client, the
// language's own crash hook: it captures the crash the language raised as raw
// text, cuts each text to its declared length on a character boundary,
// reports it through the generated client and then lets the process end as
// the language would. The service builds the record; the hook formats,
// filters and stores nothing.
//
// The argument struct names its fields by role: kind (an open enum with
// panic, exception and fatal), stack (a required string), and the optional
// strings value, thread and program. Every string declares its length. It
// may also carry an optional time, when the crash happened as a reporter
// that saw it earlier knows it (ruling 2026-11-24 generated-only-2 6(c));
// a hook reports the crash as it happens and leaves time absent.

// crashHook is the argument struct of a crash_hook method, by role.
type crashHook struct {
	Struct                              string
	Arg                                 Field
	Kind, Stack, Value, Thread, Program Field
	// Max is each string role's declared maximum in UTF-8 bytes.
	Max map[string]int
}

var crashRoles = []string{"kind", "stack", "value", "thread", "program"}

// crashOptionalRoles are the fields a crash record may also carry, each
// optional; the generated hooks leave them absent.
var crashOptionalRoles = []string{"time"}

func crashHookOf(s *Definition, m Method) (crashHook, error) {
	if m.Oneway {
		return crashHook{}, fmt.Errorf("crash_hook needs a replying method")
	}
	if len(m.Args) != 1 {
		return crashHook{}, fmt.Errorf("crash_hook needs exactly one argument, the crash record")
	}
	st := s.Struct(m.Args[0].Type)
	if st == nil {
		return crashHook{}, fmt.Errorf("crash_hook argument must be a struct")
	}
	h := crashHook{Struct: st.Name, Arg: m.Args[0], Max: map[string]int{}}
	byName := map[string]Field{}
	for _, f := range st.Fields {
		byName[f.Name] = f
	}
	for name, f := range byName {
		if contains(crashOptionalRoles, name) {
			if f.Omit == "never" {
				return crashHook{}, fmt.Errorf("crash_hook %s must be optional", name)
			}
			continue
		}
		if !contains(crashRoles, name) {
			return crashHook{}, fmt.Errorf("crash_hook record %s needs exactly the fields %s, and optionally %s", st.Name, strings.Join(crashRoles, ", "), strings.Join(crashOptionalRoles, ", "))
		}
	}
	for _, role := range crashRoles {
		f, ok := byName[role]
		if !ok {
			return crashHook{}, fmt.Errorf("crash_hook record %s needs a field %s", st.Name, role)
		}
		switch role {
		case "kind":
			// The parser sees the enum's name; a backend sees its lowered
			// string carrier with EnumType set (enumCarriers).
			en := f.EnumType
			if en == nil {
				en = s.Enum(f.Type)
			}
			if en == nil || f.EnumList || f.Omit != "never" || en.Ann["unknown"] == "refuse" {
				return crashHook{}, fmt.Errorf("crash_hook kind must be a required open enum")
			}
			f.EnumType = en
			members := map[string]bool{}
			for _, member := range en.Members {
				members[member.Name] = true
			}
			for _, want := range []string{"panic", "exception", "fatal"} {
				if !members[want] {
					return crashHook{}, fmt.Errorf("crash_hook kind %s needs the member %s", f.EnumType.Name, want)
				}
			}
			h.Kind = f
			continue
		case "stack":
			if f.Omit != "never" {
				return crashHook{}, fmt.Errorf("crash_hook stack must be required")
			}
		default:
			if f.Omit == "never" {
				return crashHook{}, fmt.Errorf("crash_hook %s must be optional", role)
			}
		}
		if f.Type != "string" || f.Alias != "" {
			return crashHook{}, fmt.Errorf("crash_hook %s must be a plain string", role)
		}
		max := -1
		for _, c := range f.Checks {
			if c.Kind == checkLength && c.Element == "" && c.Max != "" {
				max, _ = strconv.Atoi(c.Max)
			}
		}
		if max < 1 {
			return crashHook{}, fmt.Errorf("crash_hook %s must declare a length with a maximum", role)
		}
		h.Max[role] = max
		switch role {
		case "stack":
			h.Stack = f
		case "value":
			h.Value = f
		case "thread":
			h.Thread = f
		case "program":
			h.Program = f
		}
	}
	return h, nil
}

func validateCrashHook(s *Definition, svc Service, m Method) error {
	if _, err := crashHookOf(s, m); err != nil {
		return err
	}
	for _, other := range svc.Methods {
		if other.CrashHook && other.Name != m.Name {
			return fmt.Errorf("a service has at most one crash_hook method")
		}
	}
	return nil
}

// crashHookMethod is the service's crash_hook method, if it has one.
func crashHookMethod(svc Service) (Method, bool) {
	for _, m := range svc.Methods {
		if m.CrashHook {
			return m, true
		}
	}
	return Method{}, false
}

// goCrashHook emits ReportPanic on the generated Go client. Go has no hook
// for an unrecovered panic, so the language forces the adopter's deferred
// call to recover: the generated Stop of the one-line adoption calls
// recover() and hands the value and debug.Stack() here, then panics again
// with the same value so the process ends as Go would.
func goCrashHook(b *strings.Builder, s *Definition, svc Service) {
	m, ok := crashHookMethod(svc)
	if !ok {
		return
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return
	}
	kind := goName(h.Kind.EnumType.Name)
	fmt.Fprintf(b, `
// ReportPanic reports a recovered panic as the caller's own crash through %[1]s
// %[2]s: kind panic, the panic value as text, the goroutine stack and the
// program's own name, each cut to its declared length on a character boundary.
// The caller panics again with the same value once this returns.
func (c *%[3]sClient) ReportPanic(program string, value interface{}, stack []byte) error {
	text := "a value that is neither a string nor an error"
	func() {
		defer func() { _ = recover() }()
		switch v := value.(type) {
		case string:
			text = v
		case error:
			text = v.Error()
		case interface{ String() string }:
			text = v.String()
		}
	}()
	_, err := c.%[2]s(%[4]s{%[5]s: %[6]s("panic"), %[7]s: crashCut(string(stack), %[8]d), %[9]s: crashCut(text, %[10]d), %[11]s: crashCut(program, %[12]d)})
	return err
}

// crashCut keeps at most max bytes of s, cut on a character boundary.
func crashCut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && s[max]&0xC0 == 0x80 {
		max--
	}
	return s[:max]
}
`, svc.WireName, goName(m.Name), svc.Name, goName(h.Struct),
		exported(h.Kind.Ident("go")), kind, exported(h.Stack.Ident("go")), h.Max["stack"],
		exported(h.Value.Ident("go")), h.Max["value"], exported(h.Program.Ident("go")), h.Max["program"])
}

// The other backends' hooks live in crash_hook_<language>.go.
