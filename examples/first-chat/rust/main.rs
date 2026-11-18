//! First chat call through OpenAbstractions' OpenAI-compatible address.
//!
//!     rustc main.rs -o first-chat && ./first-chat [model] [prompt]
//!
//! OPENAI_BASE_URL is the address the Panel shows (default
//! http://127.0.0.1:8793/v1) and OPENAI_API_KEY any text (default oa). With no
//! model named, the first model the address lists answers. Only the standard
//! library is used: one HTTP/1.0 request per call over a loopback socket. An
//! application would use its HTTP and JSON crates or an OpenAI client crate.
use std::io::{Read, Write};
use std::net::TcpStream;
use std::process::exit;

fn fail(message: &str) -> ! {
    eprintln!("{message}");
    exit(1)
}

/// call sends body (GET when empty) to path under the base URL and returns
/// the reply body of a 200 reply.
fn call(base: &str, key: &str, path: &str, body: &str) -> String {
    let rest = base.strip_prefix("http://").unwrap_or_else(|| fail("OPENAI_BASE_URL must start with http://"));
    let (host, prefix) = rest.split_once('/').map(|(h, p)| (h, format!("/{p}"))).unwrap_or((rest, String::new()));
    let mut stream = TcpStream::connect(host).unwrap_or_else(|e| fail(&format!("{base}: {e}")));
    let method = if body.is_empty() { "GET" } else { "POST" };
    let request = format!(
        "{method} {prefix}{path} HTTP/1.0\r\nHost: {host}\r\nAuthorization: Bearer {key}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    stream.write_all(request.as_bytes()).unwrap_or_else(|e| fail(&e.to_string()));
    let mut reply = String::new();
    stream.read_to_string(&mut reply).unwrap_or_else(|e| fail(&e.to_string()));
    let (head, content) = reply.split_once("\r\n\r\n").unwrap_or((&reply, ""));
    if head.split(' ').nth(1) != Some("200") {
        fail(&format!("{path} {}: {content}", head.lines().next().unwrap_or("")));
    }
    content.to_string()
}

/// string_after returns the JSON string value that follows the first
/// occurrence of name after from, with its escapes decoded.
fn string_after(json: &str, from: &str, name: &str) -> Option<String> {
    let start = json.find(from)?;
    let key = format!("\"{name}\":");
    let at = start + json[start..].find(&key)? + key.len();
    let mut chars = json[at..].trim_start().strip_prefix('"')?.chars();
    let mut out = String::new();
    while let Some(c) = chars.next() {
        match c {
            '"' => return Some(out),
            '\\' => match chars.next()? {
                'n' => out.push('\n'),
                't' => out.push('\t'),
                'r' => out.push('\r'),
                'u' => {
                    let code: String = chars.by_ref().take(4).collect();
                    out.push(char::from_u32(u32::from_str_radix(&code, 16).ok()?).unwrap_or('\u{fffd}'));
                }
                other => out.push(other),
            },
            c => out.push(c),
        }
    }
    None
}

fn quoted(text: &str) -> String {
    let mut out = String::from("\"");
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

fn main() {
    let base = std::env::var("OPENAI_BASE_URL").unwrap_or_else(|_| "http://127.0.0.1:8793/v1".into());
    let base = base.trim_end_matches('/');
    let key = std::env::var("OPENAI_API_KEY").unwrap_or_else(|_| "oa".into());
    let args: Vec<String> = std::env::args().collect();
    let model = match args.get(1) {
        Some(model) => model.clone(),
        None => string_after(&call(base, &key, "/models", ""), "\"data\"", "id")
            .unwrap_or_else(|| fail("No model is served yet. Add one on the Panel's Models page.")),
    };
    let prompt = args.get(2).map(String::as_str).unwrap_or("Say hello in five words.");
    let body = format!(
        "{{\"model\":{},\"messages\":[{{\"role\":\"user\",\"content\":{}}}]}}",
        quoted(&model),
        quoted(prompt)
    );
    let reply = call(base, &key, "/chat/completions", &body);
    println!("{}", string_after(&reply, "\"message\"", "content").unwrap_or_else(|| fail(&reply)));
}
