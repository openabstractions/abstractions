package main

import (
	"fmt"
	"strings"
)

// The Rust adoption lives in the facade logging crate
// (abstraction-facade/rust-logging), beside ResolvedSink and AsyncWriter,
// which it composes. start_with takes any facade machine and is always
// built; start resolves through the installed runtime's native connector and
// is built with the crate's default "native" feature; a crate with its own
// connector turns default features off.
func init() {
	adoptEmitters["rust"] = adoptEmitter{path: "rust-logging/src/adopt.rs", emit: rsAdopt}
}

// rsSinkContract is the contract the generated ResolvedSink resolves
// (queued_rust.go, from the definition's client = "queued" service).
const rsSinkContract = "abstraction.logging/sink@1"

func rsAdopt(def *Definition) (string, error) {
	sink, crash, _, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	if sink.WireName != rsSinkContract {
		return "", fmt.Errorf("the Rust facade's ResolvedSink resolves %s, and the adopted sink is %s", rsSinkContract, sink.WireName)
	}
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	// Each level and timeout is the generated constant of logging.thrift
	// (ruling 2026-11-23 logging adoption, M1).
	k := func(name string) string { return "crate::logging::" + screamingName(name) }
	var b strings.Builder
	fmt.Fprintf(&b, `//! One-line adoption (designs/0.9.0/logging.md L2, CONTRACT.md LOG-S17,
//! LOG-S18): resolve %[1]s and %[2]s, queue records through an
//! AsyncWriter, install the generated crash hook and set the process's
//! logger().
use crate::logging::%[3]sClient;
use crate::{AsyncOptions, AsyncWriter, Counts, ResolvedSink};
use abstraction_facade_service::{wire::Scope, Connector, Error, Machine, TransportError};
use std::collections::BTreeMap;
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

/// How long a panic waits for the records still queued before it reports.
const CRASH_FLUSH: Duration = Duration::from_millis(%[4]s as u64);
/// How long dropping the handle `+"`start`"+` returned waits for the queue.
const DRAIN: Duration = Duration::from_millis(%[5]s as u64);

static LOGGER: OnceLock<Started> = OnceLock::new();

/// The process's logger: the one the first `+"`start`"+` or `+"`start_with`"+` set,
/// or None before it.
pub fn logger() -> Option<&'static Started> {
    LOGGER.get()
}

/// The adopted logger. Records queue at once and reach the service from the
/// writer's thread. Dropping the handle `+"`start`"+` returned waits up to the
/// close timeout for the queue to reach the service.
pub struct Started {
    writer: Arc<AsyncWriter>,
    /// The handle `+"`start`"+` returned, which drains when dropped.
    owner: bool,
}

/// Waits until the writer holds no queued record, or `+"`within`"+` passes.
fn drain(writer: &AsyncWriter, within: Duration) {
    let deadline = Instant::now() + within;
    while writer.counts().queued > 0 && Instant::now() < deadline {
        std::thread::sleep(Duration::from_millis(5));
    }
}

impl Started {
    /// Queues one record at `+"`level`"+`, a number on LOG-R3's scale. Returns false
    /// when the queue dropped it.
    pub fn log(&self, level: i64, message: &str, attrs: &[(&str, &str)]) -> bool {
        let attrs: BTreeMap<String, String> = attrs.iter().map(|(k, v)| ((*k).to_owned(), (*v).to_owned())).collect();
        self.writer.log(level, message, attrs)
    }
    pub fn debug(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log(%[6]s, message, attrs)
    }
    pub fn info(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log(%[7]s, message, attrs)
    }
    pub fn warn(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log(%[8]s, message, attrs)
    }
    pub fn error(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log(%[9]s, message, attrs)
    }
    /// The writer, for counts and full records.
    pub fn writer(&self) -> &AsyncWriter {
        &self.writer
    }
    /// Waits up to `+"`timeout`"+` for the queue to reach the service and returns the
    /// counts. logger() keeps the writer accepting records.
    pub fn close(mut self, timeout: Duration) -> Counts {
        self.owner = false;
        drain(&self.writer, timeout);
        self.writer.counts()
    }
}

impl Drop for Started {
    fn drop(&mut self) {
        if self.owner {
            drain(&self.writer, DRAIN);
        }
    }
}

/// Starts logging through the installed runtime the native connector
/// selects. With no runtime the result is the facade's resolution error,
/// runtime_unavailable, and nothing is installed (LOG-S11). The error is
/// boxed: the facade's error is large, and `+"`?`"+` into `+"`Box<dyn Error>`"+` keeps it.
#[cfg(feature = "native")]
pub fn start(program: &str) -> Result<Started, Box<Error<abstraction_facade_native::TransportError>>> {
    start_with(abstraction_facade_native::discover(), program)
}

/// Starts logging through `+"`machine`"+`: resolves %[1]s, then %[2]s, and
/// installs the panic hook that reports `+"`program`"+`'s crash after the records
/// queued before it, waiting for them up to CRASH_FLUSH. The first call sets
/// logger(). An unresolved sink is the error. A runtime without %[2]s
/// leaves the hook uninstalled and queues one warning naming the failure.
/// Call it once per process.
pub fn start_with<C>(machine: Machine<C>, program: &str) -> Result<Started, Box<Error<TransportError<C>>>>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    let sink = ResolvedSink::resolve(machine.clone(), vec![], Scope::Local).map_err(Box::new)?;
    let crash = machine.resolve_service(%[2]q, vec![], Scope::Local);
    let writer = Arc::new(AsyncWriter::new(sink, AsyncOptions { program: program.into(), ..Default::default() }));
    match crash {
        Ok(binding) => {
            %[3]sClient::new(binding).install_crash_hook(program);
            // Runs before the crash hook. The writer's own threads, named
            // "abstraction.logging ...", may hold its lock and do not wait.
            let queued = Arc::downgrade(&writer);
            let report = std::panic::take_hook();
            std::panic::set_hook(Box::new(move |info| {
                let own = std::thread::current().name().is_some_and(|name| name.starts_with("abstraction.logging"));
                if let (false, Some(writer)) = (own, queued.upgrade()) {
                    drain(&writer, CRASH_FLUSH);
                }
                report(info);
            }));
        }
        Err(error) => {
            writer.log(%[8]s, "crash reports unavailable", BTreeMap::from([("error".to_owned(), error.to_string())]));
        }
    }
    let _ = LOGGER.set(Started { writer: Arc::clone(&writer), owner: false });
    Ok(Started { writer, owner: true })
}
`, sink.WireName, crash.WireName, crash.Name, k("crash_flush_timeout_ms"), k("default_close_timeout_ms"),
		k("level_debug"), k("level_info"), k("level_warn"), k("level_error"))
	return b.String(), nil
}
