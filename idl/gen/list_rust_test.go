package main

import (
	"path/filepath"
	"testing"
)

func init() {
	addListLane("rust", func(t *testing.T, d *Definition) {
		dir := t.TempDir()
		scenarios := listFixture(t, dir)
		copy := *d
		copy.SharedRustTransport = false
		writeNamespaceFile(t, dir, "rec.rs", genRust(&copy))
		writeNamespaceFile(t, dir, "main.rs", listRustRunner)
		runListProbe(t, dir, rustServiceCompiler(t), "--edition=2021", "main.rs", "-o", "probe.exe")
		judgeListRun(t, scenarios, runListProbe(t, dir, filepath.Join(dir, "probe.exe")))
	})
}

// The Rust runner reads the script with a small scanner: the test crate has no
// JSON library, and the script's strings carry only escaped quotes.
const listRustRunner = `mod rec;
use rec::*;
use std::cell::{Cell, RefCell};

fn field(obj: &str, key: &str) -> String {
    let at = obj.find(&format!("\"{}\":", key)).map(|i| i + key.len() + 3);
    let Some(at) = at else { return String::new() };
    let rest = &obj[at..];
    if let Some(body) = rest.strip_prefix('"') {
        let mut out = String::new();
        let mut chars = body.chars();
        while let Some(c) = chars.next() {
            match c {
                '\\' => match chars.next() { Some('n') => out.push('\n'), Some('u') => { let h: String = chars.by_ref().take(4).collect(); out.push(char::from_u32(u32::from_str_radix(&h, 16).unwrap()).unwrap()); } Some(o) => out.push(o), None => {} },
                '"' => break,
                _ => out.push(c),
            }
        }
        return out;
    }
    rest.chars().take_while(|c| c.is_ascii_digit()).collect()
}

fn objects(list: &str) -> Vec<String> {
    let (mut out, mut depth, mut start, mut quoted, mut escaped) = (Vec::new(), 0, 0, false, false);
    for (i, c) in list.char_indices() {
        if quoted { if escaped { escaped = false } else if c == '\\' { escaped = true } else if c == '"' { quoted = false } continue; }
        match c { '"' => quoted = true, '{' => { if depth == 0 { start = i } depth += 1 } '}' => { depth -= 1; if depth == 0 { out.push(list[start..=i].to_string()) } } _ => {} }
    }
    out
}

fn array<'a>(obj: &'a str, key: &str) -> &'a str {
    let at = obj.find(&format!("\"{}\":[", key)).unwrap() + key.len() + 4;
    let (mut depth, mut quoted, mut escaped) = (1, false, false);
    for (i, c) in obj[at..].char_indices() {
        if quoted { if escaped { escaped = false } else if c == '\\' { escaped = true } else if c == '"' { quoted = false } continue; }
        match c { '"' => quoted = true, '[' => depth += 1, ']' => { depth -= 1; if depth == 0 { return &obj[at..at + i] } } _ => {} }
    }
    panic!("unterminated array")
}

struct StandIn { calls: Vec<(String, String)>, limit: i64, key: String, n: Cell<usize>, bad: RefCell<String> }
impl FrameTransport for StandIn {
    type Error = String;
    fn write_frame(&self, _: &[u8]) -> Result<(), String> { Ok(()) }
    fn exchange_frame(&self, raw: &[u8]) -> Result<Vec<u8>, String> {
        let q = String::from_utf8_lossy(raw).chars().filter(|c| !c.is_whitespace()).collect::<String>();
        let n = self.n.get();
        if n >= self.calls.len() { *self.bad.borrow_mut() = "a call past the script".into(); return Err("a call past the script".into()); }
        self.n.set(n + 1);
        let (cursor, reply) = &self.calls[n];
        if field(&q, &self.key) != *cursor || field(&q, "limit") != self.limit.to_string() { *self.bad.borrow_mut() = format!("call {} sent {}", n + 1, q); }
        Ok(reply.clone().into_bytes())
    }
}

fn describe<P: std::fmt::Debug>(e: ListError<CallError<String>, P>) -> String {
    match e {
        ListError::Refused(outcome, _) => format!("refused:{}", outcome),
        ListError::Call(CallError::Service(s)) => format!("error:{}", s.code),
        other => format!("untyped:{:?}", other),
    }
}

fn quote(s: &str) -> String { format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\"")) }

fn main() {
    let script = std::fs::read_to_string("script.json").unwrap();
    let limit: i64 = field(&script, "limit").parse().unwrap();
    let mut report = Vec::new();
    for sc in objects(array(&script, "scenarios")) {
        let name = field(&sc, "name");
        let stop_after: usize = field(&sc, "stop_after").parse().unwrap_or(0);
        let calls: Vec<(String, String)> = objects(array(&sc, "calls")).iter().map(|c| (field(c, "cursor"), field(c, "reply"))).collect();
        let key = field(&sc, "field");
        if field(&sc, "method") == "ObserveEntries" {
            let follow = BookClient::new(StandIn { calls, limit, key, n: Cell::new(0), bad: RefCell::new(String::new()) });
            let (mut steps, mut given, mut end) = (Vec::new(), 0, "end".to_string());
            let ids = |list: &Vec<Entry>| list.iter().map(|e| e.id.as_str()).collect::<Vec<_>>().join(",");
            for step in follow.observe_entries_pages(field(&sc, "start"), limit, 0) {
                match step {
                    Ok(page) => {
                        steps.push(format!("{}:{}", page.outcome.as_str(), ids(&page.entries)));
                        given += 1;
                        if given == stop_after { end = "stopped".into(); break; }
                    }
                    Err(ListError::Restarted) => steps.push("restart".into()),
                    Err(e) => { end = describe(e); break; }
                }
            }
            steps.push(end);
            report.push(format!("{}:{{\"steps\":[{}],\"steps_calls\":{},\"bad\":{}}}", quote(&name), steps.iter().map(|s| quote(s)).collect::<Vec<_>>().join(","), follow.transport().n.get(), quote(&follow.transport().bad.borrow())));
            continue;
        }
        if field(&sc, "method") == "ListShelves" {
            let pages = BookClient::new(StandIn { calls, limit, key, n: Cell::new(0), bad: RefCell::new(String::new()) });
            let (mut steps, mut end) = (Vec::new(), "end".to_string());
            let ids = |list: &Vec<Entry>| list.iter().map(|e| e.id.as_str()).collect::<Vec<_>>().join(",");
            for step in pages.list_shelves_pages(limit) {
                match step {
                    Ok(page) => steps.push(format!("page:{}|{}", ids(&page.books), ids(&page.notes))),
                    Err(ListError::Restarted) => steps.push("restart".into()),
                    Err(e) => { end = describe(e); break; }
                }
            }
            steps.push(end);
            report.push(format!("{}:{{\"pages\":[{}],\"pages_calls\":{},\"bad\":{}}}", quote(&name), steps.iter().map(|s| quote(s)).collect::<Vec<_>>().join(","), pages.transport().n.get(), quote(&pages.transport().bad.borrow())));
            continue;
        }
        let items = BookClient::new(StandIn { calls: calls.clone(), limit, key: key.clone(), n: Cell::new(0), bad: RefCell::new(String::new()) });
        let (mut steps, mut given, mut end) = (Vec::new(), 0, "end".to_string());
        for step in items.list_entries_items(limit) {
            match step {
                Ok(item) => {
                    steps.push(format!("item:{}", item.id));
                    given += 1;
                    if given == stop_after { end = "stopped".into(); break; }
                }
                Err(ListError::Restarted) => steps.push("restart".into()),
                Err(e) => { end = describe(e); break; }
            }
        }
        steps.push(end);
        let all = BookClient::new(StandIn { calls, limit, key, n: Cell::new(0), bad: RefCell::new(String::new()) });
        let summary = match all.list_entries_all(limit) {
            Ok(v) => format!("all:{}", v.iter().map(|e| e.id.as_str()).collect::<Vec<_>>().join(",")),
            Err(e) => describe(e),
        };
        let bad = format!("{}{}", items.transport().bad.borrow(), all.transport().bad.borrow());
        report.push(format!("{}:{{\"items\":[{}],\"items_calls\":{},\"all\":{},\"all_calls\":{},\"bad\":{}}}", quote(&name), steps.iter().map(|s| quote(s)).collect::<Vec<_>>().join(","), items.transport().n.get(), quote(&summary), all.transport().n.get(), quote(&bad)));
    }
    print!("{{{}}}", report.join(","));
}
`
