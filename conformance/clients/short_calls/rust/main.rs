//! Makes every case of abstraction-inference/testdata/short-calls.json through
//! the generated Rust short calls (inference and asks) and embed@1 client at the stand-in's
//! endpoint, over a facade Binding on the native abstraction_ipc connector, and
//! prints one CASE line per case (the cases file's "about" says how). The
//! runner hands the cases over as cases.tsv, one tab-separated line each:
//! name, call, model, text, text_bytes, inputs (joined by U+001F) and
//! cancel_after_ms.
//!
//!   short-call-consumer <cases.tsv> <endpoint>
use abstraction_asks_api as asks_api;
use abstraction_asks_recipes::{await_permission, AwaitPermissionInput, StepError as AsksStepError};
use abstraction_facade_native::NativeConnector;
use abstraction_facade_service::Binding;
use abstraction_inference_api as api;
use abstraction_inference_recipes::{
    answer, picture, speak, transcribe, AnswerInput, PictureInput, SpeakInput, StepError, TranscribeInput,
};
use api::Embedder as _;
use std::time::{Duration, Instant};

struct Case {
    name: String,
    call: String,
    model: String,
    text: String,
    inputs: Vec<String>,
    cancel_after_ms: u64,
}

fn quote(text: &str) -> String {
    let mut out = String::from("\"");
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out + "\""
}

/// The text of a step error: its cause, or else its call error.
fn step_cause<E: std::fmt::Debug>(e: &StepError<E>) -> String {
    if !e.cause.is_empty() {
        return e.cause.clone();
    }
    match &e.error {
        Some(api::CallError::Transport(t)) => format!("{t:?}"),
        Some(api::CallError::Refusal(r)) => r.to_string(),
        Some(api::CallError::Dispatch(word)) => word.to_string(),
        Some(api::CallError::Service(s)) => s.code.to_string(),
        None => String::new(),
    }
}

/// The text of an asks step error: its cause, or else its call error.
fn asks_step_cause<E: std::fmt::Debug>(e: &AsksStepError<E>) -> String {
    if !e.cause.is_empty() {
        return e.cause.clone();
    }
    match &e.error {
        Some(asks_api::CallError::Transport(t)) => format!("{t:?}"),
        Some(asks_api::CallError::Refusal(r)) => r.to_string(),
        Some(asks_api::CallError::Dispatch(word)) => word.to_string(),
        Some(asks_api::CallError::Service(s)) => s.code.to_string(),
        None => String::new(),
    }
}

/// identity.thrift's ipc_too_large: the receiver takes no request this long.
const TOO_LARGE: i32 = 11;

/// The transport status that ended a call, when a transport error did.
fn status<E>(e: &Option<api::CallError<E>>, status: impl Fn(&E) -> i32) -> Option<i32> {
    match e {
        Some(api::CallError::Transport(t)) => Some(status(t)),
        _ => None,
    }
}

fn run(endpoint: &str, c: &Case) -> Vec<(String, String)> {
    let signal = abstraction_ipc::Cancellation::new().expect("cancellation");
    if c.cancel_after_ms > 0 {
        let late = signal.clone();
        let after = Duration::from_millis(c.cancel_after_ms);
        std::thread::spawn(move || {
            std::thread::sleep(after);
            late.signal();
        });
    }
    let binding = Binding::restore(
        NativeConnector::default(),
        endpoint,
        Some(Instant::now() + Duration::from_secs(20)),
        Some(signal),
        1 << 20,
    )
    .expect("binding");
    let mut observed = Vec::new();
    let failure = |cause: String, ended: Option<i32>| {
        let mut out = vec![("failed".to_string(), "true".to_string()), ("cause".to_string(), quote(&cause))];
        if ended == Some(abstraction_ipc::CANCELLED) {
            out.push(("cancelled".to_string(), "true".to_string()));
        }
        if ended == Some(TOO_LARGE) {
            out.push(("too_large".to_string(), "true".to_string()));
        }
        out
    };
    match c.call.as_str() {
        "Answer" => {
            let mut request = api::RequestV4::default();
            request.identity.key = format!("case-{}", c.model.replace('/', "-"));
            request.identity.history_epoch = "stand-in".to_string();
            request.target.model = c.model.clone();
            let part = api::ChatInputPart {
                kind: api::PartKind::Text,
                text: c.text.clone(),
                digest: String::new(),
                media_type: String::new(),
                call_id: String::new(),
                name: String::new(),
                arguments: String::new(),
            };
            request.content.messages = vec![api::ChatMessage { role: api::Role::User, parts: vec![part], reasoning: Vec::new() }];
            match answer(&binding, AnswerInput { request }) {
                Ok(out) => {
                    let text: String = out.parts.iter().map(|p| p.text.as_str()).collect();
                    observed.push(("answer".to_string(), quote(&text)));
                    observed.push(("parts".to_string(), out.parts.len().to_string()));
                    if let Some(r) = out.result {
                        observed.push(("outcome".to_string(), quote(r.outcome.as_str())));
                    }
                }
                Err(e) => observed = failure(step_cause(&e), status(&e.error, |t| t.status)),
            }
        }
        "Picture" => {
            let request = api::ImageRequestV2 {
                target: api::Target { model: c.model.clone(), selection_policy: String::new() },
                content: api::ImageRequestContent {
                    mode: api::ImageMode::Generate,
                    prompt: c.text.clone(),
                    size: "auto".to_string(),
                    count: 1,
                    image_digest: String::new(),
                    image_media_type: String::new(),
                    mask_digest: String::new(),
                    mask_media_type: String::new(),
                    guarantees: Vec::new(),
                    credential: String::new(),
                    required_extensions: Vec::new(),
                    extensions: Default::default(),
                },
            };
            match picture(&binding, PictureInput { request }) {
                Ok(out) => {
                    observed.push(("images".to_string(), out.images.len().to_string()));
                    if let Some(r) = out.reply {
                        observed.push(("outcome".to_string(), quote(r.outcome.as_str())));
                    }
                }
                Err(e) => observed = failure(step_cause(&e), status(&e.error, |t| t.status)),
            }
        }
        "Speak" => {
            let request = api::SpeechRequest {
                model: c.model.clone(),
                voice: "stand-in".to_string(),
                text: c.text.clone(),
                format: api::SpeechFormat::Wav,
                guarantees: Vec::new(),
                credential: String::new(),
                extensions: Default::default(),
            };
            match speak(&binding, SpeakInput { request }) {
                Ok(out) => {
                    let audio: Vec<u8> = out.chunks.iter().flat_map(|c| c.data.iter().copied()).collect();
                    observed.push(("audio".to_string(), quote(&String::from_utf8_lossy(&audio))));
                    observed.push(("chunks".to_string(), out.chunks.len().to_string()));
                    if let Some(r) = out.reply {
                        observed.push(("outcome".to_string(), quote(r.outcome.as_str())));
                    }
                }
                Err(e) => observed = failure(step_cause(&e), status(&e.error, |t| t.status)),
            }
        }
        "Transcribe" => {
            let request = api::TranscriptionRequest {
                model: c.model.clone(),
                audio_digest: format!("sha256:{}", "0".repeat(64)),
                media_type: "audio/wav".to_string(),
                language: String::new(),
                timestamps: api::TimestampMode::Segment,
                guarantees: Vec::new(),
                credential: String::new(),
                extensions: Default::default(),
            };
            match transcribe(&binding, TranscribeInput { request }) {
                Ok(out) => {
                    let text: String = out.segments.iter().map(|s| s.text.as_str()).collect();
                    observed.push(("segments".to_string(), out.segments.len().to_string()));
                    observed.push(("transcript".to_string(), quote(&text)));
                    if let Some(r) = out.reply {
                        observed.push(("outcome".to_string(), quote(r.outcome.as_str())));
                    }
                }
                Err(e) => observed = failure(step_cause(&e), status(&e.error, |t| t.status)),
            }
        }
        "Embed" => {
            let mut request = api::EmbedRequest::default();
            request.model = c.model.clone();
            request.inputs = c.inputs.clone();
            match api::EmbedderClient::new(binding.clone()).embed(request) {
                Ok(out) => {
                    observed.push(("dimensions".to_string(), out.dimensions.to_string()));
                    observed.push(("outcome".to_string(), quote(out.outcome.as_str())));
                    observed.push(("vectors".to_string(), out.vectors.len().to_string()));
                }
                Err(e) => observed = failure(format!("{e:?}"), None),
            }
        }
        "AwaitPermission" => {
            // The model names the question; "-" names none.
            let question = if c.model == "-" { String::new() } else { c.model.clone() };
            match await_permission(&binding, AwaitPermissionInput { question }) {
                Ok(out) => observed.push(("state".to_string(), quote(out.state.as_str()))),
                Err(e) => {
                    let ended = match &e.error {
                        Some(asks_api::CallError::Transport(t)) => Some(t.status),
                        _ => None,
                    };
                    observed = failure(asks_step_cause(&e), ended)
                }
            }
        }
        other => observed = failure(format!("the case names call {other}"), None),
    }
    observed
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.len() != 3 {
        println!("short-call-consumer <cases.tsv> <endpoint>");
        std::process::exit(if args.get(1).map(String::as_str) == Some("--help") { 0 } else { 2 });
    }
    let table = std::fs::read_to_string(&args[1]).expect("cases.tsv");
    for line in table.lines().filter(|l| !l.is_empty()) {
        let f: Vec<&str> = line.split('\t').collect();
        let bytes: usize = f[4].parse().unwrap_or(0);
        let case = Case {
            name: f[0].to_string(),
            call: f[1].to_string(),
            model: f[2].to_string(),
            text: if bytes > 0 { "a".repeat(bytes) } else { f[3].to_string() },
            inputs: if f[5].is_empty() { Vec::new() } else { f[5].split('\u{1f}').map(str::to_string).collect() },
            cancel_after_ms: f[6].parse().unwrap_or(0),
        };
        let mut observed = run(&args[2], &case);
        observed.sort();
        let body: Vec<String> = observed.iter().map(|(k, v)| format!("{}: {}", quote(k), v)).collect();
        println!("CASE\t{}\t{{{}}}", case.name, body.join(", "));
    }
}
