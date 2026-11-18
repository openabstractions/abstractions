package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func productionLogging(t *testing.T) *Definition {
	t.Helper()
	source, err := os.ReadFile(productionFile(t, "abstraction-logging/logging.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := parse(string(source))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// crashFrame reads the Report frame a child wrote and returns its crash.
func crashFrame(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no report frame: %v", err)
	}
	var frame struct {
		Service, Method string
		Arguments       struct{ Crash map[string]string }
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	if frame.Service != "abstraction.logging/crash@1" || frame.Method != "Report" {
		t.Fatalf("frame %s", data)
	}
	return frame.Arguments.Crash
}

// The generated Python package carries install_crash_hook over the crash
// service's client. An uncaught exception in a real interpreter is reported
// through the generated client with the declared bounds, and the earlier hook
// still prints the traceback and the process exits 1. The hook's imports are
// the only standard modules the generated package names beyond its codec's.
func TestPythonCrashHookReportsThroughTheGeneratedClient(t *testing.T) {
	p := servicePython(t)
	s := productionLogging(t)
	code := genPy(s)
	if !strings.Contains(code, "\ndef install_crash_hook(client, program=\"\"):\n") {
		t.Fatal("no install_crash_hook in the generated package")
	}
	b := backends[0]
	for _, candidate := range backends {
		if candidate.lang == "python" {
			b = candidate
		}
	}
	if err := checkImports(emitted{def: s, lang: "python", imports: includeImports(b, s), body: code}); err != nil {
		t.Fatal(err)
	}
	plain, err := parse(head + replyFixture)
	if err != nil {
		t.Fatal(err)
	}
	if got := pyCrashHookImports(plain); got != nil || strings.Contains(genPy(plain), "install_crash_hook") {
		t.Fatalf("a definition without crash_hook gets %v", got)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "rec.py", code)
	writeNamespaceFile(t, dir, "main.py", `import sys
import rec
reply = b'{"version":1,"service":"abstraction.logging/crash@1","method":"Report","ok":true,"payload":{"value":"recorded"}}'
class Transport:
    def exchange_frame(self, frame):
        with open(sys.argv[1], "wb") as out:
            out.write(frame)
        return reply
rec.install_crash_hook(rec.CrashReporterClient(Transport()), program="☃" * 300)
def force_crash():
    raise RuntimeError("forced crash é" * 2000)
force_crash()
`)
	out := filepath.Join(dir, "frame.json")
	c := exec.Command(p, "-B", "main.py", out)
	c.Dir = dir
	stderr, err := c.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("exit %v\n%s", err, stderr)
	}
	if !strings.Contains(string(stderr), "Traceback (most recent call last):") || !strings.Contains(string(stderr), "in force_crash") {
		t.Fatalf("the earlier hook printed no traceback:\n%s", stderr)
	}
	crash := crashFrame(t, out)
	if crash["kind"] != "exception" || !strings.HasPrefix(crash["value"], "RuntimeError: forced crash é") || !strings.Contains(crash["stack"], "in force_crash") {
		t.Fatalf("crash %q %q", crash["kind"], crash["value"])
	}
	if len(crash["value"]) > 16384 || len(crash["value"]) < 16380 || crash["program"] != strings.Repeat("☃", 85) {
		t.Fatalf("bounds: value %d bytes, program %q", len(crash["value"]), crash["program"])
	}
}

// The generated JavaScript module carries installCrashHook, declared in
// index.d.mts. An uncaught exception is reported through the generated client,
// and the process ends with the stack on standard error and exit code 1.
func TestJavaScriptCrashHookReportsThroughTheGeneratedClient(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	s := productionLogging(t)
	code := genJS(s)
	if !strings.Contains(code, "\nexport function installCrashHook(client, program = \"\") {\n") {
		t.Fatal("no installCrashHook in the generated module")
	}
	decl, err := genJSTypes(s, code)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(decl, "export declare function installCrashHook(client: { report(crash: Crash): Promise<unknown> }, program?: string): void;") {
		t.Fatal("installCrashHook is not declared")
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "rec.mjs", code)
	writeNamespaceFile(t, dir, "main.mjs", `import {writeFileSync} from 'node:fs';
import {CrashReporterClient, installCrashHook} from './rec.mjs';
const reply = new TextEncoder().encode('{"version":1,"service":"abstraction.logging/crash@1","method":"Report","ok":true,"payload":{"value":"recorded"}}');
installCrashHook(new CrashReporterClient({exchangeFrame: async (frame) => { writeFileSync(process.argv[2], frame); return reply; }}), 'js-child');
function force_crash() { throw new Error('forced crash from javascript'); }
force_crash();
`)
	out := filepath.Join(dir, "frame.json")
	c := exec.Command(node, "main.mjs", out)
	c.Dir = dir
	stderr, err := c.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("exit %v\n%s", err, stderr)
	}
	if !strings.Contains(string(stderr), "Error: forced crash from javascript\n    at force_crash") {
		t.Fatalf("no stack on standard error:\n%s", stderr)
	}
	crash := crashFrame(t, out)
	if crash["kind"] != "exception" || crash["value"] != "Error: forced crash from javascript" || crash["program"] != "js-child" || !strings.Contains(crash["stack"], "at force_crash") {
		t.Fatalf("crash %q", crash)
	}
}

// --adopt emits the Python and JavaScript adoption modules over the production
// definition, and each parses in its language.
func TestPythonAndJavaScriptAdoptionModulesParse(t *testing.T) {
	p := servicePython(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	s := enumCarriers(productionLogging(t))
	dir := t.TempDir()
	py, err := pyAdopt(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`SINK_CONTRACT = "abstraction.logging/sink@1"`, `CRASH_CONTRACT = "abstraction.logging/crash@1"`,
		"from . import SinkClient, CrashReporterClient, install_crash_hook", "return bound.report(crash_record)", "def check(self, timeout=None):",
		"from . import CRASH_FLUSH_TIMEOUT_MS\n", "CRASH_FLUSH_TIMEOUT = CRASH_FLUSH_TIMEOUT_MS / 1000\n"} {
		if !strings.Contains(py, want) {
			t.Fatalf("adopt.py lacks %q", want)
		}
	}
	writeNamespaceFile(t, dir, "adopt.py", banner("python", "logging.thrift", py))
	if out, err := exec.Command(p, "-B", "-m", "py_compile", filepath.Join(dir, "adopt.py")).CombinedOutput(); err != nil {
		t.Fatalf("adopt.py: %v\n%s", err, out)
	}
	s.Namespaces = map[string]string{"javascript": "abstraction.logging.client"}
	js, err := jsAdopt(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`from "../../../index.js"`, `from "../../../logging.js"`, `from "./client/index.mjs"`,
		"info(message, attrs = {}) { return this.log(levelInfo, message, attrs); }", "error(message, attrs = {}) { return this.log(levelError, message, attrs); }",
		"levelDebug, levelInfo, levelWarn, levelError} from \"./client/index.mjs\"", "class Started extends ResolvedSink"} {
		if !strings.Contains(js, want) {
			t.Fatalf("adopt.mjs lacks %q", want)
		}
	}
	writeNamespaceFile(t, dir, "adopt.mjs", banner("javascript", "logging.thrift", js))
	decl, err := jsAdoptDecl(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export interface Started extends ResolvedSink {", "  warn(message: string, attrs?: Record<string, string>): boolean;",
		"export declare function start(program: string, options?: {machine?: Machine | null}): Promise<Started>;",
		`import type {Machine} from "../../../index.js";`} {
		if !strings.Contains(decl, want) {
			t.Fatalf("adopt.d.mts lacks %q", want)
		}
	}
	files := adoptEmitters["javascript"].files()
	if len(files) != 2 || files[0].path != jsAdoptPath || files[1].path != jsAdoptTypes {
		t.Fatalf("javascript adoption files %v", files)
	}
	if out, err := exec.Command(node, "--check", filepath.Join(dir, "adopt.mjs")).CombinedOutput(); err != nil {
		t.Fatalf("adopt.mjs: %v\n%s", err, out)
	}
	for _, tc := range []struct{ dir, target, want string }{
		{"js/abstraction/logging", "js/abstraction/logging/client/index.mjs", "./client/index.mjs"},
		{"js/abstraction/logging", "index.js", "../../../index.js"},
		{"js/abstraction/logging", "js/index.mjs", "../../../js/index.mjs"},
	} {
		if got := relativeModule(tc.dir, tc.target); got != tc.want {
			t.Fatalf("relativeModule(%q, %q) = %q, want %q", tc.dir, tc.target, got, tc.want)
		}
	}
}
