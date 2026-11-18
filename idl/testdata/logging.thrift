namespace * abstraction.logging

// Service-client record schema. The legacy storage codec is not replaced.
// The framed service accepts generated envelopes; legacy raw-record listeners
// remain a separate explicitly selected adapter.
// Byte spelling and reader
// permissiveness are not promised identical to Go encoding/json.
// LOG-R1/R3/R5/R7 define framing, levels, attributes and timestamps.
// LOG-R2: callers supply schema=1; all generated codecs enforce it.
// Equality is a constraint, not a default. No persistence acknowledgement exists.
encoding json {
  escape = "minimal"
  indent = "2"
  map_keys = "utf8-bytes"
  numbers = "integer-decimal"
  opaque = "verbatim"
  terminator = "newline"
  duplicate_keys = "last"
  depth_limit = "64"
}
refusal {
  1: malformed (stage = "grammar")
  2: bad_string (stage = "grammar")
  3: number_spelling (stage = "grammar")
  4: wrong_type (stage = "grammar")
  5: bad_timestamp (stage = "grammar")
  6: depth_exceeded (stage = "grammar")
  7: duplicate_field (stage = "structure")
  8: unknown_field (stage = "structure")
  9: missing_field (stage = "structure")
 10: bad_schema (stage = "structure")
 11: bad_enum (stage = "structure")
 // A binary field's base64 is malformed (package@1 PackageChunk.data).
 // Refusal ids are precedence ranks (DEF-R1); the new word interleaves
 // where idl/LANGUAGE.md's table places it.
 12: bad_binary (stage = "structure")
 13: bad_value (stage = "structure")
 14: trailing_bytes (stage = "document")
}
// Same built-in grammar as job.thrift, not a logging-specific instant.
typedef string timestamp (write = "rfc3339-micros", read = "rfc3339-wide")
const i32 default_async_capacity = 1024
const i32 default_initial_backoff_ms = 100
const i32 default_max_backoff_ms = 5000
const i32 default_write_timeout_ms = 5000
// How long closing waits for the queue when the caller gives no deadline (LOG-S12).
const i32 default_close_timeout_ms = 5000
// The longest message a record carries, in UTF-8 bytes (LOG-R8, C1 as amended below).
const i32 max_message_bytes = 16384
// How often a writer on its native fallback looks for the service again (LOG-S15).
const i32 native_recheck_interval_ms = 30000
// The bounds of one history page and of one wait (reader@1, observer@1,
// reader@2, observer@2, source-reader@1, view@1).
const i64 history_max_records = 256
const i64 history_max_bytes = 65536
// The bound of one reader@2 ReadMemory page.
const i64 history_memory_max_bytes = 1048576
const i64 history_max_wait_ms = 30000
const i32 writer_backoff_jitter_percent = 20
const string writer_gap_message = "records dropped while the sink was unreachable"
// LOG-R3's landmarks, which the generated adoption maps levels through.
const i64 level_debug = -4
const i64 level_info = 0
const i64 level_warn = 4
const i64 level_error = 8
// ERROR+4 (LOG-R4): the level of a crash record (LOG-S18).
const i64 crash_level = 12
// A crash hook drains queued records, then waits for Report, each this long
// at most (LOG-S18).
const i32 crash_flush_timeout_ms = 2000
const i32 crash_report_timeout_ms = 2000
// Preserve the existing ordered logging provenance chain. These are claims;
// decoding them confers no trust or additional identity proof.
struct Attestation {
  1: required string by
  2: required bool verified
  3: required i64 hop
  4: optional string program (omit = "zero")
  5: optional string host (omit = "zero")
  6: optional string user (omit = "zero")
  7: optional string exe (omit = "zero", local = "path")
  8: required i64 uid
  9: required i64 gid
 10: required i64 pid (local = "pid")
 11: optional string key (omit = "zero")
 12: optional string mac (omit = "zero")
} (unknown_fields = "grant", doc = "One hop of the provenance chain. program is the name a party gives itself and appears on the writer's self claim. exe is the executable path the attesting mechanism resolved for the party it established; a receiving service's stamp sets exe and leaves program empty. user is the account name or Windows SID; uid and gid are -1 where unestablished.")
struct Record {
  1: required i64 schema (equals = "1", equals_refusal = "bad_schema")
  2: required timestamp time
  3: required i64 level
  4: required string msg
  5: optional list<Attestation> identity (omit = "zero")
  6: optional string job (omit = "zero")
  7: optional map<string,string> attrs (omit = "zero")
} (document = "true", unknown_fields = "grant", doc="[Record](https://openabstractions.github.io/reference.html#concept-log.record)")
// The generated service protocol carries version, service, method and typed
// arguments. It is distinct from the legacy raw-record stream. Success means
// local submission, not receiver acceptance or durable storage.
service Sink {
  oneway void Write(1: Record record) (client = "queued", doc="Submit a log record. Completion confirms local transport submission only.")
} (wire_name = "abstraction.logging/sink@1", adopt = "true", doc="[Sink](https://openabstractions.github.io/reference.html#concept-log.sink). A sink for structured log records across a service boundary.")

// Crash capture (designs/0.9.0/logging.md 3.6, LOG-S18). A process reports
// its own crash as the language raised it. The service builds the record:
// level, message, bounds, time, identity and the context before it.
enum CrashKind { 1: panic 2: exception 3: fatal } (unknown = "grant", reader = "display")
struct Crash {
  1: required CrashKind kind
  2: required string stack (length = "0..262144")
  3: optional string value (length = "0..16384", omit = "zero")
  4: optional string thread (length = "0..256", omit = "zero")
  5: optional string program (length = "0..256", omit = "zero")
  6: optional timestamp time (omit = "zero")
} (unknown_fields = "grant", doc = "One crash as the crashing process's language reported it. kind is panic, exception or fatal, an open vocabulary. stack is the language's own stack text, value the panic value or the exception's type and message, thread the crashing thread's name, and program the name the process gives itself, a claim. The hook cuts each text to its bound on a character boundary. time is when the crash happened, as the reporting process knows it; absent means at the report.")
// recorded: the service wrote the record. unavailable: the service could not
// attribute it to the proven caller or could not keep it. forbidden and
// invalid are reserved for a policy that gates reports (inventory R1).
enum CrashOutcome { 1: recorded 2: unavailable 3: forbidden 4: invalid } (unknown = "grant", reader = "display")
service CrashReporter {
  CrashOutcome Report(1: Crash crash) (crash_hook = "true", idempotent = "false", remote = "local", doc = "Report the caller's own crash. The reply confirms the service received it; the crashing process then ends as its language would. The service stamps the time and the caller's proven identity, writes one record at ERROR+4 with the crash attributes and persists the caller's records from before it (LOG-S16, LOG-S18). A repeated report writes a second record.")
} (wire_name = "abstraction.logging/crash@1", doc = "Crash reports a process sends about itself.")


enum PageOutcome {
  1: page
  2: gap
  3: unavailable
  4: invalid_request
  5: record_too_large
  6: corrupt
  7: unsupported
} (unknown = "refuse")
struct Page {
  1: required PageOutcome outcome
  2: required list<Record> records
  3: required string next
  4: required bool at_end
} (unknown_fields = "refuse", doc="A bounded page in provider append order. next is an opaque continuation bound to this history instance. at_end means the observed end during this call; later records may appear. Refusals contain no records and never advance a supplied cursor. gap requires an explicit restart with empty cursor; it never silently restarts a stream.")
// Codes HistoryReader and HistoryObserver handlers send on the reply error
// channel when history access is not authorized, beside the dispatcher's own.
const list<string> history_error_codes = ["caller_unavailable", "identity_required", "wrong_user", "policy_unavailable", "forbidden"]
// Words a caller sends as the cursor of HistoryReader.Read or
// HistoryObserver.Observe in place of a continuation. "end" begins at the
// current end of retained history. A provider never issues a word as next.
const list<string> history_cursor_words = ["end"]

enum HistoryUsageOutcome { 1: available 2: unavailable 3: corrupt 4: forbidden 5: invalid }(unknown="refuse",reader="act")
struct HistoryUsage {
 1: required i64 retained_bytes(range="0..9223372036854775807")
 2: optional timestamp oldest(omit="absent")
 3: optional i64 max_use(omit="absent",range="0..9223372036854775807")
 4: optional i64 max_retention_ms(omit="absent",range="0..9223372036854775807")
}(unknown_fields="refuse",doc="A snapshot of retained history bytes and effective provider budgets. max_use is bytes; max_retention_ms is milliseconds. An absent limit is known unlimited; a present value of zero is zero. Unknown budgets make Usage unavailable. Absent oldest means empty history. oldest follows append order, not timestamp sorting.")
struct HistoryUsageResult {
 1: required HistoryUsageOutcome outcome
 2: optional HistoryUsage usage(omit="absent")
}(unknown_fields="grant",doc="usage is present exactly for available; unavailable and corrupt expose no usage snapshot.")
service HistoryReader {
  HistoryUsageResult Usage()(readonly="true",result_present="usage",result_when="outcome",result_is="available",doc="Read the retained provider's current physical byte count and effective active budgets under the same native authorization as Read. An absent budget means known unlimited; a present limit of zero is zero. A provider that cannot establish its active budget returns unavailable. oldest is the first retained record's time in append/Read order, absent on empty history. No cleanup authority or file location is exposed. An earlier reader@1 returns unknown_method.")
  Page Read(1: string cursor, 2: i64 max_records, 3: i64 max_bytes) (readonly="true",doc="Read retained records through the service. Empty cursor starts at earliest retained history. Cursor end (history_cursor_words) starts at the current end: the page holds no records, at_end is true and next continues from that end. Limits are 1..256 records and 1..65536 encoded-record bytes; a first record that exceeds the byte limit gives record_too_large. A provider without history gives unavailable. Cursors may expire on restart or retention changes, reported as gap. Snapshot reads may be repeated at end; this method promises no subscription or persistence acknowledgement. The receiving service authorizes history access from native caller evidence.")
} (wire_name = "abstraction.logging/reader@1", error_codes = "history_error_codes", doc="Authorized bounded access to retained logging history. Applications receive records and opaque cursors; history location and retention belong to the provider.")

service HistoryObserver {
  Page Observe(1: string cursor, 2: i64 max_records, 3: i64 max_bytes, 4: i64 wait_ms) (readonly="true",doc="Read with the same bounds and cursor semantics as HistoryReader. Cursor end fixes the current end when the call begins and returns only records appended after it. At an empty current end, wait up to wait_ms (0..30000) for a provider notification, then reread once; expiry may return an empty current-end page. Cancellation stops waiting and does not undo logging. Providers without observation return unsupported. Bounded waiter capacity exhaustion returns unavailable. Authorization is rechecked before records return. This is long-poll observation; external file writers have no notification promise.")
} (wire_name = "abstraction.logging/observer@1", error_codes = "history_error_codes", doc="Authorized bounded long-poll history observation with provider-owned notifications.")

// New history services carry business refusals in their typed result.
// The published Page and PageOutcome retain the reader@1/observer@1 shape.
enum HistoryPageOutcome {
  1: page
  2: gap
  3: unavailable
  4: invalid
  5: record_too_large
  6: corrupt
  7: unsupported
  8: forbidden
  9: not_permitted
 10: os_authorization_required
 11: os_authorization_pending
} (unknown="refuse", reader="act")
const list<string> history_identity_error_codes = ["caller_unavailable", "identity_required", "wrong_user"]

enum ApplicationLogSelection { 1: one_app, 2: all_apps } (unknown="refuse", reader="act")
struct ApplicationLogTarget {
  1: required ApplicationLogSelection selection
  2: optional string program (omit="absent")
} (unknown_fields="refuse",doc="One requires an Identity program; all omits program. Account is established by the receiving service. All includes current and future attributed OA emitters in that account, subject to blocks. Native sources and unattributed legacy rows are excluded.")
struct ApplicationLogResource {
  1: required string program
  2: optional string captured_file_key (omit="absent")
} (unknown_fields="refuse",doc="The application-log@1 owning target document. Trusted preparation normalizes the program and captures its key; callers cannot supply a key to a logging read. Historical enforcers use their captured evidence without reopening a stored image.")
struct ApplicationLogPage {
  1: required HistoryPageOutcome outcome
  2: required list<Record> records
  3: required string next
  4: required bool at_end
} (unknown_fields="refuse",doc="Bounded attributed history. Empty advancing non-end pages report finite scan progress. Refusals preserve the supplied cursor and contain no records. Cursors bind caller, selection, captured target, history instance and position; gap requires explicit restart.")
// ReadComplete shares Read's outcome numbers and adds its own refusal.
enum CompleteLogOutcome {
  1: page
  2: gap
  3: unavailable
  4: invalid
  5: record_too_large
  6: corrupt
  7: unsupported
  8: forbidden
  9: not_permitted
 10: os_authorization_required
 11: os_authorization_pending
 12: incomplete
} (unknown="refuse", reader="act")
struct CompleteLogPage {
  1: required CompleteLogOutcome outcome
  2: required list<Record> records(length="0..256")
  3: required string next(length="0..131072")
  4: required bool at_end
} (unknown_fields="grant",doc="A bounded one-program page. An incomplete result means a captured identity's verdict would withhold a selected record in the scanned range. Refusals preserve the supplied cursor, return no records and set at_end false.")
struct ApplicationMemoryPage {
  1: required HistoryPageOutcome outcome
  2: required list<Record> records(length="0..256")
  3: required string next(length="0..131072")
  4: required bool at_end
  5: required bool missed
} (unknown_fields="refuse",doc="A bounded page of the runtime's memory rings (ruling A3, 2026-11-22). Records come oldest first in the order the runtime admitted them. missed is true when records of an application the caller may read left memory after the supplied cursor and before they could be read; the page continues from the oldest record still held. Empty advancing non-end pages report finite scan progress. Refusals preserve the supplied cursor, contain no records and set at_end and missed false. Cursors bind caller, selection, captured target, memory instance and position; a runtime restart returns gap, which requires explicit restart. This page stays closed within reader@2; trace queries return their own struct.")
service ApplicationHistoryReader {
  ApplicationLogPage Read(1:ApplicationLogTarget target,2:string cursor,3:i64 max_records,4:i64 max_bytes)(readonly="true",doc="Read one or all emitting programs. Bounds are 1..256 returned records and 1..65536 encoded Record bytes; scan work is independently bounded. Empty cursor starts earliest retained history; end fixes the current physical end. One consistent Rights snapshot governs selection and concrete outgoing emitters. No fallback to account-wide reader@1 is permitted.")
  CompleteLogPage ReadComplete(1:ApplicationLogTarget target,2:string cursor(length="0..131072"),3:i64 max_records,4:i64 max_bytes)(readonly="true",remote="local",doc="Read a single emitting program under Read's rights and bounds. Empty cursor starts the earliest retained history; end fixes the current physical end. Continue only with this method's cursor. Any withheld record of the selected program in the scanned range gives incomplete. An earlier reader@2 answers unknown_method.")
  ApplicationLogPage ReadAboutCaller(1:timestamp since,2:string cursor(length="0..131072"),3:i64 max_records,4:i64 max_bytes)(readonly="true",doc="Read the records this receiving runtime wrote about the proven caller's own requests, from since onward: its request records, which name a paired host by its binding name, and its application command audit. The subject is the bound caller and never an argument; records other programs wrote are excluded. Bounds, sealed cursors, gap and outcomes follow Read; the cursor also binds since. Admission is abstraction.logging/history.read on profile abstraction.logging/caller-log@1. An earlier reader@2 service answers unknown_method.")
  ApplicationLogPage ObserveAboutCaller(1:timestamp since,2:string cursor(length="0..131072"),3:i64 max_records,4:i64 max_bytes,5:i64 wait_ms(range="0..30000"))(readonly="true",remote="local",observe="cursor",doc="Return what ReadAboutCaller returns after cursor, waiting up to wait_ms for a record when the cursor is at the end. The bounds, caller binding and policy are ReadAboutCaller's. An earlier reader@2 answers unknown_method.")
  ApplicationMemoryPage ReadMemory(1:ApplicationLogTarget target,2:string cursor(length="0..131072"),3:i64 max_records,4:i64 max_bytes,5:bool memory_only,6:i64 wait_ms)(readonly="true",doc="Read one or all emitting programs' records from the runtime's memory rings (ruling A3, 2026-11-22), every level included. memory_only true returns only records the store kept in memory alone when it admitted them. Bounds are 1..256 returned records and 1..1048576 encoded Record bytes; a page also fits one default IPC frame and may stop before max_bytes. Empty cursor starts at the oldest record held; end fixes the current end. At an empty current end the call waits up to wait_ms (0..30000) for a new record, then reads once more. Admission is application-log@1 with its per-emitter blocks, as for Read. In addition, a proven program's one-app read of its own records needs no rule, except for a shared interpreter, and the person's own log viewer, which the runtime names and which holds the reader@1 whole-history permit, reads every application's records in memory. Out-of-range bounds return invalid with the cursor preserved. A provider without memory rings returns unsupported. An earlier reader@2 service answers unknown_method.")
}(wire_name="abstraction.logging/reader@2",error_codes="history_identity_error_codes")
service ApplicationHistoryObserver {
  ApplicationLogPage Observe(1:ApplicationLogTarget target,2:string cursor,3:i64 max_records,4:i64 max_bytes,5:i64 wait_ms)(readonly="true",doc="Read with reader@2 semantics, waiting once at an empty physical end for 0..30000 ms. Unrelated writes can produce filtered progress. Cancellation, fixed deadline and bounded waiter capacity apply. Authorization is reevaluated before delivery; no decision is retained across waits or pages.")
}(wire_name="abstraction.logging/observer@2",error_codes="history_identity_error_codes")

enum SourceAvailability {
  1: available
  2: permission_denied
  3: unavailable
  4: unsupported
} (unknown = "refuse", reader="act")
enum SourceLimitation {
  1: retention
  2: native_redaction
  3: collection_policy
  4: native_access
  5: visibility_unknown
} (unknown = "grant", reader="display")
struct SourceDescriptor {
  1: required string id
  2: required SourceAvailability availability
  3: required list<SourceLimitation> limitations
} (unknown_fields = "refuse", doc="A fixed source identifier and current access status. available means the native API can be queried under the granted scope; it does not promise complete capture. limitations states known platform constraints. An empty page establishes no match in the source's visible retained data only.")
enum SourceCatalogOutcome {
  1: catalog
  2: forbidden
  3: not_permitted
  4: unavailable
  5: invalid
} (unknown="refuse", reader="act")
struct SourceCatalog {
  1: required list<SourceDescriptor> sources
  2: required SourceCatalogOutcome outcome
} (unknown_fields = "refuse")
struct ProducerClaim {
  1: optional string provider (omit = "zero")
  2: optional string program (omit = "zero")
  3: optional string exe (omit = "zero", local = "path")
  4: optional string user (omit = "zero")
  5: optional i64 pid (omit = "zero", local = "pid")
  6: optional i64 uid (omit = "zero")
  7: optional i64 gid (omit = "zero")
} (unknown_fields = "refuse", doc="Untrusted claims copied from a native source row. These values are never verified OA identity.")
struct SourceRecord {
  1: required string source_id
  2: required Record record
  3: optional ProducerClaim producer (omit = "absent")
} (unknown_fields = "refuse", doc="One normalized native source entry. record.identity must be empty; native producer claims remain in producer, separate from authenticated OA callers.")
struct SourcePage {
  1: required HistoryPageOutcome outcome
  2: required list<SourceRecord> records
  3: required string next
  4: required bool at_end
} (unknown_fields = "refuse", doc="A bounded page from exactly one source. Limits count encoded SourceRecord bytes and entries. Cursors bind source ID and reader instance. at_end means the observed end during this call; later native entries may appear. A gap requires an explicit restart with empty cursor; refusal never advances a supplied cursor.")

service SourceReader {
  SourceCatalog Sources() (readonly="true",doc="List the runtime's fixed platform source identifiers and current access status. Source IDs are not paths or query expressions. Per-source OA rights are checked before native probing; a refused source is listed as permission_denied without a native access attempt.")
  SourcePage Read(1: string source_id, 2: string cursor, 3: i64 max_records, 4: i64 max_bytes) (readonly="true",doc="Read one fixed source with bounds of 1..256 entries and 1..65536 encoded SourceRecord bytes. The service checks the exact source-specific right before native access. A provider without a source returns unsupported; OA policy denial returns not_permitted, known native access denial returns forbidden and uncertainty returns unavailable. Invalid semantic bounds return invalid. Refusals contain no records, preserve the supplied cursor and never announce end. Empty cursor starts at the earliest visible retained entry the native API exposes. Cursors bind source ID and reader instance; source mismatch, restart or retention loss returns gap and preserves the cursor. No cross-source ordering, complete-capture claim or observation guarantee is made.")
  SourcePage StartAtEnd(1: string source_id) (readonly="true",doc="Return an opaque baseline cursor at the source's current end without returning records. The exact source-specific right is checked before native access and rechecked before the cursor is returned. A source without a safe current-position operation returns unsupported. Use the returned cursor with Read to request entries that follow this observed end; an empty source produces a valid empty baseline. If no native entry exists at the baseline, a later retention loss before the first read may be undetectable. Cursors bind source ID and reader instance; restart or detectable retention loss returns gap. This is a cursor operation, not a watch or complete-capture guarantee.")
  SourcePage FollowSource(1: string cursor(length="1..4096"), 2: i64 wait_ms(range="0..30000")) (readonly="true",observe="cursor",doc="Read's form that waits: wait at most wait_ms for entries after cursor, a cursor Read or StartAtEnd returned, and return them under Read's largest bounds. The cursor names its source; the exact source-specific right is checked before native access and rechecked after every wake. A wait that ends with none returns page with no records, at_end and the supplied cursor. A source that cannot wait on its platform answers the entries it already has, as Read does, and otherwise unsupported. An earlier source-reader@1 service answers unknown_method.")
} (wire_name = "abstraction.logging/source-reader@1", error_codes = "history_identity_error_codes", doc="Authorized bounded reads from fixed, read-only operating-system log sources.")

// One row of the unified view of OA records and native sources (architect
// ruling C3 of 2026-11-23), as a debug package's records.ndjson carries it.
enum ViewTier { 1: memory 2: disk 3: native } (unknown = "grant", reader = "display")
struct ViewRow {
  1: required string source (length = "1..128")
  2: required Record record
  3: optional ProducerClaim producer (omit = "absent")
  4: required ViewTier tier
  5: optional string program (omit = "zero", local = "path", length = "0..1024")
} (unknown_fields = "grant", doc = "source is oa for an OA record and the fixed source id for a native one. record is the record as the reader may see it. producer holds a native row's untrusted claims. tier says where the row was read: the memory rings, retained history or a native source. program is the program the runtime attributed an OA record to, compared by file identity; empty on a native row.")

// Debug packages (architect ruling C2 of 2026-11-23, LOG-K1 to LOG-K6). The
// service prepares one zip in its own temporary folder, keeps it
// package_kept_ms, and serves it to the requester alone in chunks of at most
// package_chunk_bytes.
const string package_format = "oa-debug-package"
const i64 package_format_version = 1
const i64 package_chunk_bytes = 65536
// A native source id or a manifest's gap a package names.
typedef string PackageName (length = "1..512")
// A program a package names: a program path as identity bounds it.
typedef string PackageProgram (length = "1..4096")
// The longest window a package covers: 7 days.
const i64 package_window_ms = 604800000
// How long a prepared package is kept: one hour.
const i64 package_kept_ms = 3600000
struct PackageRequest {
  1: required list<PackageProgram> programs (length = "0..32")
  2: required bool all_programs
  3: required timestamp since
  4: required timestamp until
  5: required list<PackageName> sources (length = "0..8")
  6: required bool private_values
} (unknown_fields = "refuse", doc = "programs names programs whose records the package holds; all_programs instead takes every program the caller may read, with programs empty. since and until bound the window, at most package_window_ms. sources names fixed native source ids. private_values asks for values under keys ending .private, which only the person's own log viewer receives for another program.")
enum PackageOutcome { 1: accepted 2: invalid 3: busy 4: unavailable 5: forbidden } (unknown = "refuse", reader = "act")
struct PackagePreparation {
  1: required PackageOutcome outcome
  2: optional string id (omit = "absent", length = "0..64")
} (unknown_fields = "refuse", doc = "accepted carries the id that Read takes; every other outcome carries none. busy: the caller already has as many packages as it may; unavailable: the service cannot prepare one now; forbidden: the caller may prepare no package at all, as a boxed program. A caller whose every requested item is refused still gets accepted, and its manifest lists the refusals.")
// forbidden is reserved for a policy that gates reads (idl/inventory.py R1)
// and is never returned: a caller other than the requester gets unknown
// (decisions/RULING-2026-11-23-logging-package-view.md, section 2).
enum PackageReadOutcome { 1: data 2: preparing 3: failed 4: unknown 5: invalid 6: unavailable 7: forbidden } (unknown = "refuse", reader = "act")
struct PackageChunk {
  1: required PackageReadOutcome outcome
  2: required i64 offset
  3: required i64 total
  4: required binary data (length = "0..65536")
  5: required bool eof
} (unknown_fields = "refuse", doc = "data carries bytes from offset, at most package_chunk_bytes, and eof is true when offset plus their length is total. preparing: the package was still being built when the wait ended, total is zero. failed: preparation ended without a package, which no retry fixes. unknown: no package of this id exists for this caller, including one deleted after package_kept_ms and another caller's. invalid: offset is negative or past total, or wait_ms is out of range. unavailable: the package file could not be read now; a retry may succeed.")
enum PackageItemState { 1: included 2: refused 3: unavailable } (unknown = "grant", reader = "display")
struct PackageItem {
  1: required PackageProgram name
  2: required PackageItemState state
  3: required i64 count
} (unknown_fields = "grant", doc = "One requested program or native source: included with count records, refused under rights with no content, or unavailable.")
struct PackageCount {
  1: required string kind (length = "1..64")
  2: required i64 count
} (unknown_fields = "grant")
struct PackageMember {
  1: required string name (length = "1..64")
  2: required i64 size
  3: required string sha256 (length = "64..64")
} (unknown_fields = "grant")
struct PackageManifest {
  1: required string format (length = "1..64")
  2: required i64 version
  3: required timestamp since
  4: required timestamp until
  5: required timestamp prepared
  6: required string runtime_version (length = "0..256")
  7: required string os (length = "0..64")
  8: required list<PackageItem> programs (length = "0..128")
  9: required list<PackageItem> sources (length = "0..8")
 10: required list<PackageCount> counts (length = "0..16")
 11: required list<PackageName> gaps (length = "0..32")
 12: required list<PackageCount> redactions (length = "0..16")
 13: required list<PackageMember> members (length = "0..258")
} (unknown_fields = "grant", doc = "manifest.json of a debug package. counts are records by kind: records, crashes, context, native. gaps name what the package could not hold. redactions count replaced values by kind: secret, private, home. members hold the SHA-256 of every other member.")
service Packager {
  PackagePreparation Prepare(1: PackageRequest request) (idempotent = "false", remote = "local", doc = "Prepare a debug package of the request's window. The service builds it in the background and returns its id at once. all_programs selects the programs the caller may read; a named program or source the caller may not read is listed in the manifest as refused, decided from rights alone, with no content.")
  PackageChunk Read(1: string id (length = "1..64"), 2: i64 offset, 3: i64 wait_ms (range = "0..30000")) (readonly = "true", remote = "local", doc = "Read a prepared package from offset, at most package_chunk_bytes. While it is preparing, wait up to wait_ms (0..30000) for it, then answer once; preparing only when the wait expires. Only the program that prepared it, under the same account, reads it; any other caller gets unknown.")
} (wire_name = "abstraction.logging/package@1", error_codes = "history_identity_error_codes", doc = "Debug packages of log records, prepared by the logging service.")

// The unified view (architect ruling C3 of 2026-11-23 and
// decisions/RULING-2026-11-23-logging-package-view.md, section 4; LOG-V1 to
// LOG-V4): OA records and native sources a reader may read, merged into one
// time-ordered page.
// A program a view names, bounded so a selection fits one frame.
typedef string ViewProgram (length = "1..1024")
struct ViewSelection {
  1: required list<ViewProgram> programs (length = "0..64")
  2: required list<PackageName> sources (length = "0..8")
  3: required bool include_oa
  4: optional i64 min_level (omit = "absent")
  5: optional string text (length = "1..256", omit = "absent")
  6: required timestamp since
  7: optional timestamp until (omit = "absent")
} (unknown_fields = "refuse", doc = "programs names programs; empty selects every program the reader may read. sources names fixed native source ids. include_oa includes OA records; include_oa false with no sources is invalid. min_level keeps records at or above it. text keeps rows whose message or an attribute value contains it, ignoring case, matched on the values the reader receives. since and until bound the window; an absent until is now.")
// forbidden is reserved for a policy that gates reads (idl/inventory.py R1)
// and is never returned: every caller reads at least its own records
// (decisions/RULING-2026-11-23-logging-package-view.md, section 4).
enum ViewOutcome { 1: page 2: invalid 3: unavailable 4: forbidden } (unknown = "refuse", reader = "act")
struct ViewPage {
  1: required ViewOutcome outcome
  2: required list<ViewRow> rows (length = "0..256")
  3: required string next (length = "0..32768")
  4: required string follow (length = "0..32768")
  5: required bool at_end
  6: required list<PackageName> gaps (length = "0..16")
  7: required list<ViewProgram> refused (length = "0..72")
} (unknown_fields = "refuse", doc = "rows come newest first from Read and oldest first from Observe. next continues Read toward older rows; Observe leaves it empty. follow is the Observe cursor at the end as of this call. at_end false with fewer rows than asked means the service stopped at the caller's deadline. gaps names sources that may have lost or repeated rows since the cursor. refused names the programs and sources the selection named and the reader may not read.")
service ViewReader {
  ViewPage Read(1: ViewSelection selection, 2: string cursor (length = "0..32768"), 3: i64 max_rows (range = "1..256")) (readonly = "true", remote = "local", doc = "Read the selection newest first, from until or the cursor toward since. Each row is admitted under its own right: an OA record as reader@2 admits it, a native row under source:<id>. Rights are decided again on every page. An empty cursor starts at until. A cursor sealed for another caller or selection is invalid; one that no longer resolves continues from its time boundary and names the sources in gaps.")
  ViewPage Observe(1: ViewSelection selection, 2: string cursor (length = "0..32768"), 3: i64 max_rows (range = "1..256"), 4: i64 wait_ms (range = "0..30000")) (readonly = "true", remote = "local", doc = "Return rows after the cursor, oldest first, waiting up to wait_ms for one. An empty cursor starts at the current end. The continuation is follow. A position that no longer resolves continues from the current end and names the source in gaps.")
} (wire_name = "abstraction.logging/view@1", error_codes = "history_identity_error_codes", doc = "The unified view of OA records and native operating-system logs.")
