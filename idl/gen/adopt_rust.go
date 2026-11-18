package main

import (
	"fmt"
	"strings"
)

// The Rust adoption lives in the facade logging crate
// (abstraction-facade/rust-logging), beside AsyncWriter, which it composes,
// and resolve_logging_sink, which its sink binds through. start_with takes
// any facade machine and is always
// built; start resolves through the installed runtime's native connector and
// is built with the crate's default "native" feature; a crate with its own
// connector turns default features off.
func init() {
	adoptEmitters["rust"] = adoptEmitter{path: "rust-logging/src/adopt.rs", emit: rsAdopt}
}

// rsSinkContract is the contract resolve_logging_sink resolves (queued_rust.go,
// from the definition's client = "queued" service).
const rsSinkContract = "abstraction.logging/sink@1"

func rsAdopt(def *Definition) (string, error) {
	sink, crash, _, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	if sink.WireName != rsSinkContract {
		return "", fmt.Errorf("the Rust facade's ResolvedSink and resolve_logging_sink resolve %s, and the adopted sink is %s", rsSinkContract, sink.WireName)
	}
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	// Each level and timeout is the generated constant of logging.thrift
	// (ruling 2026-11-23 logging adoption, M1).
	k := func(name string) string { return "crate::logging::" + screamingName(name) }
	return strings.NewReplacer(
		"@@", "`",
		"{{sink}}", sink.WireName,
		"{{crash}}", crash.WireName,
		"{{Crash}}", crash.Name,
		"{{FLUSH}}", k("crash_flush_timeout_ms"),
		"{{CLOSE}}", k("default_close_timeout_ms"),
		"{{WRITEMS}}", k("default_write_timeout_ms"),
		"{{DEBUG}}", k("level_debug"),
		"{{INFO}}", k("level_info"),
		"{{WARN}}", k("level_warn"),
		"{{ERROR}}", k("level_error"),
	).Replace(rsAdoptTemplate), nil
}

const rsAdoptTemplate = `//! One-line adoption (designs/0.9.0/logging.md L2, CONTRACT.md LOG-S11,
//! LOG-S17, LOG-S18): queue records through an AsyncWriter whose thread
//! resolves {{sink}}, install the generated crash hook over
//! {{crash}} and set the process's logger(). Starting never waits and
//! never fails for an absent runtime; @@Started::check@@ waits for the binding
//! within the caller's deadline and returns the resolution error.
use crate::logging::{{Crash}}Client;
use crate::{AsyncOptions, AsyncWriter, Counts, Deliver, DeliveryError};
use abstraction_facade_service::{wire::Scope, Binding, Connector, Error, FrameTransport, Machine, TransportError};
use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, OnceLock, Weak};
use std::time::{Duration, Instant};

/// How long a panic waits for the records still queued before it reports.
const CRASH_FLUSH: Duration = Duration::from_millis({{FLUSH}} as u64);
/// How long one write to the bound sink may take.
const WRITE: Duration = Duration::from_millis({{WRITEMS}} as u64);
/// How long the queue drains at close once the sink is bound, when the caller
/// gave no deadline.
const DRAIN: Duration = Duration::from_millis({{CLOSE}} as u64);

static LOGGER: OnceLock<Started> = OnceLock::new();

/// The process's logger: the one the first @@start@@ or @@start_with@@ set,
/// or None before it.
pub fn logger() -> Option<&'static Started> {
    LOGGER.get()
}

/// The resolution error @@Started::check@@ returns. @@downcast@@ gives back the
/// facade's error, @@Error<TransportError<C>>@@ of the machine @@start_with@@
/// was given.
pub struct CheckError {
    message: String,
    error: Box<dyn std::any::Any>,
}

impl CheckError {
    fn new<E: std::any::Any + std::fmt::Display>(error: E) -> Self {
        Self { message: error.to_string(), error: Box::new(error) }
    }
    /// The facade's error, when it is an @@E@@.
    pub fn downcast<E: 'static>(self) -> Result<Box<E>, Self> {
        match self.error.downcast::<E>() {
            Ok(error) => Ok(error),
            Err(error) => Err(Self { message: self.message, error }),
        }
    }
}

impl std::fmt::Debug for CheckError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("CheckError").field("message", &self.message).finish_non_exhaustive()
    }
}

impl std::fmt::Display for CheckError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for CheckError {}

/// The binding @@Started@@ waits for, without the machine's type.
trait Bind: Send + Sync {
    /// Whether the sink was ever bound.
    fn bound(&self) -> bool;
    /// Binds within @@deadline@@, or as long as the runtime answers.
    fn check(&self, deadline: Option<Instant>) -> Result<(), CheckError>;
}

/// The adopted logger. Records queue at once and reach the service from the
/// writer's thread. Dropping the handle @@start@@ returned closes it as
/// @@close(None)@@ does.
pub struct Started {
    writer: Arc<AsyncWriter>,
    binding: Arc<dyn Bind>,
    /// The handle @@start@@ returned, which closes when dropped.
    owner: bool,
}

/// Waits until the writer holds no queued record, or @@within@@ passes.
fn drain(writer: &AsyncWriter, within: Duration) {
    let deadline = Instant::now() + within;
    while writer.counts().queued > 0 && Instant::now() < deadline {
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// Closes as Go's Handler.Close does: a sink that never bound tries once more
/// within @@timeout@@, or as long as the runtime answers without one; when that
/// fails every queued record is counted failed and one stderr line reports
/// them. Then the queue drains for the rest of @@timeout@@, or for DRAIN.
fn finish(writer: &AsyncWriter, binding: &dyn Bind, timeout: Option<Duration>) -> Counts {
    let deadline = timeout.map(|timeout| Instant::now() + timeout);
    if !binding.bound() && writer.counts().accepted > 0 {
        if let Err(error) = binding.check(deadline) {
            let mut counts = writer.counts();
            counts.failed += counts.abandoned + counts.queued as u64;
            counts.abandoned = 0;
            counts.queued = 0;
            counts.last_error = error.to_string();
            eprintln!("abstraction.logging: {} records not delivered: {error}", counts.failed);
            return counts;
        }
    }
    drain(writer, deadline.map_or(DRAIN, |deadline| deadline.saturating_duration_since(Instant::now())));
    writer.counts()
}

impl Started {
    /// Queues one record at @@level@@, a number on LOG-R3's scale. Returns false
    /// when the queue dropped it.
    pub fn log(&self, level: i64, message: &str, attrs: &[(&str, &str)]) -> bool {
        let attrs: BTreeMap<String, String> = attrs.iter().map(|(k, v)| ((*k).to_owned(), (*v).to_owned())).collect();
        self.writer.log(level, message, attrs)
    }
    pub fn debug(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log({{DEBUG}}, message, attrs)
    }
    pub fn info(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log({{INFO}}, message, attrs)
    }
    pub fn warn(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log({{WARN}}, message, attrs)
    }
    pub fn error(&self, message: &str, attrs: &[(&str, &str)]) -> bool {
        self.log({{ERROR}}, message, attrs)
    }
    /// The writer, for counts and full records.
    pub fn writer(&self) -> &AsyncWriter {
        &self.writer
    }
    /// Waits until {{sink}} is bound, until @@deadline@@ or, with None, as
    /// long as the runtime answers. The error is the facade's resolution
    /// error (see @@CheckError::downcast@@).
    pub fn check(&self, deadline: Option<Instant>) -> Result<(), CheckError> {
        self.binding.check(deadline)
    }
    /// Waits for the queue to reach the service and returns the counts.
    /// @@timeout@@ is the caller's limit. Without one, a sink that never bound
    /// waits for its first binding as long as the runtime answers, then the
    /// queue drains for the close timeout. When the binding fails, every
    /// queued record is counted failed and one stderr line reports them.
    /// logger() keeps the writer accepting records.
    pub fn close(mut self, timeout: impl Into<Option<Duration>>) -> Counts {
        self.owner = false;
        finish(&self.writer, &*self.binding, timeout.into())
    }
}

impl Drop for Started {
    fn drop(&mut self) {
        if self.owner {
            finish(&self.writer, &*self.binding, None);
        }
    }
}

/// The binding of {{sink}} the writer's sink and @@Started::check@@ share.
struct Shared<C: Connector> {
    machine: Machine<C>,
    /// A client @@check@@ bound, which the writer's sink takes.
    handoff: Mutex<Option<Binding<C>>>,
    bound: AtomicBool,
    crash: Arc<LazyCrash<C>>,
}

impl<C> Shared<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    /// Records the first binding and resolves the crash service on a thread
    /// of its own.
    fn mark_bound(&self) {
        if !self.bound.swap(true, Ordering::SeqCst) {
            let crash = Arc::clone(&self.crash);
            let _ = std::thread::Builder::new().name("abstraction.logging crash binding".into()).spawn(move || {
                let _ = crash.binding();
            });
        }
    }
}

impl<C> Bind for Shared<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    fn bound(&self) -> bool {
        self.bound.load(Ordering::SeqCst)
    }
    fn check(&self, deadline: Option<Instant>) -> Result<(), CheckError> {
        if self.bound() {
            return Ok(());
        }
        let machine = match deadline {
            Some(deadline) => self.machine.clone().with_deadline(deadline),
            None => self.machine.clone(),
        };
        let client = machine.resolve_service(crate::LOGGING_SINK_CONTRACT, vec![], Scope::Local).map_err(CheckError::new)?;
        *self.handoff.lock().unwrap_or_else(|poisoned| poisoned.into_inner()) = Some(client);
        self.mark_bound();
        Ok(())
    }
}

/// The writer's sink: it resolves {{sink}} on the writer's thread at the
/// first delivery and at the first delivery after each rebind [LOG-S11,
/// LOG-S12].
struct LazySink<C: Connector> {
    shared: Arc<Shared<C>>,
    client: Option<Binding<C>>,
}

impl<C> LazySink<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    fn bind(&mut self) -> Result<(), DeliveryError> {
        let handed = self.shared.handoff.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).take();
        let client = match handed {
            Some(client) => client,
            None => match self.shared.machine.resolve_service(crate::LOGGING_SINK_CONTRACT, vec![], Scope::Local) {
                Ok(client) => client,
                Err(Error::Resolution(refused)) => {
                    return Err(DeliveryError::resolution(refused.failure.status(), refused.to_string()))
                }
                Err(other) => return Err(DeliveryError::write_failed(other.to_string())),
            },
        };
        self.client = Some(client);
        self.shared.mark_bound();
        Ok(())
    }
}

impl<C> Deliver for LazySink<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    fn deliver(&mut self, record: &crate::logging::Record) -> Result<(), DeliveryError> {
        use crate::logging::Sink;
        if self.client.is_none() {
            self.bind()?;
        }
        // The binding took no time of its own; only this write is bounded by
        // the write timeout, so a slow first binding delivers the record once.
        match &self.client {
            Some(binding) => {
                let bounded = binding
                    .with_call_deadline(Instant::now() + WRITE)
                    .map_err(|error| DeliveryError::write_failed(format!("{error:?}")))?;
                crate::logging::SinkClient::new(bounded).write(record.clone()).map_err(crate::delivery_error)
            }
            None => Err(DeliveryError::write_failed("abstraction.logging: sink not bound")),
        }
    }

    /// Forgets the client; the next delivery resolves the sink again, so a
    /// resolution in progress never holds the writer past its retry.
    fn rebind(&mut self) -> Result<(), DeliveryError> {
        self.client = None;
        Ok(())
    }
}

/// A crash service that was not bound, or that the runtime does not offer.
#[derive(Debug)]
struct CrashUnbound(String);

impl std::fmt::Display for CrashUnbound {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.0)
    }
}

/// The crash hook's transport: it resolves {{crash}} once, after the sink
/// binds or at the first report. A runtime that does not offer it queues one
/// warning on the writer.
struct LazyCrash<C: Connector> {
    machine: Machine<C>,
    state: Mutex<CrashState<C>>,
    writer: OnceLock<Weak<AsyncWriter>>,
}

enum CrashState<C: Connector> {
    Unresolved,
    Bound(Binding<C>),
    Refused(String),
}

impl<C> LazyCrash<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    /// Runs @@call@@ on the bound crash service, resolving it first.
    fn with_binding<T>(&self, call: impl FnOnce(&Binding<C>) -> Result<T, CrashUnbound>) -> Result<T, CrashUnbound> {
        let mut state = self.state.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
        if matches!(*state, CrashState::Unresolved) {
            match self.machine.resolve_service("{{crash}}", vec![], Scope::Local) {
                Ok(binding) => *state = CrashState::Bound(binding),
                Err(Error::Resolution(refused)) => {
                    let message = refused.to_string();
                    if let Some(writer) = self.writer.get().and_then(Weak::upgrade) {
                        writer.log({{WARN}}, "crash reports unavailable", BTreeMap::from([("error".to_owned(), message.clone())]));
                    }
                    *state = CrashState::Refused(message);
                }
                Err(other) => return Err(CrashUnbound(other.to_string())),
            }
        }
        match &*state {
            CrashState::Bound(binding) => call(binding),
            CrashState::Refused(message) => Err(CrashUnbound(message.clone())),
            CrashState::Unresolved => Err(CrashUnbound("abstraction.logging: crash service not bound".into())),
        }
    }

    fn binding(&self) -> Result<(), CrashUnbound> {
        self.with_binding(|_| Ok(()))
    }
}

impl<C> FrameTransport for LazyCrash<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    type Error = CrashUnbound;
    fn write_frame(&self, frame: &[u8]) -> Result<(), CrashUnbound> {
        self.with_binding(|binding| binding.write_frame(frame).map_err(|error| CrashUnbound(format!("{error:?}"))))
    }
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, CrashUnbound> {
        self.with_binding(|binding| binding.exchange_frame(frame).map_err(|error| CrashUnbound(format!("{error:?}"))))
    }
}

/// The crash client's transport, sharing the LazyCrash the sink's first
/// binding resolves.
struct CrashTransport<C: Connector>(Arc<LazyCrash<C>>);

impl<C> FrameTransport for CrashTransport<C>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    type Error = CrashUnbound;
    fn write_frame(&self, frame: &[u8]) -> Result<(), CrashUnbound> {
        self.0.write_frame(frame)
    }
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, CrashUnbound> {
        self.0.exchange_frame(frame)
    }
}

/// Starts logging through the installed runtime the native connector
/// selects. It returns at once and never fails for an absent runtime
/// (LOG-S11): @@Started::check@@ returns the resolution error. The result
/// stays a @@Result@@ so code written for an earlier start keeps compiling.
#[cfg(feature = "native")]
pub fn start(program: &str) -> Result<Started, Box<Error<abstraction_facade_native::TransportError>>> {
    start_with(abstraction_facade_native::discover(), program)
}

/// Starts logging through @@machine@@ and returns at once. The writer's thread
/// resolves {{sink}}, waiting as long as the runtime answers, and retries
/// with backoff while it is absent. The panic hook installs now and reports
/// @@program@@'s crash after the records queued before it, waiting for them up
/// to CRASH_FLUSH; {{crash}} resolves after the sink binds or at the
/// first crash, and a runtime without it queues one warning naming the
/// failure. The first call sets logger(). Call it once per process.
pub fn start_with<C>(machine: Machine<C>, program: &str) -> Result<Started, Box<Error<TransportError<C>>>>
where
    C: Connector + Send + Sync + 'static,
    C::Transport: Send + Sync,
    C::Cancellation: Send + Sync,
    TransportError<C>: std::fmt::Debug,
{
    let crash = Arc::new(LazyCrash { machine: machine.clone(), state: Mutex::new(CrashState::Unresolved), writer: OnceLock::new() });
    let shared = Arc::new(Shared { machine, handoff: Mutex::new(None), bound: AtomicBool::new(false), crash: Arc::clone(&crash) });
    let sink = LazySink { shared: Arc::clone(&shared), client: None };
    let writer = Arc::new(AsyncWriter::new(sink, AsyncOptions { program: program.into(), write_timeout: None, ..Default::default() }));
    let _ = crash.writer.set(Arc::downgrade(&writer));
    {{Crash}}Client::new(CrashTransport(crash)).install_crash_hook(program);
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
    let binding: Arc<dyn Bind> = shared;
    let _ = LOGGER.set(Started { writer: Arc::clone(&writer), binding: Arc::clone(&binding), owner: false });
    Ok(Started { writer, binding, owner: true })
}
`
