package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A crash_hook definition whose texts have small bounds, so a cut shows that
// the hook takes each bound from the definition.
const rustCrashFixture = `
const i64 level_debug = -4
const i64 level_info = 0
const i64 level_warn = 4
const i64 level_error = 8
const i64 crash_level = 12
const i32 crash_flush_timeout_ms = 2000
const i32 crash_report_timeout_ms = 300
const i32 default_write_timeout_ms = 2000
struct Record {
  1: required string msg (length = "0..64")
} (unknown_fields = "grant", document = "true")
service Sink {
  oneway void Write(1: Record record)
} (wire_name = "@SINK@", adopt = "true")
enum CrashKind { 1: panic 2: exception 3: fatal } (unknown = "grant")
enum CrashOutcome { 1: recorded 2: unavailable 3: forbidden 4: invalid } (unknown = "grant")
struct Crash {
  1: required CrashKind kind
  2: required string stack (length = "0..64")
  3: optional string value (length = "0..8", omit = "zero")
  4: optional string thread (length = "0..4", omit = "zero")
  5: optional string program (length = "0..5", omit = "zero")
} (unknown_fields = "grant")
service CrashReporter {
  CrashOutcome Report(1: Crash crash) (crash_hook = "true", idempotent = "false")
} (wire_name = "example.log/crash@1")
`

func rustCrashDefinition(t *testing.T, sink string) *Definition {
	t.Helper()
	s, e := parse(constraintHead + strings.Replace(rustCrashFixture, "@SINK@", sink, 1))
	if e != nil {
		t.Fatal(e)
	}
	return s
}

// The generated install_crash_hook reports one panic through the client with
// kind panic and each text cut to its declared byte bound on a character
// boundary, then runs the hook it replaced.
func TestRustCrashHookReportsCutTextsAndChains(t *testing.T) {
	rust := rustServiceCompiler(t)
	code := genRust(rustCrashDefinition(t, "example.log/sink@1"))
	if !strings.Contains(code, "pub fn install_crash_hook(self, program: &str)") {
		t.Fatal("no install_crash_hook on the generated client")
	}
	dir := t.TempDir()
	for n, b := range map[string]string{"rec.rs": code, "main.rs": rustCrashProbe} {
		if e := os.WriteFile(filepath.Join(dir, n), []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	c := exec.Command(rust, "--edition=2021", "main.rs", "-o", "probe.exe")
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("rustc: %v\n%s", e, out)
	}
	c = exec.Command(filepath.Join(dir, "probe.exe"))
	c.Dir = dir
	out, e := c.CombinedOutput()
	if e != nil {
		t.Fatalf("probe: %v\n%s", e, out)
	}
	if !bytes.Contains(out, []byte("PASS")) {
		t.Fatalf("probe output %s", out)
	}
}

const rustCrashProbe = `mod rec;
use rec::CrashReporter;
use std::sync::{atomic::{AtomicBool, AtomicUsize, Ordering}, Mutex};
static FRAMES: Mutex<Vec<String>> = Mutex::new(Vec::new());
static PREVIOUS: AtomicUsize = AtomicUsize::new(0);
static SLOW: AtomicBool = AtomicBool::new(false);
struct Transport;
impl rec::FrameTransport for Transport {
    type Error = ();
    fn write_frame(&self, _: &[u8]) -> Result<(), ()> { Err(()) }
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, ()> {
        if SLOW.load(Ordering::SeqCst) { std::thread::sleep(std::time::Duration::from_secs(5)); }
        let text: String = String::from_utf8(frame.to_vec()).unwrap().chars().filter(|c| !c.is_whitespace()).collect();
        FRAMES.lock().unwrap().push(text);
        Ok(br#"{"version":1,"service":"example.log/crash@1","method":"Report","ok":true,"payload":{"value":"recorded"}}"#.to_vec())
    }
}
fn main() {
    std::panic::set_hook(Box::new(|_| { PREVIOUS.fetch_add(1, Ordering::SeqCst); }));
    rec::CrashReporterClient::new(Transport).install_crash_hook("programme");
    let joined = std::thread::Builder::new().name("w\u{f6}rker".into()).spawn(|| panic!("\u{e9}\u{e9}\u{e9}\u{e9}\u{e9}")).unwrap().join();
    assert!(joined.is_err());
    let frames = FRAMES.lock().unwrap().clone();
    assert_eq!(frames.len(), 1, "{frames:?}");
    let f = &frames[0];
    assert!(f.contains("\"service\":\"example.log/crash@1\"") && f.contains("\"method\":\"Report\""), "{f}");
    assert!(f.contains("\"kind\":\"panic\""), "{f}");
    assert!(f.contains("\"value\":\"\u{e9}\u{e9}\u{e9}\u{e9}\""), "value cut to 8 bytes: {f}");
    assert!(f.contains("\"thread\":\"w\u{f6}r\""), "thread cut to 4 bytes: {f}");
    assert!(f.contains("\"program\":\"progr\""), "program cut to 5 bytes: {f}");
    let at = f.find("\"stack\":\"").unwrap() + 9;
    let stack = &f[at..at + f[at..].find('"').unwrap()];
    assert!(!stack.is_empty() && stack.len() <= 64, "stack {stack:?}");
    assert_eq!(PREVIOUS.load(Ordering::SeqCst), 1, "the replaced hook ran once");
    let outcome = rec::CrashReporterClient::new(Transport).report(rec::Crash::default()).expect("the outcome reply decodes");
    assert_eq!(outcome.as_str(), "recorded");
    // A report that does not answer holds the panic for crash_report_timeout_ms.
    SLOW.store(true, Ordering::SeqCst);
    let begun = std::time::Instant::now();
    assert!(std::panic::catch_unwind(|| panic!("slow")).is_err());
    let waited = begun.elapsed();
    assert!(waited >= std::time::Duration::from_millis(250) && waited < std::time::Duration::from_secs(3), "waited {waited:?}");
    assert_eq!(PREVIOUS.load(Ordering::SeqCst), 2, "the replaced hook ran after the timeout");
    println!("PASS");
}
`

// --adopt for rust emits rust-logging/src/adopt.rs only under --adopt-only:
// start through the native connector behind the crate's native feature,
// start_with over any machine, the crash service by its wire name, the
// generated hook and logger(). Levels and timeouts are the definition's
// constants, and a missing one fails generation. A sink other than the one
// ResolvedSink binds is refused.
func TestRustAdoptEmitsStartIntoTheFacadeCrate(t *testing.T) {
	body, err := rsAdopt(enumCarriers(rustCrashDefinition(t, "abstraction.logging/sink@1")))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"#[cfg(feature = \"native\")]\npub fn start(program: &str) -> Result<Started, Box<Error<abstraction_facade_native::TransportError>>>",
		"pub fn start_with<C>(machine: Machine<C>, program: &str) -> Result<Started, Box<Error<TransportError<C>>>>",
		"pub fn check(&self, deadline: Option<Instant>) -> Result<(), CheckError>",
		`self.machine.resolve_service("example.log/crash@1", vec![], Scope::Local)`,
		"CrashReporterClient::new(CrashTransport(crash)).install_crash_hook(program);",
		"pub fn info(&self, message: &str, attrs: &[(&str, &str)]) -> bool",
		"const CRASH_FLUSH: Duration = Duration::from_millis(crate::logging::CRASH_FLUSH_TIMEOUT_MS as u64);",
		"self.log(crate::logging::LEVEL_DEBUG, message, attrs)",
		"self.log(crate::logging::LEVEL_ERROR, message, attrs)",
		"static LOGGER: OnceLock<Started> = OnceLock::new();",
		"pub fn logger() -> Option<&'static Started>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("adopt.rs lacks %q:\n%s", want, body)
		}
	}
	// Levels and timeouts come from the definition's constants alone.
	hook := genRust(rustCrashDefinition(t, "abstraction.logging/sink@1"))
	hook = hook[strings.Index(hook, "pub fn install_crash_hook"):]
	for _, literal := range []string{"(-4", "(0,", "(4,", "(8,", "from_millis(1000", "from_millis(2000", "from_secs("} {
		if strings.Contains(body, literal) || strings.Contains(hook, literal) {
			t.Fatalf("a level or timeout literal %q in the Rust adoption", literal)
		}
	}
	source := constraintHead + strings.Replace(rustCrashFixture, "@SINK@", "abstraction.logging/sink@1", 1)
	for _, name := range adoptConstantNames {
		var kept []string
		for _, line := range strings.Split(source, "\n") {
			if !strings.HasPrefix(line, "const ") || !strings.Contains(line, " "+name+" ") {
				kept = append(kept, line)
			}
		}
		def, e := parse(strings.Join(kept, "\n"))
		if e != nil {
			t.Fatal(e)
		}
		if _, err := rsAdopt(enumCarriers(def)); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("adoption without %s: %v", name, err)
		}
	}
	if _, err := rsAdopt(enumCarriers(rustCrashDefinition(t, "example.log/sink@1"))); err == nil || !strings.Contains(err.Error(), "ResolvedSink") {
		t.Fatalf("a foreign sink: %v", err)
	}

	path := filepath.Join(t.TempDir(), "log.thrift")
	if e := os.WriteFile(path, []byte(constraintHead+strings.Replace(rustCrashFixture, "@SINK@", "abstraction.logging/sink@1", 1)), 0600); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	if e := run([]string{path, "--paths", "rust", "--adopt-only"}, &out); e != nil {
		t.Fatal(e)
	}
	if strings.TrimSpace(out.String()) != "rust-logging/src/adopt.rs" {
		t.Fatalf("--adopt-only rust paths %q", out.String())
	}
}
