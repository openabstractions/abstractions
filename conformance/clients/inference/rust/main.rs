//! A Rust application resolves abstraction.inference/chat@1 through the facade
//! over the native transport and drives the generated ChatClient: Start, Observe
//! pages to the end delta, and Cancel.
use abstraction_facade_inference::{wire, InferenceMachine};
use abstraction_facade_native::Machine;
use std::time::Instant;
use wire::Chat as _;

/// One observe waits up to 25 s, the page wait the removed Chat wrapper used;
/// the resolver binds each call with the call budget plus chat@1's longest wait.
const WAIT_MS: i64 = 25000;

/// Outcome and reason of the start refusal or end delta, the text of the part
/// deltas, the end reply, and when the first part arrived.
struct Run {
    outcome: wire::ReplyOutcome,
    reason: String,
    text: String,
    end: Option<wire::Reply>,
    first_ms: Option<f64>,
}

/// Start the request and observe it to its end delta. A start refusal is the reply.
fn run<C: wire::Chat>(chat: &C, request: wire::Request) -> Run
where
    C::Error: std::fmt::Debug,
{
    let started = Instant::now();
    let admission = chat.start(request).unwrap();
    if admission.outcome != wire::StartOutcome::Accepted {
        let outcome = wire::ReplyOutcome::from_wire(admission.outcome.as_str()).unwrap();
        return Run { outcome, reason: admission.reason, text: String::new(), end: None, first_ms: None };
    }
    let (mut cursor, mut text, mut first_ms) = (0, String::new(), None);
    loop {
        let page = chat.observe(admission.operation.clone(), cursor, 256, 65536, WAIT_MS).unwrap();
        assert_eq!(page.outcome, wire::PageOutcome::Page, "{page:?}");
        cursor = page.next;
        let at_end = page.at_end;
        for delta in page.deltas {
            match delta.kind {
                wire::DeltaKind::Part => {
                    first_ms.get_or_insert_with(|| started.elapsed().as_secs_f64() * 1000.0);
                    text.push_str(&delta.part.unwrap().text);
                }
                wire::DeltaKind::End => {
                    let end = delta.end.unwrap();
                    return Run { outcome: end.outcome, reason: end.reason.clone(), text, end: Some(end), first_ms };
                }
                _ => {}
            }
        }
        assert!(!at_end, "the operation ended without an end delta");
    }
}

fn request(model: &str, text: &str) -> wire::Request {
    wire::Request {
        model: model.into(),
        messages: vec![wire::Message {
            role: wire::Role::User,
            parts: vec![wire::Part {
                kind: wire::PartKind::Text,
                text: text.into(),
                digest: String::new(),
                media_type: String::new(),
                call_id: String::new(),
                name: String::new(),
                arguments: String::new(),
            }],
        }],
        tools: vec![],
        options: None,
        extensions: Default::default(),
        required_extensions: vec![],
        guarantees: vec![wire::request_guarantee::LOCAL_ONLY.to_string()],
        credential: String::new(),
    }
}

fn main() {
    let a: Vec<String> = std::env::args().collect();
    if a.len() == 2 && a[1] == "--help" {
        println!("inference-consumer <runtime> <runtime without inference> refused|served");
        return;
    }
    assert!(a.len() == 4, "usage: inference-consumer <runtime> <runtime without inference> refused|served");
    match Machine::new(&a[2]).resolve_inference_chat(vec![], abstraction_facade_native::Scope::Local) {
        Ok(_) => panic!("a runtime without inference resolved chat@1"),
        Err(e) => assert!(format!("{e:?}").contains("Unavailable"), "absence: {e:?}"),
    }
    let chat = Machine::new(&a[1]).resolve_inference_chat(vec![], abstraction_facade_native::Scope::Local).unwrap();
    if a[3] == "refused" {
        let refused = run(&chat, request("fixture-chat:1b", "hi"));
        assert!(refused.outcome == wire::ReplyOutcome::NotPermitted && refused.reason == "rights:not_granted", "{:?}", refused.outcome);
        println!("PASS rust refused: absence=unavailable complete={}", refused.outcome.as_str());
        return;
    }
    assert_eq!(a[3], "served");
    let served = run(&chat, request("fixture-chat:1b", "hi"));
    let reply = served.end.as_ref().expect("end delta");
    assert!(
        reply.outcome == wire::ReplyOutcome::Completed
            && served.text == "Hello from the fixture runtime"
            && reply.host == "ollama"
            && reply.usage.input == 5,
        "{reply:?}"
    );
    let held = chat.start(request("fixture-chat:1b", "HOLD")).unwrap();
    assert_eq!(held.outcome, wire::StartOutcome::Accepted, "{held:?}");
    let mut cursor = 0;
    'parts: loop {
        let page = chat.observe(held.operation.clone(), cursor, 256, 65536, WAIT_MS).unwrap();
        assert_eq!(page.outcome, wire::PageOutcome::Page, "{page:?}");
        cursor = page.next;
        if page.deltas.iter().any(|d| d.kind == wire::DeltaKind::Part) {
            break 'parts;
        }
        assert!(!page.at_end, "HOLD ended before a part");
    }
    let cancelled = chat.cancel(held.operation.clone()).unwrap();
    assert_eq!(cancelled.outcome, wire::CancelOutcome::Cancelled, "{cancelled:?}");
    let denied = run(&chat, request("denied-chat", "hi"));
    assert!(denied.outcome == wire::ReplyOutcome::NotPermitted && denied.reason == "rights:not_granted", "{:?}", denied.outcome);
    println!("PASS rust served: complete, stream, cancel, refusal");
    println!("FIRST_TOKEN_MS rust {:.2}", served.first_ms.unwrap());
}
