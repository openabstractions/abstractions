//! The Rust program of the logging adoption runner (designs/0.9.0/logging.md
//! L2, L5). It adopts logging as "adopt-rust" against an explicit, unverified
//! runtime endpoint through the generated start_with.
//!
//!   write <endpoint>  log one INFO record, drain, exit 0 when it was written
//!   crash <endpoint>  panic in force_crash; the crash hook reports it and the
//!                     process ends as a Rust panic does (exit code 101)
use std::process::ExitCode;
use std::time::Duration;

#[inline(never)]
fn force_crash() -> ! {
    panic!("forced crash from rust")
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().collect();
    if args.len() != 3 || !matches!(args[1].as_str(), "write" | "crash") {
        eprintln!("usage: logging-adoption-rust write|crash <endpoint>");
        return ExitCode::from(2);
    }
    let machine = abstraction_facade_native::Machine::new(args[2].as_str());
    let log = match abstraction_facade_logging::start_with(machine, "adopt-rust") {
        Ok(log) => log,
        Err(error) => {
            eprintln!("start: {error}");
            return ExitCode::from(1);
        }
    };
    if args[1] == "crash" {
        force_crash();
    }
    log.info("first record from rust", &[("language", "rust")]);
    let counts = log.close(Duration::from_secs(5));
    if counts.written != 1 || counts.accepted != 1 {
        eprintln!("not drained: {counts:?}");
        return ExitCode::from(1);
    }
    ExitCode::SUCCESS
}
