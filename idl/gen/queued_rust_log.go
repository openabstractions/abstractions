package main

import (
	"fmt"
	"strings"
)

// The Rust log bridge (ruling 2026-11-24 rust log bridge) is the crate
// log-over-abstraction-logging beside the facade logging crate: its src/lib.rs
// is a log::Log that queues each log::Record through the facade's AsyncWriter,
// and start and start_with, which start logging through the facade and
// install it. Its levels are the definition's level table, with Trace one
// step below DEBUG (LOG-R4), and its flush waits up to the definition's write
// timeout. The crate's Cargo.toml and README.md are packaging.

// rsLogBridgeFacade is the facade logging crate the bridge starts through, as
// its Cargo.toml names it.
const rsLogBridgeFacade = "abstraction_facade_logging"

func rsQueuedLogBridge(def *Definition, q queuedClient) (string, error) {
	if _, err := q.levelStep(); err != nil {
		return "", err
	}
	ns := namespaceFor(def.Namespaces, "rust")
	if ns == "" {
		return "", fmt.Errorf("the Rust log bridge needs the definition's namespace")
	}
	k := func(name string) string { return "logging::" + screamingName(name) }
	names := rsQueuedNames{replace: strings.NewReplacer(
		"@NS@", ns,
		"@FACADE@", rsLogBridgeFacade,
		"@CONTRACT@", q.Service.WireName,
		"@LEVEL_ERROR@", k("level_error"),
		"@LEVEL_WARN@", k("level_warn"),
		"@LEVEL_INFO@", k("level_info"),
		"@LEVEL_DEBUG@", k("level_debug"),
		"@WRITE_TIMEOUT@", k("default_write_timeout_ms"),
	)}
	return names.fill(rsLogBridgeTemplate)
}

// rsLogBridgeTemplate is rust-log-over-abstraction-logging/src/lib.rs.
const rsLogBridgeTemplate = `//! The ` + "`log`" + ` crate's macros over @NS@ (ruling 2026-11-24 rust log
//! bridge). ` + "`start`" + ` and ` + "`start_with`" + ` start logging as ` + "`@FACADE@`" + `'s do
//! [LOG-S17], install a ` + "`log::Log`" + ` that queues each ` + "`log::Record`" + ` through the
//! process's ` + "`logger()`" + ` [LOG-S12], and set ` + "`log`" + `'s maximum level to Info. An
//! application changes the level with ` + "`log::set_max_level`" + `.
//!
//! Levels are the definition's landmarks, and Trace is one step below DEBUG,
//! DEBUG-4 [LOG-R3, LOG-R4]. Each record carries the attributes ` + "`logger`" + ` (the
//! record's target), ` + "`source`" + ` (file:line), ` + "`thread`" + ` (the thread's name) and the
//! record's key-values as text [LOG-R5]. A key-value of one of those names
//! replaces the bridge's value.
use @FACADE@::{logger, logging, AsyncWriter, Started};
use abstraction_facade_service::{Connector, Error, Machine, TransportError};
use std::collections::BTreeMap;
use std::time::{Duration, Instant};

/// How long ` + "`flush`" + ` waits for the queue to reach @CONTRACT@.
const FLUSH: Duration = Duration::from_millis(@WRITE_TIMEOUT@ as u64);

/// The WARN record ` + "`start`" + ` queues when ` + "`log`" + ` already has a logger.
const NOT_INSTALLED: &str = "log bridge not installed";

/// A ` + "`log::Level`" + ` on the definition's scale [LOG-R3, LOG-R4].
fn level_of(level: log::Level) -> i64 {
    match level {
        log::Level::Error => @LEVEL_ERROR@,
        log::Level::Warn => @LEVEL_WARN@,
        log::Level::Info => @LEVEL_INFO@,
        log::Level::Debug => @LEVEL_DEBUG@,
        log::Level::Trace => @LEVEL_DEBUG@ - (@LEVEL_INFO@ - @LEVEL_DEBUG@),
    }
}

/// Finds the writer the bridge queues into.
type Writer = fn() -> Option<&'static AsyncWriter>;

/// The writer of the process's ` + "`logger()`" + `, which the first start sets.
fn process_writer() -> Option<&'static AsyncWriter> {
    logger().map(Started::writer)
}

/// The ` + "`log::Log`" + ` the bridge installs.
struct Bridge {
    writer: Writer,
}

/// The text of ` + "`value`" + `. A ` + "`Display`" + ` that fails keeps the text written before it,
/// and the record is still queued.
fn text(value: &dyn std::fmt::Display) -> String {
    use std::fmt::Write;
    let mut out = String::new();
    let _ = write!(out, "{value}");
    out
}

/// Renders each key-value of a record as a text attribute.
struct Attributes<'a>(&'a mut BTreeMap<String, String>);

impl<'kvs> log::kv::VisitSource<'kvs> for Attributes<'_> {
    fn visit_pair(&mut self, key: log::kv::Key<'kvs>, value: log::kv::Value<'kvs>) -> Result<(), log::kv::Error> {
        self.0.insert(key.as_str().to_owned(), text(&value));
        Ok(())
    }
}

impl log::Log for Bridge {
    fn enabled(&self, metadata: &log::Metadata<'_>) -> bool {
        metadata.level() <= log::max_level()
    }

    fn log(&self, record: &log::Record<'_>) {
        let Some(writer) = (self.writer)() else {
            return;
        };
        let thread = std::thread::current();
        // The writer's own threads, named "@NS@ ...", queue nothing: a
        // record logged while delivering would feed the queue it drains.
        if thread.name().is_some_and(|name| name.starts_with("@NS@ ")) {
            return;
        }
        let mut attrs = BTreeMap::from([("logger".to_owned(), record.target().to_owned())]);
        if let (Some(file), Some(line)) = (record.file(), record.line()) {
            attrs.insert("source".to_owned(), format!("{file}:{line}"));
        }
        if let Some(name) = thread.name() {
            attrs.insert("thread".to_owned(), name.to_owned());
        }
        // Attributes never refuses a pair.
        let _ = record.key_values().visit(&mut Attributes(&mut attrs));
        writer.log(level_of(record.level()), &text(record.args()), attrs);
    }

    /// Waits up to the write timeout for the queue to reach the service.
    fn flush(&self) {
        let Some(writer) = (self.writer)() else {
            return;
        };
        let deadline = Instant::now() + FLUSH;
        while writer.counts().queued > 0 && Instant::now() < deadline {
            std::thread::sleep(Duration::from_millis(5));
        }
    }
}

/// Installs the bridge as ` + "`log`" + `'s logger and sets ` + "`log`" + `'s maximum level to Info.
fn install(writer: Writer) -> Result<(), log::SetLoggerError> {
    log::set_boxed_logger(Box::new(Bridge { writer }))?;
    log::set_max_level(log::LevelFilter::Info);
    Ok(())
}

/// Starts logging through the installed runtime the native connector selects
/// and installs the bridge. It returns at once and never fails for an absent
/// runtime; ` + "`Started::check`" + ` returns the resolution error [LOG-S11].
#[cfg(feature = "native")]
pub fn start(program: &str) -> Result<Started, Box<Error<abstraction_facade_native::TransportError>>> {
    start_with(abstraction_facade_native::discover(), program)
}

/// Starts logging through ` + "`machine`" + ` as ` + "`@FACADE@::start_with`" + ` does and
/// installs the bridge. When ` + "`log`" + ` already has a logger, the result is still
/// the ` + "`Started`" + `, which queues one WARN record naming the failure. Call it once
/// per process.
pub fn start_with<C>(machine: Machine<C>, program: &str) -> Result<Started, Box<Error<TransportError<C>>>>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    let started = @FACADE@::start_with(machine, program)?;
    if let Err(error) = install(process_writer) {
        started.warn(NOT_INSTALLED, &[("error", &error.to_string())]);
    }
    Ok(started)
}

#[cfg(test)]
mod tests;
`
