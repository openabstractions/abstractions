package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The Rust queued client is the facade logging crate's root and writer
// (abstraction-facade/rust-logging): src/async_writer.rs holds AsyncWriter,
// its bounded queue, delivery thread, jittered backoff, rebind and gap
// record; src/lib.rs is the crate root, which resolves the queued sink and
// the history services through the facade machine (ResolvedSink and
// LoggingMachine) and re-exports the writer and the generated adoption.
// Rust's standard library has no logger. The generated Started and logger()
// of adopt.rs are the crate's own logger (ruling 2026-11-23 logging adoption,
// 3), and rust-log-over-abstraction-logging/src/lib.rs carries the log
// crate's macros into the queued writer (ruling 2026-11-24 rust log bridge).
func init() {
	queuedEmitters["rust"] = queuedEmitter{files: []queuedFile{
		{path: "rust-logging/src/async_writer.rs", emit: rsQueuedWriter},
		{path: "rust-logging/src/lib.rs", emit: rsQueuedCrateRoot},
		{path: "rust-log-over-abstraction-logging/src/lib.rs", emit: rsQueuedLogBridge},
	}}
}

// rsQueuedHistory are the history services the crate root resolves, by their
// definition names, with the method each wrapper calls.
var rsQueuedHistory = []struct{ service, method string }{
	{"HistoryReader", "Read"},
	{"HistoryObserver", "Observe"},
}

// rsQueuedPage is the page struct both history methods return and its
// outcome enum; the wrappers check every page against its cursor and bounds.
const (
	rsQueuedPage        = "Page"
	rsQueuedPageOutcome = "PageOutcome"
)

// rsQueuedAttestation are the claim fields the writer's hop 0 claim sets.
var rsQueuedAttestation = []string{"by", "program", "uid", "gid", "pid"}

// rsQueuedNames are the definition's names both files are written against.
type rsQueuedNames struct {
	replace *strings.Replacer
}

func rsQueuedNamesOf(def *Definition, q queuedClient) (rsQueuedNames, error) {
	ns := namespaceFor(def.Namespaces, "rust")
	if ns == "" {
		return rsQueuedNames{}, fmt.Errorf("the Rust queued client needs the definition's namespace")
	}
	k := func(name string) string { return "crate::logging::" + screamingName(name) }
	field := func(st *Struct, name string) (Field, bool) {
		for _, f := range st.Fields {
			if f.Name == name {
				return f, true
			}
		}
		return Field{}, false
	}
	pairs := []string{
		"@NS@", ns,
		// The generated API crate of the definition, as scripts/generate.targets
		// names it in every --rust-import.
		"@CRATE@", strings.ReplaceAll(ns, ".", "_") + "_api",
		"@CONTRACT@", q.Service.WireName,
		"@SERVICE@", q.Service.Name,
		"@WRITE@", rustIdent(q.Method.Name),
		"@RECORD@", q.Record.Name,
		"@CAPACITY@", k("default_async_capacity"),
		"@INITIAL_BACKOFF@", k("default_initial_backoff_ms"),
		"@MAX_BACKOFF@", k("default_max_backoff_ms"),
		"@WRITE_TIMEOUT@", k("default_write_timeout_ms"),
		"@JITTER_PERCENT@", k("writer_backoff_jitter_percent"),
		"@LEVEL_WARN@", k("level_warn"),
		"@GAP_MESSAGE@", k(queuedGapMessage),
		"@MAX_MESSAGE_BYTES@", k("max_message_bytes"),
		"@HISTORY_MAX_RECORDS@", k("history_max_records"),
		"@HISTORY_MAX_WAIT_MS@", k("history_max_wait_ms"),
		"@HISTORY_MAX_BYTES@", k("history_max_bytes"),
		"@TRUNCATED@", strconv.Quote(queuedTruncated),
	}
	for _, name := range queuedRecordFields {
		f, _ := field(q.Record, name)
		pairs = append(pairs, "@"+strings.ToUpper(name)+"@", f.Ident("rust"))
	}
	// log() fills level and attrs from its arguments of those names, in
	// field init shorthand when the field has the same name.
	for _, name := range []string{"level", "attrs"} {
		f, _ := field(q.Record, name)
		init := name
		if f.Ident("rust") != name {
			init = f.Ident("rust") + ": " + name
		}
		pairs = append(pairs, "@"+strings.ToUpper(name)+"_ARG@", init)
	}
	schema, _ := field(q.Record, "schema")
	value, err := strconv.ParseInt(schema.Ann["equals"], 10, 64)
	if err != nil {
		return rsQueuedNames{}, fmt.Errorf("the queued client's record %s needs schema with an integer equals; it has %q", q.Record.Name, schema.Ann["equals"])
	}
	pairs = append(pairs, "@SCHEMA_VALUE@", strconv.FormatInt(value, 10))
	identity, _ := field(q.Record, "identity")
	claim := def.Repeated(identity.Type)
	st := def.Struct(claim)
	if st == nil {
		return rsQueuedNames{}, fmt.Errorf("the queued client's record %s needs identity as a list of claim records; it is %s", q.Record.Name, identity.Type)
	}
	pairs = append(pairs, "@ATTESTATION@", claim)
	for _, name := range rsQueuedAttestation {
		f, ok := field(st, name)
		if !ok {
			return rsQueuedNames{}, fmt.Errorf("the queued client's claim record %s needs a field %s", claim, name)
		}
		pairs = append(pairs, "@CLAIM_"+strings.ToUpper(name)+"@", f.Ident("rust"))
	}
	return rsQueuedNames{replace: strings.NewReplacer(pairs...)}, nil
}

// rsQueuedPlaceholder is a name the templates leave for the definition to fill.
var rsQueuedPlaceholder = regexp.MustCompile(`@[A-Z_]+@`)

// fill writes the template with the definition's names and fails on a
// placeholder it does not know.
func (n rsQueuedNames) fill(template string) (string, error) {
	text := n.replace.Replace(template)
	if left := rsQueuedPlaceholder.FindString(text); left != "" {
		return "", fmt.Errorf("the Rust queued client template names %s, which the definition does not fill", left)
	}
	return text, nil
}

func rsQueuedWriter(def *Definition, q queuedClient) (string, error) {
	names, err := rsQueuedNamesOf(def, q)
	if err != nil {
		return "", err
	}
	return names.fill(rsQueuedWriterTemplate)
}

func rsQueuedCrateRoot(def *Definition, q queuedClient) (string, error) {
	names, err := rsQueuedNamesOf(def, q)
	if err != nil {
		return "", err
	}
	var pairs []string
	for _, h := range rsQueuedHistory {
		var svc *Service
		for i := range def.Services {
			if def.Services[i].Name == h.service {
				svc = &def.Services[i]
			}
		}
		if svc == nil {
			return "", fmt.Errorf("the Rust crate root resolves the service %s, which the definition lacks", h.service)
		}
		var method *Method
		for i := range svc.Methods {
			if svc.Methods[i].Name == h.method {
				method = &svc.Methods[i]
			}
		}
		if method == nil || method.Result.Type != rsQueuedPage {
			return "", fmt.Errorf("the Rust crate root calls %s.%s returning %s, which the definition lacks", h.service, h.method, rsQueuedPage)
		}
		tag := "@" + strings.ToUpper(h.service)
		pairs = append(pairs, tag+"@", h.service, tag+"_CONTRACT@", svc.WireName, tag+"_CALL@", rustIdent(h.method))
	}
	outcome := def.Enum(rsQueuedPageOutcome)
	if outcome == nil {
		return "", fmt.Errorf("the Rust crate root checks pages against the enum %s, which the definition lacks", rsQueuedPageOutcome)
	}
	// A refusal is every outcome other than page and unsupported, which the
	// wrappers check on their own.
	var refusals []string
	have := map[string]bool{}
	for _, m := range outcome.Members {
		have[m.WireName()] = true
		if m.WireName() != "page" && m.WireName() != "unsupported" {
			refusals = append(refusals, strconv.Quote(m.WireName()))
		}
	}
	if !have["page"] || !have["unsupported"] || len(refusals) == 0 {
		return "", fmt.Errorf("the Rust crate root needs %s with page, unsupported and at least one refusal", rsQueuedPageOutcome)
	}
	pairs = append(pairs, "@PAGE@", rsQueuedPage, "@PAGE_OUTCOME@", rsQueuedPageOutcome, "@REFUSALS@", strings.Join(refusals, " | "))
	// The crate root's LoggingMachine is typed resolution's trait over every
	// logging service (RULINGS-2026-11-24-generated-only-2.md, 1).
	sdk, err := sdkNamesFor(adoptDefinitionPath)
	if err != nil {
		return "", err
	}
	rs, err := resolveServices(def, adoptDefinitionPath, sdk)
	if err != nil {
		return "", err
	}
	machine, err := rustResolveTrait(rs, sdk, "logging")
	if err != nil {
		return "", err
	}
	pairs = append(pairs, "@LOGGINGMACHINE@", machine)
	body, err := names.fill(strings.NewReplacer(pairs...).Replace(rsQueuedCrateRootTemplate))
	if err != nil {
		return "", err
	}
	return body, nil
}

// rsQueuedCrateRootTemplate is src/lib.rs. Its history bounds are the ones
// HistoryReader.Read and HistoryObserver.Observe document.
const rsQueuedCrateRootTemplate = `//! The facade logging crate: typed access to @NS@ through shared
//! resolution, the queued writer of @CONTRACT@ and one-line adoption.
//!
//! Rust's standard library has no logger. The crate's logger is the generated
//! ` + "`Started`" + ` handle and ` + "`logger()`" + ` (ruling 2026-11-23 logging adoption, 3). The
//! separate crate ` + "`log-over-abstraction-logging`" + ` carries the ` + "`log`" + ` crate's
//! macros into it (ruling 2026-11-24 rust log bridge).
use abstraction_facade_service::{Binding, Connector, Error, Machine, TransportError};
pub use @CRATE@ as logging;
mod async_writer;
// One-line adoption, generated by scripts/generate.targets (--adopt-only).
#[path = "adopt.rs"]
mod adopt;
#[cfg(feature = "native")]
pub use adopt::start;
pub use adopt::{logger, start_with, Started};
pub use async_writer::{
    instant, AsyncOptions, AsyncWriter, CountsCallback, Counts, Deliver, DeliveryError, FailureCallback, GAP_MESSAGE,
};

/// The sink ` + "`resolve_logging_sink`" + ` returns, owned by an ` + "`AsyncWriter`" + ` and rebound through
/// its machine when the service disappears [LOG-S12].
pub struct ResolvedSink<C: Connector> {
    machine: Machine<C>,
    guarantees: Vec<String>,
    scope: abstraction_facade_service::wire::Scope,
    client: logging::@SERVICE@Client<Binding<C>>,
}

impl<C: Connector> ResolvedSink<C>
where
    TransportError<C>: std::fmt::Debug,
{
    /// Resolves ` + "`@CONTRACT@`" + ` now. An absent service is the
    /// facade's resolution error, and no sink is made [LOG-S11].
    pub fn resolve(machine: Machine<C>, guarantees: Vec<String>, scope: abstraction_facade_service::wire::Scope) -> Result<Self, Error<TransportError<C>>> {
        let client = machine.resolve_logging_sink(guarantees.clone(), scope)?;
        Ok(Self { machine, guarantees, scope, client })
    }
}

impl<C> Deliver for ResolvedSink<C>
where
    C: Connector + Send + 'static,
    C::Transport: Send,
    C::Cancellation: Send,
    TransportError<C>: std::fmt::Debug + 'static,
{
    fn deliver(&mut self, record: &logging::@RECORD@) -> Result<(), DeliveryError> {
        use logging::@SERVICE@;
        self.client.@WRITE@(record.clone()).map_err(delivery_error)
    }

    fn rebind(&mut self) -> Result<(), DeliveryError> {
        match self.machine.resolve_logging_sink(self.guarantees.clone(), self.scope) {
            Ok(client) => {
                self.client = client;
                Ok(())
            }
            Err(Error::Resolution(refused)) => Err(DeliveryError::resolution(refused.failure.status(), refused.to_string())),
            Err(other) => Err(DeliveryError::write_failed(other.to_string())),
        }
    }
}

/// A failed write as the writer counts it. A record that does not encode, or
/// that the native transport refused before sending because it exceeds a frame
/// (status invalid_argument, nothing transferred), can never be delivered
/// [LOG-S12]; any other failure is retried.
fn delivery_error<E: std::fmt::Debug + 'static>(error: logging::CallError<E>) -> DeliveryError {
    let message = format!("{error:?}");
    match &error {
        logging::CallError::Refusal(_) => DeliveryError::undeliverable(message),
        logging::CallError::Transport(transport) if frame_refused(transport) => DeliveryError::undeliverable(message),
        _ => DeliveryError::write_failed(message),
    }
}

/// Whether the native transport refused a frame before sending it because it
/// exceeds what the call can carry. Another connector's errors are retried.
#[cfg(feature = "native")]
fn frame_refused<E: 'static>(error: &E) -> bool {
    (error as &dyn std::any::Any)
        .downcast_ref::<abstraction_facade_native::TransportError>()
        .is_some_and(|native| matches!(native.status, abstraction_ipc::INVALID_ARGUMENT | abstraction_ipc::TOO_LARGE)
            && native.transferred == 0)
}

/// Without the native connector no transport error is known to be a refused frame.
#[cfg(not(feature = "native"))]
fn frame_refused<E: 'static>(_error: &E) -> bool {
    false
}

@LOGGINGMACHINE@
/// Bounded reads of retained history, each page checked against its cursor
/// and bounds.
pub struct History<T: logging::FrameTransport>(logging::@HISTORYREADER@Client<T>);
impl<T: logging::FrameTransport> History<T> {
    pub fn @HISTORYREADER_CALL@(
        &self,
        cursor: String,
        max_records: i64,
        max_bytes: i64,
    ) -> Result<logging::@PAGE@, logging::CallError<T::Error>> {
        use logging::@HISTORYREADER@;
        if !(1..=@HISTORY_MAX_RECORDS@).contains(&max_records) || !(1..=@HISTORY_MAX_BYTES@).contains(&max_bytes) {
            return Err(logging::CallError::Dispatch("invalid history limits"));
        }
        let page = self.0.@HISTORYREADER_CALL@(cursor.clone(), max_records, max_bytes)?;
        validate_history::<T>(&page, &cursor, max_records, max_bytes)?;
        Ok(page)
    }
}

/// Long-poll history observation with the reader's bounds. At an empty current
/// end the service waits up to ` + "`wait_ms`" + ` (0 to [` + "`@HISTORY_MAX_WAIT_MS@`" + `]) for a new record. The
/// binding's waiting budget must cover ` + "`wait_ms`" + `; calls are never retried.
/// Policy refusals arrive as service codes ` + "`forbidden`" + ` and ` + "`policy_unavailable`" + `.
pub struct Observer<T: logging::FrameTransport>(logging::@HISTORYOBSERVER@Client<T>);
impl<T: logging::FrameTransport> Observer<T> {
    pub fn @HISTORYOBSERVER_CALL@(
        &self,
        cursor: &str,
        max_records: i64,
        max_bytes: i64,
        wait_ms: i64,
    ) -> Result<logging::@PAGE@, logging::CallError<T::Error>> {
        use logging::@HISTORYOBSERVER@;
        if !(1..=@HISTORY_MAX_RECORDS@).contains(&max_records)
            || !(1..=@HISTORY_MAX_BYTES@).contains(&max_bytes)
            || !(0..=@HISTORY_MAX_WAIT_MS@).contains(&wait_ms)
        {
            return Err(logging::CallError::Dispatch("invalid observation limits"));
        }
        let page = self.0.@HISTORYOBSERVER_CALL@(cursor.into(), max_records, max_bytes, wait_ms)?;
        validate_observation::<T>(&page, cursor, max_records, max_bytes)?;
        Ok(page)
    }
}

/// Observation keeps the reader's page shape and adds ` + "`unsupported`" + ` for
/// providers without notification.
fn validate_observation<T: logging::FrameTransport>(
    page: &logging::@PAGE@,
    cursor: &str,
    max_records: i64,
    max_bytes: i64,
) -> Result<(), logging::CallError<T::Error>> {
    if page.outcome == "unsupported" {
        if !page.records.is_empty() || page.next != cursor || page.at_end {
            return Err(logging::CallError::Dispatch("invalid history refusal"));
        }
        return Ok(());
    }
    validate_history::<T>(page, cursor, max_records, max_bytes)
}

fn validate_history<T: logging::FrameTransport>(
    page: &logging::@PAGE@,
    cursor: &str,
    max_records: i64,
    max_bytes: i64,
) -> Result<(), logging::CallError<T::Error>> {
    if page.outcome == "page" {
        if page.records.len() > max_records as usize
            || page
                .records
                .iter()
                .map(|r| logging::encode(r).len())
                .sum::<usize>()
                > max_bytes as usize
            || page.next.is_empty()
            || (!page.records.is_empty() && page.next == cursor)
            || (page.records.is_empty() && !page.at_end)
        {
            return Err(logging::CallError::Dispatch("invalid history page"));
        }
    } else if !matches!(
        page.outcome.as_str(),
        @REFUSALS@
    ) || !page.records.is_empty()
        || page.next != cursor
        || page.at_end
    {
        return Err(logging::CallError::Dispatch("invalid history refusal"));
    }
    Ok(())
}

#[cfg(test)]
mod tests;
`

// rsQueuedWriterTemplate is src/async_writer.rs. Every bound, backoff,
// timeout, the jitter, the gap message and the gap record's level are the
// definition's constants; HUNDRED scales the jitter percent and is the
// century of the civil calendar.
const rsQueuedWriterTemplate = `//! A bounded asynchronous writer over a resolved logging sink [LOG-S12, LOG-S13],
//! the queued client of ` + "`@CONTRACT@`" + `.
//!
//! ` + "`write`" + ` queues a record and returns at once. One delivery thread hands the
//! queued records to the sink in order, through a writer thread that owns the
//! sink so a hung delivery can be abandoned after its write timeout. The queue
//! holds ` + "`capacity`" + ` records, counting the record being delivered, and a full
//! queue drops the newest record and counts it. A failed delivery keeps its
//! record at the head, rebinds at once, then retries after the initial
//! backoff, doubling up to the maximum backoff with
//! [` + "`@JITTER_PERCENT@`" + `] percent jitter,
//! rebinding before each retry. A recovery first delivers one WARN gap record
//! naming the records dropped since the last delivery. The first time the
//! queue is empty after a recovery, another gap record names the records
//! dropped after the first was built. Records go to no other sink. The
//! defaults are the definition's constants: [` + "`@CAPACITY@`" + `],
//! [` + "`@INITIAL_BACKOFF@`" + `],
//! [` + "`@MAX_BACKOFF@`" + `] and
//! [` + "`@WRITE_TIMEOUT@`" + `].
//!
//! ` + "`on_failure`" + `, ` + "`on_recovery`" + ` and ` + "`on_overflow`" + ` run once per transition on the
//! thread that observed it. With none of them set, each transition is one line
//! on standard error.
use crate::logging::{@ATTESTATION@, @RECORD@};
use std::collections::{BTreeMap, VecDeque};
use std::sync::mpsc::{channel, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Condvar, Mutex, MutexGuard};
use std::thread::JoinHandle;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

/// The message of the WARN record a recovery delivers.
pub const GAP_MESSAGE: &str = @GAP_MESSAGE@;
/// The class of a delivery error no retry repairs.
const UNDELIVERABLE: &str = "undeliverable";
/// One hundred: the scale of a percent and the years of a century.
const HUNDRED: i64 = 10 * 10;
/// The backoff jitter as a fraction of the delay.
const BACKOFF_JITTER: f64 = @JITTER_PERCENT@ as f64 / HUNDRED as f64;

/// A failed delivery or rebind. ` + "`class`" + ` is the resolution status when a rebind
/// failed, ` + "`timeout`" + ` for a delivery that exceeded its write timeout,
/// ` + "`undeliverable`" + ` for a record no retry can deliver, and
/// ` + "`write_failed`" + ` otherwise.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DeliveryError {
    pub class: String,
    pub message: String,
}

impl DeliveryError {
    pub fn write_failed(message: impl Into<String>) -> Self {
        Self {
            class: "write_failed".into(),
            message: message.into(),
        }
    }
    pub fn timeout(message: impl Into<String>) -> Self {
        Self {
            class: "timeout".into(),
            message: message.into(),
        }
    }
    /// A record that does not encode, or that the transport refused before
    /// sending because it exceeds a frame. The writer counts it failed and
    /// delivers the next record at once [LOG-S12].
    pub fn undeliverable(message: impl Into<String>) -> Self {
        Self {
            class: UNDELIVERABLE.into(),
            message: message.into(),
        }
    }
    /// The facade's resolution error, named by its status word.
    pub fn resolution(status: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            class: status.into(),
            message: message.into(),
        }
    }
}

impl std::fmt::Display for DeliveryError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for DeliveryError {}

/// A sink the writer thread owns.
pub trait Deliver: Send + 'static {
    fn deliver(&mut self, record: &@RECORD@) -> Result<(), DeliveryError>;
    /// Resolves the service again. The default keeps the same sink.
    fn rebind(&mut self) -> Result<(), DeliveryError> {
        Ok(())
    }
}

/// A snapshot. Every record handed to ` + "`write`" + ` is exactly one of accepted or
/// dropped; every accepted record ends as exactly one of written, failed or
/// abandoned, or is still queued.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Counts {
    pub accepted: u64,
    pub dropped: u64,
    pub written: u64,
    pub failed: u64,
    pub abandoned: u64,
    pub queued: usize,
    pub failing: bool,
    pub last_error: String,
}

pub type FailureCallback = Box<dyn Fn(&DeliveryError, &Counts) + Send + Sync>;
pub type CountsCallback = Box<dyn Fn(&Counts) + Send + Sync>;

pub struct AsyncOptions {
    pub capacity: usize,
    /// ` + "`None`" + ` leaves deliveries unbounded.
    pub write_timeout: Option<Duration>,
    pub initial_backoff: Duration,
    pub max_backoff: Duration,
    /// Names the hop 0 claim of the gap record and of ` + "`log`" + `.
    pub program: String,
    pub on_failure: Option<FailureCallback>,
    pub on_recovery: Option<CountsCallback>,
    pub on_overflow: Option<CountsCallback>,
}

impl Default for AsyncOptions {
    fn default() -> Self {
        Self {
            capacity: @CAPACITY@ as usize,
            write_timeout: Some(Duration::from_millis(@WRITE_TIMEOUT@ as u64)),
            initial_backoff: Duration::from_millis(@INITIAL_BACKOFF@ as u64),
            max_backoff: Duration::from_millis(@MAX_BACKOFF@ as u64),
            program: String::new(),
            on_failure: None,
            on_recovery: None,
            on_overflow: None,
        }
    }
}

enum Request {
    Deliver(@RECORD@),
    Rebind,
}

enum Reply {
    Done(Result<(), DeliveryError>),
    Stopped,
}

#[derive(Default)]
struct State {
    queue: VecDeque<@RECORD@>,
    counts: Counts,
    closed: bool,
    stop: bool,
    finished: bool,
    overflowing: bool,
    /// Dropped records no delivered gap record reported.
    lost: u64,
    /// The dropped count the latest gap record carries.
    reported: u64,
    /// A recovery happened and the queue has not been empty since.
    draining: bool,
    /// The current failure began, or the previous gap record's until while draining.
    since: Option<SystemTime>,
    /// The until of the latest gap record built.
    until: Option<SystemTime>,
}

struct Shared {
    state: Mutex<State>,
    changed: Condvar,
    options: AsyncOptions,
}

impl Shared {
    fn lock(&self) -> MutexGuard<'_, State> {
        self.state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }
}

fn snapshot(state: &State) -> Counts {
    Counts {
        queued: state.queue.len(),
        ..state.counts.clone()
    }
}

/// The bounded asynchronous writer.
pub struct AsyncWriter {
    shared: Arc<Shared>,
    wake: Sender<Reply>,
    delivery: Option<JoinHandle<()>>,
}

impl AsyncWriter {
    pub fn new<D: Deliver>(sink: D, options: AsyncOptions) -> Self {
        Self::reporting(sink, options, Arc::new(|line: &str| eprintln!("{line}")))
    }

    /// ` + "`new`" + ` with the default reporter's lines sent to ` + "`report`" + `.
    fn reporting<D: Deliver>(
        sink: D,
        mut options: AsyncOptions,
        report: Arc<dyn Fn(&str) + Send + Sync>,
    ) -> Self {
        if options.capacity == 0 {
            options.capacity = @CAPACITY@ as usize;
        }
        if options.on_failure.is_none()
            && options.on_recovery.is_none()
            && options.on_overflow.is_none()
        {
            let (failure, overflow, recovery) = (Arc::clone(&report), Arc::clone(&report), report);
            options.on_failure = Some(Box::new(move |error, c| {
                failure(&format!(
                    "@NS@: service unreachable ({}); {} queued, {} dropped",
                    error.class, c.queued, c.dropped
                ))
            }));
            options.on_overflow = Some(Box::new(move |c| {
                overflow(&format!(
                    "@NS@: queue full, dropping newest records; {} queued, {} dropped",
                    c.queued, c.dropped
                ))
            }));
            options.on_recovery = Some(Box::new(move |c| {
                recovery(&format!(
                    "@NS@: delivering again; {} dropped",
                    c.dropped
                ))
            }));
        }
        let shared = Arc::new(Shared {
            state: Mutex::new(State::default()),
            changed: Condvar::new(),
            options,
        });
        let (requests, incoming) = channel::<Request>();
        let (replies, answers) = channel::<Reply>();
        let wake = replies.clone();
        std::thread::Builder::new()
            .name("@NS@ writer".into())
            .spawn(move || writer(sink, incoming, replies))
            .expect("spawn the logging writer thread");
        let delivery_shared = Arc::clone(&shared);
        let delivery = std::thread::Builder::new()
            .name("@NS@ delivery".into())
            .spawn(move || {
                Delivery {
                    shared: delivery_shared,
                    requests,
                    answers,
                    pending: 0,
                }
                .run()
            })
            .expect("spawn the logging delivery thread");
        Self {
            shared,
            wake,
            delivery: Some(delivery),
        }
    }

    /// Queues the record. Returns false when it was dropped or the writer is
    /// closed. A message longer than [` + "`@MAX_MESSAGE_BYTES@`" + `] bytes is cut
    /// on a character boundary and the record marked ` + "`logging.truncated`" + ` [LOG-R8, LOG-K6].
    pub fn write(&self, mut record: @RECORD@) -> bool {
        cut_message(&mut record);
        let mut state = self.shared.lock();
        if state.closed {
            return false;
        }
        if state.queue.len() < self.shared.options.capacity {
            state.queue.push_back(record);
            state.counts.accepted += 1;
            self.shared.changed.notify_all();
            return true;
        }
        state.counts.dropped += 1;
        state.lost += 1;
        if state.overflowing {
            return false;
        }
        state.overflowing = true;
        let counts = snapshot(&state);
        drop(state);
        if let Some(callback) = &self.shared.options.on_overflow {
            callback(&counts);
        }
        false
    }

    /// Builds a record with the writer's hop 0 claim and queues it.
    pub fn log(&self, level: i64, message: &str, attrs: BTreeMap<String, String>) -> bool {
        self.write(@RECORD@ {
            @SCHEMA@: @SCHEMA_VALUE@,
            @TIME@: instant(SystemTime::now()),
            @LEVEL_ARG@,
            @MSG@: message.into(),
            @IDENTITY@: vec![claim(&self.shared.options.program)],
            @ATTRS_ARG@,
            ..Default::default()
        })
    }

    pub fn counts(&self) -> Counts {
        snapshot(&self.shared.lock())
    }

    /// Stops accepting records and delivers the queue until ` + "`timeout`" + `. At the
    /// timeout the record being delivered is counted failed and the records
    /// behind it abandoned. Without a write timeout, a delivery in progress keeps
    /// running and the counts settle when it returns.
    pub fn close(&mut self, timeout: Duration) -> Counts {
        let deadline = Instant::now() + timeout;
        let mut state = self.shared.lock();
        state.closed = true;
        self.shared.changed.notify_all();
        while !state.finished {
            let now = Instant::now();
            if now >= deadline {
                break;
            }
            state = self
                .shared
                .changed
                .wait_timeout(state, deadline - now)
                .unwrap_or_else(|poisoned| poisoned.into_inner())
                .0;
        }
        if !state.finished {
            state.stop = true;
            self.shared.changed.notify_all();
            drop(state);
            let _ = self.wake.send(Reply::Stopped);
            if self.shared.options.write_timeout.is_none() {
                return self.counts();
            }
            state = self.shared.lock();
            while !state.finished {
                state = self
                    .shared
                    .changed
                    .wait(state)
                    .unwrap_or_else(|poisoned| poisoned.into_inner());
            }
        }
        let counts = snapshot(&state);
        drop(state);
        if let Some(delivery) = self.delivery.take() {
            let _ = delivery.join();
        }
        counts
    }
}

impl Drop for AsyncWriter {
    fn drop(&mut self) {
        let timeout = self.shared.options.write_timeout.unwrap_or_default();
        self.close(timeout);
        if let Some(delivery) = self.delivery.take() {
            let _ = delivery.join();
        }
    }
}

fn writer<D: Deliver>(mut sink: D, incoming: Receiver<Request>, replies: Sender<Reply>) {
    for request in incoming {
        let result = match request {
            Request::Deliver(record) => sink.deliver(&record),
            Request::Rebind => sink.rebind(),
        };
        if replies.send(Reply::Done(result)).is_err() {
            return;
        }
    }
}

struct Delivery {
    shared: Arc<Shared>,
    requests: Sender<Request>,
    answers: Receiver<Reply>,
    /// Requests whose reply timed out and has not arrived.
    pending: usize,
}

impl Delivery {
    fn run(mut self) {
        loop {
            if let Err(error) = self.report_drained() {
                if self.stopped() || !self.retry(error) {
                    let mut state = self.shared.lock();
                    state.counts.abandoned += state.queue.len() as u64;
                    state.queue.clear();
                    return self.finish(state);
                }
                continue;
            }
            let record = {
                let mut state = self.shared.lock();
                loop {
                    if state.stop {
                        state.counts.abandoned += state.queue.len() as u64;
                        state.queue.clear();
                        return self.finish(state);
                    }
                    if let Some(record) = state.queue.front() {
                        break record.clone();
                    }
                    if state.closed {
                        return self.finish(state);
                    }
                    state = self
                        .shared
                        .changed
                        .wait(state)
                        .unwrap_or_else(|poisoned| poisoned.into_inner());
                }
            };
            match self.ask(Request::Deliver(record)) {
                Ok(()) => {
                    let mut state = self.shared.lock();
                    Self::pop(&mut state);
                    state.counts.written += 1;
                    if !state.draining {
                        state.lost = 0;
                    }
                    self.shared.changed.notify_all();
                }
                Err(error) if error.class == UNDELIVERABLE => {
                    // No retry delivers this record: counted failed, it leaves
                    // the queue and the next record goes at once [LOG-S12].
                    let mut state = self.shared.lock();
                    Self::pop(&mut state);
                    state.counts.failed += 1;
                    state.counts.last_error = error.message;
                    self.shared.changed.notify_all();
                }
                Err(error) => {
                    if self.stopped() || !self.retry(error) {
                        let mut state = self.shared.lock();
                        if !state.queue.is_empty() {
                            Self::pop(&mut state);
                            state.counts.failed += 1;
                        }
                        state.counts.abandoned += state.queue.len() as u64;
                        state.queue.clear();
                        return self.finish(state);
                    }
                }
            }
        }
    }

    /// The first time the queue is empty after a recovery, delivers a gap record
    /// for the records dropped after the recovery's gap record was built
    /// [LOG-S13]. Returns that delivery's error.
    fn report_drained(&mut self) -> Result<(), DeliveryError> {
        {
            let mut state = self.shared.lock();
            if !state.draining || !state.queue.is_empty() {
                return Ok(());
            }
            if state.lost == 0 {
                state.draining = false;
                return Ok(());
            }
        }
        let gap = self.gap_record();
        self.ask(Request::Deliver(gap))?;
        let mut state = self.shared.lock();
        state.lost -= state.reported;
        state.since = state.until;
        Ok(())
    }

    fn finish(&self, mut state: MutexGuard<'_, State>) {
        state.finished = true;
        self.shared.changed.notify_all();
    }

    fn stopped(&self) -> bool {
        self.shared.lock().stop
    }

    fn pop(state: &mut State) {
        state.queue.pop_front();
        if state.queue.is_empty() {
            state.overflowing = false;
        }
    }

    /// Sends one request to the writer thread and waits for its reply within the
    /// write timeout, after the replies of earlier timed-out requests.
    fn ask(&mut self, request: Request) -> Result<(), DeliveryError> {
        let timeout = self.shared.options.write_timeout;
        while self.pending > 0 {
            match self.receive(timeout) {
                Some(Reply::Done(_)) => self.pending -= 1,
                Some(Reply::Stopped) => return Err(DeliveryError::write_failed("@NS@: writer closed")),
                None => {
                    return Err(DeliveryError::timeout(
                        "@NS@: delivery exceeded its write timeout: an earlier delivery has not returned",
                    ))
                }
            }
        }
        if self.requests.send(request).is_err() {
            return Err(DeliveryError::write_failed(
                "@NS@: writer thread ended",
            ));
        }
        match self.receive(timeout) {
            Some(Reply::Done(result)) => result,
            Some(Reply::Stopped) => {
                self.pending += 1;
                Err(DeliveryError::write_failed(
                    "@NS@: writer closed",
                ))
            }
            None => {
                self.pending += 1;
                Err(DeliveryError::timeout(format!(
                    "@NS@: delivery exceeded its write timeout ({} ms)",
                    timeout.unwrap_or_default().as_millis()
                )))
            }
        }
    }

    fn receive(&self, timeout: Option<Duration>) -> Option<Reply> {
        match timeout {
            None => self.answers.recv().ok(),
            Some(timeout) => match self.answers.recv_timeout(timeout) {
                Ok(reply) => Some(reply),
                Err(RecvTimeoutError::Timeout) => None,
                Err(RecvTimeoutError::Disconnected) => Some(Reply::Stopped),
            },
        }
    }

    fn retry(&mut self, delivery_error: DeliveryError) -> bool {
        {
            let mut state = self.shared.lock();
            state.counts.failing = true;
            state.counts.last_error = delivery_error.message.clone();
            if !state.draining {
                state.since = Some(SystemTime::now());
            }
            self.shared.changed.notify_all();
        }
        let cause = self.ask(Request::Rebind).err().unwrap_or(delivery_error);
        let counts = {
            let mut state = self.shared.lock();
            state.counts.last_error = cause.message.clone();
            snapshot(&state)
        };
        if let Some(callback) = &self.shared.options.on_failure {
            callback(&cause, &counts);
        }
        let mut delay = self.shared.options.initial_backoff;
        loop {
            {
                let state = self.shared.lock();
                // The delay spread evenly over one jitter fraction either side.
                let pause = delay.mul_f64(1f64 - BACKOFF_JITTER + 2f64 * BACKOFF_JITTER * jitter());
                let (state, _) = self
                    .shared
                    .changed
                    .wait_timeout_while(state, pause, |s| !s.stop)
                    .unwrap_or_else(|poisoned| poisoned.into_inner());
                if state.stop {
                    return false;
                }
            }
            delay = (delay * 2).min(self.shared.options.max_backoff);
            let result = self.ask(Request::Rebind).and_then(|()| {
                let gap = self.gap_record();
                self.ask(Request::Deliver(gap))
            });
            if self.stopped() {
                return false;
            }
            match result {
                Err(error) => self.shared.lock().counts.last_error = error.message,
                Ok(()) => {
                    let counts = {
                        let mut state = self.shared.lock();
                        state.counts.failing = false;
                        state.lost -= state.reported;
                        state.since = state.until;
                        state.draining = true;
                        snapshot(&state)
                    };
                    if let Some(callback) = &self.shared.options.on_recovery {
                        callback(&counts);
                    }
                    return true;
                }
            }
        }
    }

    fn gap_record(&self) -> @RECORD@ {
        let (since, lost, until) = {
            let mut state = self.shared.lock();
            let until = SystemTime::now();
            state.reported = state.lost;
            state.until = Some(until);
            (state.since.unwrap_or(until), state.lost, until)
        };
        @RECORD@ {
            @SCHEMA@: @SCHEMA_VALUE@,
            @TIME@: instant(until),
            @LEVEL@: @LEVEL_WARN@,
            @MSG@: GAP_MESSAGE.into(),
            @IDENTITY@: vec![claim(&self.shared.options.program)],
            @ATTRS@: BTreeMap::from([
                ("dropped".to_string(), lost.to_string()),
                ("since".to_string(), instant(since)),
                ("until".to_string(), instant(until)),
            ]),
            ..Default::default()
        }
    }
}

/// A number in [0, 1) that varies between calls, without a random-number crate.
fn jitter() -> f64 {
    use std::hash::{BuildHasher, Hasher};
    let mut hasher = std::collections::hash_map::RandomState::new().build_hasher();
    hasher.write_u128(
        SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos(),
    );
    (hasher.finish() >> 11) as f64 / (1u64 << 53) as f64
}

/// Cuts the message to [` + "`@MAX_MESSAGE_BYTES@`" + `] bytes on a character boundary,
/// keeping its head, and marks the record ` + "`logging.truncated`" + `.
fn cut_message(record: &mut @RECORD@) {
    let mut limit = @MAX_MESSAGE_BYTES@ as usize;
    if record.@MSG@.len() <= limit {
        return;
    }
    while !record.@MSG@.is_char_boundary(limit) {
        limit -= 1;
    }
    record.@MSG@.truncate(limit);
    record.@ATTRS@.insert(@TRUNCATED@.to_string(), "true".to_string());
}

fn claim(program: &str) -> @ATTESTATION@ {
    @ATTESTATION@ {
        @CLAIM_BY@: "self".into(),
        @CLAIM_PROGRAM@: program.into(),
        @CLAIM_UID@: -1,
        @CLAIM_GID@: -1,
        @CLAIM_PID@: -1,
        ..Default::default()
    }
}

/// A fixed-width UTC instant with microseconds [LOG-R7]. The instant is
/// UNIX_EPOCH or later, so its year has four digits.
pub fn instant(at: SystemTime) -> String {
    let since = at.duration_since(UNIX_EPOCH).unwrap_or_default();
    let seconds = since.as_secs() as i64;
    let (days, rest) = (seconds.div_euclid(86_400), seconds.rem_euclid(86_400));
    // Howard Hinnant's civil_from_days. An era is 400 years of 146_097 days, with
    // a leap day every fourth year except in a century year that does not
    // begin an era.
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + (yoe >> 2) - yoe / HUNDRED);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    format!(
        "{year}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{:06}Z",
        rest / 3600,
        rest % 3600 / 60,
        rest % 60,
        since.subsec_micros()
    )
}

#[cfg(test)]
mod tests;
`
