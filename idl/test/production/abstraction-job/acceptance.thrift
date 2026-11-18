namespace * abstraction.job.acceptance

// Existing admission promises, advertised only when the selected provider
// supports them. These identifiers describe accepted work surviving caller exit,
// service restart and recoverable acceptance reconciliation; execution effects
// require their own negotiated guarantees.
const list<string> admission_guarantees = [
  "abstraction.job/caller-exit@1",
  "abstraction.job/service-restart@1",
  "abstraction.job/reconciliation@1"
]

// Additive service vocabulary; job.thrift's tagged Record is unchanged.
encoding json {
  escape = "minimal"
  indent = "2"
  map_keys = "utf8-bytes"
  numbers = "integer-decimal"
  opaque = "verbatim"
  terminator = "newline"
  duplicate_keys = "refuse"
  depth_limit = "64"
}
refusal {
  1: malformed (stage = "grammar")
  2: bad_string (stage = "grammar")
  3: number_spelling (stage = "grammar")
  4: wrong_type (stage = "grammar")
  5: depth_exceeded (stage = "grammar")
  6: duplicate_key (stage = "grammar")
  7: duplicate_field (stage = "structure")
  8: unknown_field (stage = "structure")
  9: missing_field (stage = "structure")
 10: bad_binary (stage = "structure")
 11: bad_enum (stage = "structure")
 12: bad_value (stage = "structure")
 13: trailing_bytes (stage = "document")
}
// A record extension name a submission may carry, such as
// abstraction.download/schedule@1 (JOB-A20).
typedef string ExtensionName (length = "1..128", pattern = "no_control")
struct RequestIdentity {
  1: required string key
  2: required string history_epoch
  3: optional i64 attempt (omit = "zero")
} (unknown_fields = "refuse", doc="Stable SDK key in an owner-issued history epoch. Scope is authenticated caller plus this service, never a caller-provided subject. Persist before send for restart recovery. Attempt is a nonnegative explicit retry number for the same key and epoch; zero is the original request. Attempt N+1 is eligible only after attempt N failed terminally or was sealed (JOB-A7).")
struct Submission {
  1: required RequestIdentity identity
  2: required string kind
  3: required binary spec
  4: required list<string> required_guarantees
  5: optional string label (omit = "absent")
} (unknown_fields = "refuse", doc="Opaque kind-specific specification bytes, not a second tagged job Record. Equality includes kind, exact spec bytes and the set of required guarantees. Credentials are supplied at the authorized service boundary. Label is the caller's display text for the job, 1 to 256 UTF-8 bytes after trimming on one line; an empty label is absent, and an invalid one makes Submit invalid. It is outside equality and fixed at acceptance (JOB-A12).")
struct SubmissionWithExtensions {
  1: required Submission submission
  2: optional map<ExtensionName, json> extensions (omit = "zero", length = "..8")
} (unknown_fields = "refuse", doc="A submission with the record extensions its kind declares settable at submission, each value at most 1024 bytes encoded. Extensions are outside equality and fixed at acceptance (JOB-A20).")
struct Receipt {
  1: required RequestIdentity identity
  2: required string logical_owner
  3: required string operation_id
  4: required list<string> accepted_guarantees
  5: required i64 history_retention_ms
} (unknown_fields = "refuse", doc="[Receipt](https://openabstractions.github.io/reference.html#concept-job.acceptance-receipt): recoverable acceptance evidence. Retention is a minimum duration from original acceptance, never renewed by replay. Expiry does not end work, transfer ownership or authorize duplicate execution. IDs confer no authority.")
enum AcceptanceOutcome {
  1: accepted
  2: definitely_not_accepted
  3: unknown
  4: key_conflict
  5: forbidden
  6: invalid
  7: unavailable
} (unknown = "refuse")
struct AcceptanceResult {
  1: required AcceptanceOutcome outcome
  2: optional Receipt receipt (omit = "absent")
  3: required string reason
} (document = "true", unknown_fields = "refuse", doc="Accepted requires a receipt; other outcomes forbid one. Definite nonacceptance requires authoritative sealed evidence preventing any delayed acceptance of this identity. Absence, a passed deadline, expired history and access denial are insufficient. Unavailable means a required policy decision could not be obtained: no admission effect and no seal were recorded, and the same identity may be presented again (JOB-A9).")
struct HistoryWindow {
  1: required string logical_owner
  2: required string history_epoch
  3: required i64 minimum_retention_ms
  4: optional i64 result_retention_ms (omit = "zero")
} (unknown_fields = "refuse", doc="Owner-issued acceptance epoch and minimum reconciliation retention. After closing an epoch the owner fences all its submissions, including delayed ones. This does not assert that old unknown work was never accepted. Result retention is the provider's declared minimum time, in milliseconds after completion, that complete result bytes stay readable; zero declares none (JOB-A11).")
enum CancellationOutcome {
  1: requested
  2: already_terminal
  3: unknown
  4: forbidden
  5: unsupported
  6: unavailable
} (unknown = "refuse")
struct CancellationResult {
  1: required CancellationOutcome outcome
} (unknown_fields = "refuse", doc="Requested acknowledges cancellation intent, not stopped effects. Completion may win the race; observe the existing job for its terminal result. Unavailable records no intent because a required policy decision could not be obtained; the request may be repeated.")
// A set of submissions admitted together, with their parent, dependencies and
// group (JOB-Y1..Y9). SubmitSet is added within
// acceptance@1, and Children and Tree within operations@1, under CONV-V1;
// job.thrift's Record carries the relations as the content names
// abstraction.job/parent@1, after@1 and group@1 with their data in extensions.
typedef string OperationRef (length = "1..256", pattern = "no_control")
enum DependencyOn {
  1: complete
  2: terminal
} (unknown = "refuse", reader = "act")
struct SetMember {
  1: required Submission submission
  2: optional OperationRef parent (omit = "zero")
  3: optional list<OperationRef> after (omit = "zero", length = "..64")
  4: optional DependencyOn on (omit = "zero")
  5: optional map<ExtensionName, json> extensions (omit = "zero", length = "..8")
} (unknown_fields = "refuse", doc="One submission of a set. Parent names the one job this member is a child of; each entry of after names a job this member waits for. A reference is an accepted operation id of the same caller scope, or member:N for the set's Nth member, counted from one. On is complete, the default, or terminal: with complete a failed or cancelled dependency fails this member with cause dependency (JOB-Y3).")
struct JobSet {
  1: required list<SetMember> members (length = "1..64")
  2: optional bool group (omit = "zero")
  3: optional string label (omit = "absent", length = "1..256")
} (unknown_fields = "refuse", doc="Group true makes every member one group: members succeed or fail together, and each member's output stays staged until every member is complete (JOB-Y5). Label is the group's display text, 1 to 256 UTF-8 bytes after trimming on one line; an empty label is absent, and an invalid one makes SubmitSet invalid. It is stored once at acceptance and is outside replay equality; a set without a group drops it (JOB-Y11).")
struct SetAcceptance {
  1: required AcceptanceOutcome outcome
  2: required list<Receipt> receipts (length = "..64")
  3: required string reason (length = "0..4096")
  4: optional OperationRef group (omit = "zero")
} (unknown_fields = "refuse", doc="Accepted carries one receipt per member, in member order, and the group id when the set formed a group; every other outcome carries no receipt and admitted no member (JOB-Y2).")

// Codes RecoverableAcceptance handlers send on the reply error channel, beside
// the dispatcher's own. GetHistoryWindow has no outcome field and refuses an
// unauthorized caller here.
const list<string> acceptance_error_codes = ["forbidden"]

service RecoverableAcceptance {
  HistoryWindow GetHistoryWindow() (readonly="true",doc="Obtain the logical owner and history epoch before first submission; creates no work.")
  AcceptanceResult Submit(1: Submission submission) (idempotency_key="submission.identity.key",doc="Atomically associate authenticated request identity, arguments, operation and guarantees before acknowledging. Duplicate equal arguments recover the original receipt. No weaker provider fallback on unknown.")
  AcceptanceResult Reconcile(1: RequestIdentity identity) (doc="Authorized lookup at the original logical owner after lost request, lost reply or caller restart. A definite negative seals the identity against delayed submissions. Unavailable evidence gives unknown.")
  CancellationResult CancelWork(1: RequestIdentity identity) (idempotent="true",doc="Authorized explicit work cancellation. Cancelling a transport wait is never this operation and never relinquishes accepted work ownership.")
  SetAcceptance SubmitSet(1: JobSet job_set) (idempotent="true",doc="Admit every member or none (JOB-Y2). Each member is decided as Submit of its own kind and keeps its own request identity, receipt and observation. A replay of the same set returns the original receipts. An earlier acceptance@1 provider answers unknown_method.")
  AcceptanceResult SubmitWithExtensions(1: SubmissionWithExtensions request) (idempotency_key="request.submission.identity.key",doc="Submit with the record extensions the kind declares (JOB-A20). Identity, equality, journal and receipt are Submit's: a Submit and a SubmitWithExtensions of one identity are one request. An earlier acceptance@1 provider answers unknown_method.")
} (wire_name = "abstraction.job/acceptance@1", error_codes = "acceptance_error_codes", doc="Version 1 recoverable acceptance vocabulary, local or remote. Providers must implement atomic recovery and downstream deduplication before advertising those guarantees. Legacy [Store](https://openabstractions.github.io/reference.html#concept-job.store) is not implicitly upgraded.")

// Observation and result access retain the original authenticated acceptance scope.
enum WorkState {
  1: pending
  2: running
  3: transferred
  4: complete
  5: failed
  6: cancelled
} (unknown = "refuse")
struct WorkProgress {
  1: required i64 done
  2: required i64 total
} (unknown_fields = "refuse", doc="Advisory nonnegative progress. Zero total means unknown. [WorkProgress](https://openabstractions.github.io/reference.html#concept-job.progress) does not authorize delivery or imply completion.")
enum FailureClass {
  1: retryable
  2: permanent
  3: unknown
} (unknown = "refuse")
enum FailureCause {
  1: other
  2: digest_mismatch
  3: oversize
  4: short_transfer
  5: unauthorized
  6: not_found
  7: refused
  8: server_error
  9: transport
  10: result_lost
  11: credential
  12: dependency
} (unknown = "grant")
struct WorkFailure {
  1: required FailureClass classification
  2: required string message
  3: optional FailureCause cause (omit = "zero")
} (unknown_fields = "refuse", doc="Last-attempt failure. Unknown classification remains unknown; do not infer it from message text. Retryable failure can coexist with pending work. Permanent classification means the provider will not try this job again and its state is failed. Cause is the provider's typed reason when known; empty means unreported, and an unrecognized cause is treated as other.")
struct OperationSnapshot {
  1: required Receipt receipt
  2: required WorkState state
  3: required WorkProgress progress
  4: required bool cancellation_requested
  5: optional WorkFailure failure (omit = "absent")
  6: optional string label (omit = "absent")
  7: optional bool label_derived (omit = "zero")
  8: optional string waiting (omit = "zero")
} (unknown_fields = "refuse", doc="Receipt binds original request and logical owner. Cancellation requested is intent, not stopped effects. Progress and last-attempt failure are advisory; no provider paths are exposed, and the label is display text, never a path or a result file name. Label is the stored display label: the caller's, or one the kind's provider derived at acceptance, when label_derived is true. It is absent when neither exists (JOB-A12). Waiting is the word the kind's provider reports for accepted, unfinished work held by a condition the submission set, such as network:metered; empty when nothing holds it. It is advisory and never a failure (JOB-A15).")
enum ObservationOutcome {
  1: observed
  2: unknown
  3: forbidden
  4: invalid
  5: definitely_not_accepted
  6: unavailable
} (unknown = "refuse")
struct ObservationResult {
  1: required ObservationOutcome outcome
  2: optional OperationSnapshot snapshot (omit = "absent")
} (unknown_fields = "refuse", doc="Exactly observed carries a snapshot; all other outcomes forbid it. Absent identities are unknown and observation never seals them. Definite nonacceptance requires an existing authoritative seal. Already accepted journals may be recovered. Unavailable means a required policy decision could not be obtained and no state was read or changed (JOB-A9).")
enum ResultOutcome {
  1: data
  2: not_ready
  3: unavailable
  4: unsupported
  5: unknown
  6: forbidden
  7: invalid
} (unknown = "refuse")
struct ResultChunk {
  1: required Receipt receipt
  2: required i64 offset
  3: required i64 total
  4: required binary data
  5: required bool eof
} (unknown_fields = "refuse", doc="Complete immutable result bytes bound to the original receipt. Offset equals requested nonnegative offset and is at most nonnegative total. Data length is at most requested max_bytes and total-offset. EOF is true exactly when offset plus data length equals total, including an empty complete result. Data is nonempty unless offset equals total and EOF is true. Missing data and errors never imply EOF.")
struct ResultRead {
  1: required ResultOutcome outcome
  2: optional ResultChunk chunk (omit = "absent")
} (unknown_fields = "refuse", doc="Exactly data carries a chunk; other outcomes forbid it. Only complete immutable results produce data. Incomplete work is not_ready; missing completed bytes are unavailable. Unsupported access, unknown identity, forbidden access and invalid bounds remain distinct.")
enum LinkOutcome {
  1: linked
  2: not_ready
  3: unavailable
  4: unsupported
  5: unknown
  6: forbidden
  7: invalid
  8: exists
  9: other_volume
  10: no_hard_links
  11: remote
} (unknown = "refuse",reader="act")
struct ResultLink {
  1: required LinkOutcome outcome
  2: optional Receipt receipt (omit = "absent")
  3: required i64 size
} (unknown_fields = "refuse", doc="Exactly linked carries the original receipt and the result's size in bytes; other outcomes forbid a receipt and carry size zero. Linked means the destination is a second name for the provider's own verified result bytes; the provider keeps its name and retention. Other_volume and no_hard_links name why no hard link could be made; remote refuses a caller without receiver-verified local peer evidence, which keeps reading with ReadResult; exists names a destination already present, which stays as it was (JOB-A17).")
enum WorkObservationOutcome {
  1: changed
  2: unchanged
  3: gap
  4: unknown
  5: forbidden
  6: invalid
  7: unavailable
  8: unsupported
} (unknown="refuse",reader="act")
enum WorkObservationMechanism {
  1: native
  2: polled
} (unknown="refuse",reader="act")
struct WorkObservation {
  1: required WorkObservationOutcome outcome
  2: required string next (length="0..256",pattern="no_control")
  3: optional OperationSnapshot snapshot (omit="absent")
  4: required WorkObservationMechanism mechanism
} (unknown_fields="refuse",doc="Exactly changed carries the current snapshot. Changed and unchanged carry the next cursor; gap retains the supplied cursor and requires a fresh empty-cursor snapshot. Other outcomes carry neither snapshot nor cursor. The cursor binds provider instance, authenticated acceptance scope, request identity and JOB-N1 visible state. Observation never seals absence or cancels work.")
struct TreeNode {
  1: required OperationSnapshot snapshot
  2: required string parent (length = "0..256", pattern = "no_control")
  3: optional OperationRef group (omit = "zero")
  4: required i64 depth (range = "0..256")
} (unknown_fields = "refuse", doc="One operation of a tree. Parent is the parent's operation id, empty at the root. Group is the operation's group id when it is a group member.")
struct WorkTree {
  1: required ObservationOutcome outcome
  2: required WorkProgress progress
  3: required list<TreeNode> nodes (length = "..256")
  4: required bool complete
} (unknown_fields = "refuse", doc="Observed carries the root first and its descendants depth first, at most 256 nodes; complete is false when the tree had more. Progress rolls the nodes up: summed done and total when every node knows its total, or else complete nodes counted against all nodes (JOB-Y7). Other outcomes carry no nodes and zero progress.")
service OperationControl {
  ObservationResult ObserveWork(1: RequestIdentity identity) (doc="Observe in the original authenticated acceptance scope. Absent identities remain unsealed; may recover an already accepted journal.")
  WorkObservation FollowWork(1: RequestIdentity identity, 2: string after(length="0..256",pattern="no_control"), 3: i64 wait_ms(range="0..30000")) (readonly="true",observe="after",doc="Wait at most 30000ms for JOB-N1 visible change through job.Watch and watch.Gate. Recheck receiving authority after every read and wake. Provider restart gives gap; a foreign scope or identity cursor is forbidden. Cancellation ends only this read. An older operations@1 provider's unknown_method reads unsupported.")
  ResultRead ReadResult(1: RequestIdentity identity, 2: i64 offset, 3: i64 max_bytes) (readonly="true",doc="Read complete immutable bytes without exposing paths. Offset must be nonnegative; max_bytes must be in 1..65536. Data obeys ResultChunk bounds. Absence, failure, incomplete work and transport errors are never EOF. This read never seals an absent identity.")
  ResultLink LinkResult(1: RequestIdentity identity, 2: string destination) (doc="Hard-link a complete result to destination for a local caller on this machine, under the caller's own authority to create that path, and never copy it. Destination is an absolute clean path of 1..4096 bytes whose parent directory exists, outside the provider's own root, and that does not exist yet. This call never seals an absent identity (JOB-A17).")
  InventoryPage Children(1: RequestIdentity parent, 2: string cursor(length="0..256",pattern="no_control")) (list="cursor",list_end="complete",readonly="true",doc="List the direct children of the caller's own job, at most 64 per page, ordered by operation id. Empty cursor starts; next is empty on the last page. Children of another scope are never listed (JOB-Y6). An earlier operations@1 provider answers unknown_method.")
  WorkTree Tree(1: RequestIdentity identity) (readonly="true",doc="Observe the caller's own job with its descendants and their rolled-up progress (JOB-Y7). An earlier operations@1 provider answers unknown_method.")
  WorkObservation FollowJob(1: RequestIdentity identity, 2: string after(length="0..256",pattern="no_control"), 3: i64 wait_ms(range="0..30000")) (readonly="true",observe="after",doc="FollowWork's form for the job's own state (JOB-N3): wait at most 30000ms for a change of the job's state, lease owner or error. Progress alone and changes of descendants are no change. Recheck receiving authority after every read and wake. Provider restart gives gap; a foreign scope or identity cursor is forbidden. Cancellation ends only this read. An earlier operations@1 provider's unknown_method reads unsupported.")
} (wire_name = "abstraction.job/operations@1", doc="Observation and result access use the same authenticated caller scope and request identity as RecoverableAcceptance despite their separate service name. Existing acceptance methods and service remain unchanged.")


enum InventoryOutcome {
  1: page
  2: gap
  3: forbidden
  4: invalid
  5: unavailable
} (unknown = "refuse")
struct InventoryPage {
  1: required InventoryOutcome outcome
  2: required list<OperationSnapshot> snapshots
  3: required string next
  4: required bool complete
} (unknown_fields = "refuse", doc="Caller-scoped accepted-operation observations without paths. Only page carries snapshots. A noncomplete page always has a next cursor, even when no own jobs were scanned. Complete pages have empty next. Refusals carry no snapshots, empty next and complete=false. Directory traversal is a weak live view: concurrent insertions/removals can be omitted or repeated, not a stable transaction snapshot. An unchanged tree is fully traversable. Large failure diagnostics may be replaced by a bounded generic message.")
enum InventoryObservationOutcome {
  1: changed
  2: unchanged
  3: gap
  4: forbidden
  5: unavailable
  6: invalid
} (unknown="refuse",reader="act")
struct InventoryObservation {
  1: required InventoryObservationOutcome outcome
  2: required string next (length="0..256",pattern="no_control")
} (unknown_fields="refuse",doc="Signal-only inventory invalidation (JOB-N4). Changed and unchanged carry the next cursor; an empty after answers changed at once with the current cursor. Gap carries the supplied cursor; restart with an empty after. Forbidden, unavailable and invalid carry an empty next. It carries no records: the caller reads again through the inventory list it invalidates.")
service JobInventory {
  InventoryPage ListWork(1: string cursor, 2: i64 limit) (list="cursor",list_end="complete",readonly="true",doc="List only the authenticated acceptance scope. Empty cursor starts a bounded enumeration; limit is 1..64 snapshots. Opaque cursors are bound to this provider instance and caller. Sessions expire after 30 seconds idle and restart yields gap; at most 32 sessions exist. Each call scans at most 256 directory entries and 16MiB provider bytes, with a 512KiB compact-JSON snapshot accounting budget (frame encoding overhead is additional). Empty scan pages still advance. Repeating the latest input cursor with the same limit replays its page; older cursors return gap. A lost initial empty-cursor reply can be restarted explicitly; no global scan or cross-caller authority is implied. Partial reads may return unavailable rather than falsely complete. No subscription or retention protocol is supplied.")
  InventoryObservation ObserveInventory(1: string after (length="0..256",pattern="no_control"), 2: i64 wait_ms (range="0..30000")) (readonly="true",observe="after",observe_gap="gap",observe_on="changed,unchanged",doc="Wait at most 30000ms for a change ListWork would answer differently for the authenticated acceptance scope, through the job store's change events and watch.Gate (JOB-N4). Authorization is ListWork's, rechecked after every read and wake. Provider restart or a foreign scope cursor gives gap. Cancellation ends only this read. An earlier inventory@1 provider answers unknown_method.")
} (wire_name = "abstraction.job/inventory@1", doc="Bounded own-scope inventory on the acceptance provider endpoint. Authorization is independent of cursor text and uses the existing native caller scope. Listing does not authorize cross-scope Observe/Cancel or expose private provider paths.")

// The rights actions a job service enforces (JOB-A14). Submission spends on the
// account's behalf; account-wide inventory and cancelling another program's
// work cross programs. The resource of each is abstraction.job/acceptance@1.
const list<string> resource_actions = ["abstraction.job/acceptance.submit", "abstraction.job/acceptance.cancel", "abstraction.job/inventory.read"] (catalogue = "closed", closed_by = "JOB-A14")

enum OperatorCancellationOutcome {
  1: requested
  2: already_terminal
  3: unknown
  4: forbidden
  5: invalid
  6: unavailable
} (reader = "act", unknown = "refuse")
struct OperatorCancellation {
  1: required OperatorCancellationOutcome outcome
} (unknown_fields = "refuse", doc="Requested acknowledges cancellation intent recorded on the named job, whichever scope accepted it; it is not stopped effects. Already_terminal names a job that ended. Unknown names no job of this provider. Invalid is a malformed operation id. Forbidden is an evaluated refusal of the caller's rule. Unavailable records no intent because the decision or the store could not be reached (JOB-A13).")
enum OperatorIntentOutcome {
  1: requested
  2: already_terminal
  3: cancel_requested
  4: unsupported
  5: unknown
  6: forbidden
  7: invalid
  8: unavailable
} (reader = "act", unknown = "refuse")
struct OperatorIntent {
  1: required OperatorIntentOutcome outcome
} (unknown_fields = "refuse", doc="Requested acknowledges intent recorded on every job in reach whose kind honours it, or intent already as asked; it is not stopped or moved effects. Already_terminal: every job in reach ended. Cancel_requested: an operation in reach carries cancel intent, which is kept, and nothing was recorded. Unsupported: no job in reach has a kind that honours the intent, and nothing was recorded. Unknown names no operation of this provider. Invalid is a malformed operation id. Forbidden is an evaluated refusal of the caller's rule. Unavailable records nothing because the decision or the store could not be reached (JOB-A21).")
struct WorkUnit {
  1: required OperationRef head
  2: required bool group
  3: required WorkState state
  4: required WorkProgress progress
  5: required i64 operations (range = "1..256")
  6: required bool complete
  7: required bool cancellation_requested
  8: optional string label (omit = "absent", length = "1..256")
  9: optional string waiting (omit = "zero", length = "..64")
  10: optional WorkFailure failure (omit = "absent")
} (unknown_fields = "refuse", doc="One unit of accepted work (JOB-Y10): a job with no parent and no group with its descendants, or the parentless members of one group with theirs. Head is the root's operation id, or the group member with the lowest operation id; CancelOperation on the head cancels the whole unit. Group is true for a unit formed by a group. State, cancellation_requested, label, waiting and failure are the root's; a group unit reads its state from the group record, and its label from the set. Progress rolls up the unit's first operations nodes, depth first, at most 256; complete is false when the unit holds more. A unit names no subject, program, scope or provider path.")
struct WorkUnitPage {
  1: required InventoryOutcome outcome
  2: required list<WorkUnit> units (length = "..64")
  3: required string next (length = "0..128")
  4: required bool complete
} (unknown_fields = "refuse", doc="Units of every caller scope, each once at its head, in ListAccountWork's weak traversal order. Only page carries units. A noncomplete page always has a next cursor; complete pages have empty next. Refusals carry no units, empty next and complete=false (JOB-Y10).")
service JobOperator {
  InventoryPage ListAccountWork(1: string cursor, 2: i64 limit) (list="cursor",list_end="complete",readonly="true",doc="List accepted jobs of every caller scope of this provider, under the same bounds, cursor, session, replay and gap rules as JobInventory.ListWork. A cursor is bound to the caller and to this account-wide listing. Each call is gated by abstraction.job/inventory.read on resource abstraction.job/acceptance@1 (JOB-A13); forbidden and unavailable pages carry no snapshots. Snapshots expose no provider paths and no caller scope.")
  OperatorCancellation CancelOperation(1: string operation_id) (idempotent="true",doc="Record cancellation intent on the job with this receipt operation id, whichever scope accepted it. The id is 1..128 bytes of lowercase ASCII letters, digits and '-'. Each call is gated by abstraction.job/acceptance.cancel on resource abstraction.job/acceptance@1 (JOB-A13). The intent records the caller's scope. Observe the job through its submitter or ListAccountWork for its terminal state.")
  WorkUnitPage ListAccountUnits(1: string cursor (length = "0..128"), 2: i64 limit) (list="cursor",list_end="complete",readonly="true",doc="List the units of accepted work of every caller scope of this provider, one entry per unit at its head, under ListAccountWork's limit, session, replay and gap rules; limit is 1..64 units. A cursor is bound to the caller and to this listing: it never continues ListWork or ListAccountWork, and theirs never continue it. Each call reads at most 256 records, counting every node of every unit it reports; a page ends at a unit boundary, and its first unit is always reported. Each call is gated by abstraction.job/inventory.read on resource abstraction.job/acceptance@1 before any record is read (JOB-Y10). An earlier operator@1 provider answers unknown_method.")
  WorkTree ReadAccountUnit(1: OperationRef operation_id) (readonly="true",doc="Observe the unit holding this operation id, under CancelOperation's id rules: its nodes depth first, at most 256, with the unit's rolled-up progress. In a group unit the members are depth 0, in operation id order, each followed by its descendants. A malformed id is invalid; an id the provider does not hold is unknown. Each call is gated by abstraction.job/inventory.read on resource abstraction.job/acceptance@1 before any record is read, so a refused caller learns nothing about the id (JOB-Y10). An earlier operator@1 provider answers unknown_method.")
  OperatorIntent PauseOperation(1: OperationRef operation_id) (idempotent="true",doc="Record pause intent on the job with this id and on what CancelOperation reaches from it inside its unit: its unfinished descendants, and for a group member the group's unfinished members (JOB-Y9). Intent lands only on jobs whose kind honours pause; cancel intent is kept. The id follows CancelOperation's rules. Each call is gated by abstraction.job/acceptance.cancel on resource abstraction.job/acceptance@1 before any record is read, and the intent records the caller's scope (JOB-A21). An earlier operator@1 provider answers unknown_method.")
  OperatorIntent ResumeOperation(1: OperationRef operation_id) (idempotent="true",doc="Record run intent on what PauseOperation reaches from this id, under its rules and its rule abstraction.job/acceptance.cancel (JOB-A21). An earlier operator@1 provider answers unknown_method.")
  InventoryObservation ObserveAccountInventory(1: string after (length="0..256",pattern="no_control"), 2: i64 wait_ms (range="0..30000")) (readonly="true",observe="after",observe_gap="gap",observe_on="changed,unchanged",doc="Wait at most 30000ms for a change ListAccountWork or ListAccountUnits would answer differently, through the job store's change events and watch.Gate (JOB-N4). Each call is gated by abstraction.job/inventory.read on resource abstraction.job/acceptance@1 before any record is read, and the decision is rechecked after every read and wake. Provider restart or a foreign caller cursor gives gap. Cancellation ends only this read. An earlier operator@1 provider answers unknown_method.")
} (wire_name = "abstraction.job/operator@1", doc="Account-wide inventory and cross-scope cancellation on the acceptance provider endpoint, for the person acting through an operator program. A provider serves it only with a configured rights decision per call; without one every call is forbidden. A caller's own work stays on RecoverableAcceptance, OperationControl and JobInventory under ownership (JOB-A13).")
