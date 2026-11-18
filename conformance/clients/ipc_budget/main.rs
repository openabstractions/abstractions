use abstraction_facade_native::{Cancellation, Machine, Scope};
use abstraction_frame::{FrameTransport as Exchange, ScopedTransport};
use abstraction_ipc::{Error, FrameTransport};
use std::io::Read;
use std::time::{Duration, Instant};

fn main() {
    let args: Vec<_> = std::env::args().skip(1).collect();
    let (resolver, control, args) = match args.as_slice() {
        [mode, resolver, rest @ ..] if mode == "--facade" => (Some(resolver.as_str()), None, rest),
        [mode, resolver, control, rest @ ..] if mode == "--facade-control"
            && matches!(control.as_str(), "cancel" | "eof") =>
            (Some(resolver.as_str()), Some(control.as_str()), rest),
        rest => (None, None, rest),
    };
    let [endpoint, configured, caller] = args else {
        panic!("expected endpoint, configured milliseconds and caller milliseconds or none");
    };
    let configured = Duration::from_millis(configured.parse().expect("configured milliseconds"));
    let started = Instant::now();
    let deadline = (caller != "none").then(|| {
        started + Duration::from_millis(caller.parse().expect("caller milliseconds"))
    });
    if let Some(resolver) = resolver {
        let mut machine = Machine::new(resolver);
        let cancellation = control.map(|_| Cancellation::new().expect("fixture cancellation"));
        if let Some(token) = cancellation.clone() {
            machine = machine.with_cancellation(token);
        }
        if let Some(deadline) = deadline {
            machine = machine.with_deadline(deadline);
        }
        let binding = machine
            .resolve_service("abstraction.facade/endpoint@1", vec![], Scope::Local)
            .expect("resolve through the live native listener");
        assert_eq!(binding.endpoint(), endpoint);
        let binding = binding.with_call_budget(configured);
        if let Some(control) = control {
            assert!(configured.is_zero() && deadline.is_none());
            let scope = binding.call_scope().expect("hold the unbudgeted binding");
            let canceller = (control == "cancel").then(|| {
                let token = cancellation.expect("fixture token");
                std::thread::spawn(move || {
                    // The listener signals after receiving the complete request.
                    if std::io::stdin().read_exact(&mut [0]).is_ok() {
                        token.signal();
                    }
                })
            });
            report(&scope, Instant::now());
            if let Some(canceller) = canceller {
                canceller.join().expect("fixture cancellation reader");
            }
        } else {
            report(&binding, Instant::now());
        }
    } else {
        let mut transport = FrameTransport::new(endpoint, configured).unwrap().with_sessions(true);
        if let Some(deadline) = deadline {
            transport = transport.with_deadline(deadline);
        }
        report(&transport, started);
    }
}

fn report(transport: &impl Exchange<Error = Error>, started: Instant) {
    match transport.exchange_frame_timed(b"{}", b"{\"timeout_ms\":", b"}") {
        Ok(reply) => println!("reply {}", String::from_utf8(reply).expect("UTF-8 reply")),
        Err(error) => println!("error {} {}", error.status, started.elapsed().as_millis()),
    }
}
