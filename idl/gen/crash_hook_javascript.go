package main

import (
	"fmt"
	"strings"
)

// crashReportTimeout is the definition's constant that bounds how long the
// JavaScript hook waits for the report, and then for standard error, before
// the process ends (ruling 2026-11-23 logging adoption M1). The hook reads
// the generated constant of the same module.
const crashReportTimeout = "crash_report_timeout_ms"

// validateJSCrashHook refuses a definition whose crash_hook service the
// JavaScript hook cannot bound: it needs the integer constant
// crash_report_timeout_ms.
func validateJSCrashHook(s *Definition) error {
	for _, svc := range s.Services {
		if _, ok := crashHookMethod(svc); !ok {
			continue
		}
		for _, c := range s.Consts {
			if c.Name == crashReportTimeout && len(c.Ints) == 1 && len(c.Strings) == 0 {
				return nil
			}
		}
		return fmt.Errorf("%s: the javascript crash hook needs the integer constant %s in the definition", svc.Name, crashReportTimeout)
	}
	return nil
}

// jsCrashHook emits installCrashHook beside the generated client of a
// service with a crash_hook method (crash_hook.go). It listens for Node's
// 'uncaughtException', which in Node's default unhandled-rejections mode
// also carries an unhandled rejection with origin 'unhandledRejection'. It
// reports through the client's generated method, waits for the reply at most
// crash_report_timeout_ms, and then ends the process as Node would with no
// listener: the stack on standard error and exit code 1. When the
// application has its own 'uncaughtException' listener, the hook only
// reports and the application decides. Listeners of other crash hooks carry
// the registered symbol openabstractions.crashHook and count as none.
func jsCrashHook(b *strings.Builder, s *Definition, svc Service) {
	m, ok := crashHookMethod(svc)
	if !ok {
		return
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return
	}
	fmt.Fprintf(b, `
// installCrashHook reports this process's uncaught exception through client, a
// %[1]sClient of %[2]s. Each report is one %[3]s: kind exception, the
// stack, the error's name and message, and program, the name the process gives
// itself, each cut to its declared length on a character boundary. The hook
// waits for the reply at most %[4]s ms, then writes the stack to standard error
// and exits with code 1, as Node does with no listener. When the application has
// its own 'uncaughtException' listener, the hook only reports. A failed report
// is ignored. The service builds the record.
export function installCrashHook(client, program = "") {
  if (typeof client?.%[5]s !== "function") throw new TypeError("client must provide %[5]s(crash)");
  if (typeof program !== "string") throw new TypeError("program must be a string");
  const proc = globalThis.process;
  if (typeof proc?.on !== "function") throw new TypeError("installCrashHook needs a Node.js process");
  const text = (read) => { try { const v = read(); return typeof v === "string" ? v : String(v); } catch { return ""; } };
  const cut = (value, max) => {
    const bytes = new TextEncoder().encode(value);
    if (bytes.length <= max) return value;
    let end = max;
    while (end > 0 && (bytes[end] & 0xC0) === 0x80) end--;
    return new TextDecoder().decode(bytes.subarray(0, end));
  };
  const ownHook = Symbol.for("openabstractions.crashHook");
  let ending = false;
  const listener = (error) => {
    if (ending) return;
    const isError = error instanceof Error;
    const stack = text(() => (isError && typeof error.stack === "string" ? error.stack : error));
    const name = isError ? text(() => error.name) || "Error" : "";
    const message = isError ? text(() => error.message) : stack;
    const value = name && message ? name + ": " + message : name || message;
    const crash = { ...new%[3]s(), %[6]s: "exception", %[7]s: cut(stack, %[8]d), %[9]s: cut(value, %[10]d), %[11]s: cut(program, %[12]d) };
    const exits = proc.listeners("uncaughtException").every((other) => other[ownHook] === true);
    if (exits) ending = true;
    let timer;
    const waited = new Promise((resolve) => { timer = setTimeout(resolve, %[4]s); });
    const reported = Promise.resolve().then(() => client.%[5]s(crash)).catch(() => {});
    Promise.race([reported, waited]).then(() => {
      clearTimeout(timer);
      if (!exits) return;
      const exit = () => proc.exit(1);
      setTimeout(exit, %[4]s);
      try { proc.stderr.write(stack + "\n", exit); } catch { exit(); }
    });
  };
  listener[ownHook] = true;
  proc.on("uncaughtException", listener);
}
`, pascalCase(svc.Name), svc.WireName, jsStem(h.Struct), camelCase(crashReportTimeout), camelCase(m.Name),
		h.Kind.Ident("javascript"), h.Stack.Ident("javascript"), h.Max["stack"],
		h.Value.Ident("javascript"), h.Max["value"], h.Program.Ident("javascript"), h.Max["program"])
}

// jsCrashHookDecl is installCrashHook's declaration in index.d.mts.
func jsCrashHookDecl(s *Definition, svc Service) (string, bool) {
	m, ok := crashHookMethod(svc)
	if !ok {
		return "", false
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("// Reports this process's uncaught exception through client, then ends the process\n// as Node would unless the application listens for 'uncaughtException' itself.\nexport declare function installCrashHook(client: { %s(crash: %s): Promise<unknown> }, program?: string): void;\n",
		camelCase(m.Name), jsStem(h.Struct)), true
}
