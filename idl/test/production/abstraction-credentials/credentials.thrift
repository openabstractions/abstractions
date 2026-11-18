namespace * abstraction.credentials.api
include "../abstraction-rights/rights.thrift"

// Secrets an account's programs register by name and reference afterwards.
// The original holder and applier services retain metadata/service-mediated use.
// The separately selected reader service discloses a saved app secret only to
// its native-bound requester under its distinct value-read permission.
encoding json {
 escape="minimal"
 indent="2"
 map_keys="utf8-bytes"
 numbers="integer-decimal"
 opaque="verbatim"
 terminator="newline"
 duplicate_keys="refuse"
 depth_limit="64"
}
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: bad_timestamp(stage="grammar")
 6: depth_exceeded(stage="grammar")
 7: duplicate_key(stage="grammar")
 8: duplicate_field(stage="structure")
 9: unknown_field(stage="structure")
 10: missing_field(stage="structure")
 11: bad_binary(stage="structure")
 12: bad_enum(stage="structure")
 13: bad_value(stage="structure")
 14: trailing_bytes(stage="document")
}
typedef string timestamp(write="rfc3339-micros",read="rfc3339-wide")

// Open catalogue of kinds. The two seeds are applied as request headers. An
// application-owned kind is "<owner>/<name>@<n>" (for example
// "example-app/ed25519@1") and is accepted by Store only when an applier on this
// runtime lists it in Limits.supported_kinds; the holder never interprets a
// kind itself. Growth is by applier support.
const list<string> credential_kinds = ["bearer", "header"]
// Rights actions this capability enforces. The runtime registers them into its
// decision policy through rights action registration; applications extend the
// rights catalogue there, never here. Closed by CRED-R1; the next name this list
// would reserve is abstraction.credentials/holder.delegate.
const list<string> resource_actions = ["abstraction.credentials/holder.manage", "abstraction.credentials/holder.read", "abstraction.credentials/apply", "abstraction.credentials/secret.read", "abstraction.credentials/secret.create", "abstraction.credentials/secret.rotate", "abstraction.credentials/secret.revoke", "abstraction.credentials/secret.metadata.read"] (catalogue = "closed", closed_by = "CRED-R1")
// Job guarantee a submission naming a credential requires. A provider without
// an applier refuses it at resolution as unmet.
// @2 explicitly selects the typed applier route for the whole submitted request.
// Selecting both versions is invalid; unavailable @2 never falls back to @1.
const list<string> execution_guarantees = ["abstraction.download/credentials@1", "abstraction.download/credentials@2"]
// Standard configured platform credential stores reported in Limits.secure_store. Provider
// extensions and the empty value in refusal-page zero limits are retained.
enum SecureStore {
 1: windows_credential_manager(wire="windows-credential-manager")
 2: secret_service(wire="secret-service")
 3: file_0600(wire="file-0600")
 4: macos_keychain(wire="macos-keychain")
 5: none
}(unknown="grant",reader="display")
// Consuming services this version names in Scope.consumers and
// Use.consumer: download HTTP execution, model registry resolution, the six
// hosted inference modalities and the router's hosted model listing. A
// consuming service outside the seed uses its own service name
// <owner>/<name>@<n>; the receiving runtime's enforcer designation, never this
// list, decides whether a program may apply credentials as that consumer.
const list<string> consumers = ["abstraction.download/http-execution@1", "abstraction.model/resolver@1", "abstraction.inference/chat@1", "abstraction.inference/embed@1", "abstraction.inference/transcription@1", "abstraction.inference/speech@1", "abstraction.inference/image@1", "abstraction.inference/live@1", "abstraction.router/router@1"]

struct Subject {
 1: required string account
 2: required string program
}(unknown_fields="refuse",doc="Account identifier and normalized absolute executable path, the same shape as abstraction.rights [Subject](https://openabstractions.github.io/reference.html#concept-rights.subject). It is an assertion by the party that bound native [Program](https://openabstractions.github.io/reference.html#concept-identity.listener-program-need) proof: the holder for registered_by and audit entries of holder calls, the designated enforcer for Use.subject. It contains no proof.")
enum State {
 1: active
 2: expired
 3: revoked
 4: lost
}(unknown="grant",reader="display")
struct Scope {
 1: required list<string> targets
 2: required list<string> consumers
}(unknown_fields="refuse",doc="[Scope](https://openabstractions.github.io/reference.html#concept-credentials.credential-scope) constrains credential use. targets: 1..16 exact lowercase host names; no scheme, port, path or wildcard characters. consumers: 1..8 exact names of services that may apply the credential. Apply refuses a host or contract outside those lists.")

struct Metadata {
 1: required string name
 2: required string kind
 3: required string revision
 4: required State state
 5: required Scope scope
 6: required Subject registered_by
 7: required timestamp registered
 8: optional timestamp expires(omit="absent")
 9: optional string header(omit="absent")
 10: optional timestamp last_applied(omit="absent")
}(unknown_fields="refuse",doc="Metadata only. registered_by is the subject the receiving boundary bound from native Program proof when the record was stored, asserted by the holder; it is provenance and carries no proof. No field derives from the secret bytes: no length, hash, prefix or suffix. header is present exactly for kind header.")
struct Registration {
 1: required string name
 2: required string kind
 3: required Scope scope
 4: optional timestamp expires(omit="absent")
 5: optional string header(omit="absent")
 6: required binary secret(secret="true")
}(document="true",unknown_fields="refuse",doc="name is 1..64 bytes of A-Z a-z 0-9 _ - . and unique within the receiving account. kind is a seed or <owner>/<name>@<n>. secret is 1..Limits.max_secret_bytes bytes with no control character other than tab, and is written only to the configured platform credential store; this document is never retained, logged or echoed. header is an HTTP field name, required for kind header and refused otherwise. expires, when present, is after the receiving clock.")

struct Rotation {
 1: required string name
 2: optional timestamp expires(omit="absent")
 3: required binary secret(secret="true")
}(unknown_fields="refuse",doc="Replacement bytes and expiry for an existing record. secret follows Registration.secret and is never retained, logged or echoed. Absent expires clears expiry; a present expires is after the receiving clock.")

enum StoreOutcome {
 1: stored
 2: conflict
 3: invalid
 4: unsupported_kind
 5: no_secure_store
 6: exhausted
 7: forbidden
 8: unavailable
}(unknown="refuse",reader="act")
enum RotateOutcome {
 1: rotated
 2: unknown
 3: conflict
 4: invalid
 5: no_secure_store
 6: forbidden
 7: unavailable
}(unknown="refuse",reader="act")
enum RevokeOutcome {
 1: revoked
 2: unknown
 3: conflict
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct StoreResult {
 1: required StoreOutcome outcome
 2: required string revision
 3: optional Metadata current(omit="absent")
}(unknown_fields="refuse",doc="stored carries the new revision and current metadata. conflict carries the revision and current metadata observed inside the conditional edit. Other outcomes carry an empty revision and no current. An empty expected revision requires that the name not exist; a tombstoned name conflicts until retention elapses. A stale expected revision conflicts even when the desired state already holds. A lost reply is uncertain: reconcile from current or List before another edit. no_secure_store means this runtime has no configured platform credential store, or is a machine-wide runtime; nothing was retained anywhere. exhausted means the account holds its maximum number of records.")
struct RotateResult {
 1: required RotateOutcome outcome
 2: required string revision
 3: optional Metadata current(omit="absent")
}(unknown_fields="refuse",doc="rotated carries the new revision; the previous bytes are destroyed once the new item is written, and an in-flight Apply uses the new bytes on its next request. A lost or expired record returns to active. conflict carries current metadata. A revoked record reads unknown.")
struct RevokeResult {
 1: required RevokeOutcome outcome
 2: required string revision
}(unknown_fields="refuse",doc="revoked destroys the bytes at once and keeps a tombstone for Limits.tombstone_retention_ms, during which Apply reads revoked; afterwards the name reads unknown and may be registered again. conflict carries the current revision. invalid is a malformed name or revision. A platform credential store that cannot destroy the bytes reads unavailable and the record is unchanged.")
enum PageOutcome {
 1: page
 2: gap
 3: invalid
 4: forbidden
 5: unavailable
}(unknown="refuse",reader="act")
struct Limits {
 1: required i64 max_credentials
 2: required i64 max_secret_bytes
 3: required i64 tombstone_retention_ms
 4: required i64 audit_retention_ms
 5: required i64 audit_capacity
 6: required SecureStore secure_store
 7: required list<string> supported_kinds
}(unknown_fields="refuse",doc="[Limits](https://openabstractions.github.io/reference.html#concept-credentials.holder-limits). Provider-declared bounds, read through List. max_secret_bytes is at most 4096 and is lower where the configured store bounds it. secure_store names the configured store: SecureStore names this version's standard backends, provider extensions are retained, and refusal-page zero limits carry the empty word. supported_kinds are the kinds an applier on this runtime can apply; Store refuses any other.")
struct MetadataPage {
 1: required PageOutcome outcome
 2: required Limits limits
 3: required list<Metadata> records
 4: required string next
 5: required bool complete
}(unknown_fields="refuse",doc="page carries 0..limit records of the receiving account in name order, including tombstones inside retention. Cursors are at most 256 bytes, bind receiving account and provider epoch, and return gap after restart or scope mismatch; restart from an empty cursor. A noncomplete page has a nonempty next. Refusals carry zero limits, no records, empty next and complete=false.")
struct AuditEntry {
 1: required i64 sequence
 2: required timestamp time
 3: required string event
 4: required string name
 5: required string revision
 6: optional Subject subject(omit="absent")
 7: optional string consumer(omit="absent")
 8: optional string target(omit="absent")
 9: optional string outcome(omit="absent")
}(unknown_fields="refuse",doc="One retained event in journal order. event is an open word: stored, rotated, revoked, expired, lost, retired, checked, applied, refused. subject is the asserted submitting or registering subject; consumer and target are present for checked, applied and refused; outcome is the exact holder or rights outcome word. Entries carry names and never values.")
struct AuditPage {
 1: required PageOutcome outcome
 2: required list<AuditEntry> entries
 3: required string next
 4: required bool at_end
}(unknown_fields="refuse",doc="page carries at most max_entries entries after the cursor. The journal retains Limits.audit_capacity entries for Limits.audit_retention_ms per account; a cursor older than the retained journal, or from another provider epoch, returns gap. Refusals carry no entries, an unchanged cursor and at_end=false.")
service Holder {
 StoreResult Store(1:string expected_revision,2:Registration registration)(idempotent="true",doc="Conditionally register one secret for the receiving account. Gated by abstraction.credentials/holder.manage on resource account for the bound receiving subject; authorization precedes every store effect. The secret leaves the request only into the configured platform credential store. Returns stored, conflict, invalid, unsupported_kind, no_secure_store, exhausted, forbidden or unavailable.")
 RotateResult Rotate(1:string expected_revision,2:Rotation rotation)(idempotent="true",doc="Conditionally replace the bytes of an existing record and its expiry; kind and scope are unchanged. Gated by holder.manage.")
 RevokeResult Revoke(1:string expected_revision,2:string name)(idempotent="true",doc="Conditionally destroy the bytes and tombstone the record. Gated by holder.manage. A failed or uncertain reply claims no destruction; inspect List before another intent.")
 MetadataPage List(1:string cursor,2:i64 limit)(list="cursor",list_end="complete",readonly="true",doc="Read the receiving account's records and the provider limits. Gated by abstraction.credentials/holder.read on resource account; every continuation rechecks. limit is 1..64.")
 AuditPage Audit(1:string cursor,2:i64 max_entries)(readonly="true",doc="Read the receiving account's retained credential events. Gated by holder.read. Empty cursor starts at the oldest retained entry; max_entries is 1..256.")
}(wire_name="abstraction.credentials/holder@1",doc="Register, rotate, revoke and inspect credentials by name in the receiving account. Same-account identity alone grants nothing; each call is a rights decision on the bound receiving subject. No call returns secret bytes, and metadata derives nothing from them. An absent policy service reads unavailable. An unconfigured platform credential store or a machine-wide runtime reads no_secure_store; the provider substitutes no environment, file or configuration source.")

enum ApplyOutcome {
 1: applied
 2: unknown
 3: expired
 4: revoked
 5: lost
 6: not_permitted
 7: target_refused
 8: consumer_refused
 9: unsupported_kind
 10: invalid
 11: forbidden
 12: unavailable
}(unknown="refuse",reader="act")
struct Use {
 1: required Subject subject
 2: required string consumer
 3: required string name
 4: required string target
 5: optional string challenge(omit="absent")
}(unknown_fields="refuse",doc="subject is the submitting caller as bound at the consuming service's own boundary and asserted by that authorized enforcer; serialization conveys no proof. consumer is the calling service's name: a consumers seed or <owner>/<name>@<n>. target is the lowercase host the request will open. challenge carries kind-specific input, for example a registry authenticate challenge, and is refused as invalid for the seed kinds.")

struct CredentialResource {
 1: required string name
}(unknown_fields="refuse",doc="An account-owned credential name slot. name is 1..64 ASCII letters, digits, '_', '.' or '-'; the old exact rights resource is credential:<name>. Account/program bind separately at the receiving boundary. The canonical generated document is the target of named-secret@1 and named-use@2, whose collection is saved application credentials of kinds accepted by Store; runtime local-key@1 records are excluded. named-use@1 retains its original exact route. Name grants follow the current slot, including rotation and a recreated registration's current restrictions. Read discloses the current value to the bound requesting program under a distinct permission. Management operations convey only their explicit supported effects. Every target operation revalidates current membership, state and expiry after waits.")
struct CheckResult {
 1: required ApplyOutcome outcome
 2: required string revision
}(unknown_fields="refuse",doc="applied means Apply with the same Use would carry headers now. revision is present for evaluated records. No secret is read for a check.")
struct ApplyResult {
 1: required ApplyOutcome outcome
 2: required string revision
 3: optional map<string,string> headers(secret="true",omit="zero")
}(unknown_fields="refuse",doc="headers is present exactly for applied and holds the request headers for this one request: Authorization for bearer and challenge kinds, the registered header name for kind header. The consuming service sends them once, keeps them out of every record, log and reply, and calls Apply again for the next request, redirect or resumed range. Other outcomes carry no headers. not_permitted means the rights decision for subject, abstraction.credentials/apply and credential:<name> was anything except permitted; the exact word is in the audit trail. target_refused and consumer_refused name Scope mismatches. forbidden means the calling peer is not a designated enforcer, or the subject could not be bound on this platform. unavailable means the rights service or the platform credential store could not be reached; nothing was applied.")
service Applier {
 CheckResult Check(1:Use usage)(readonly="true",doc="Evaluate whether Apply would succeed for this use, for admission and adopter preflight. Same designation and policy as Apply; reads no secret; appends a checked or refused audit entry.")
 ApplyResult Apply(1:Use usage)(doc="Read the secret for one outgoing request. Only an explicitly designated enforcer program, bound by native [Program](https://openabstractions.github.io/reference.html#concept-identity.listener-program-need) proof, is accepted; same-account access alone is forbidden. The holder rechecks rights on every call and never caches a decision or a value across calls.")
}(wire_name="abstraction.credentials/applier@1",doc="Enforcer-only application of a named credential to one request. The receiving runtime designates the consuming services by program, as rights DecideFor designates enforcers; nil designation refuses every call. Headers cross this boundary to a designated service only, never to an application client, and never to a remote host. A remote provider holds its own applier and registrations; delegation carries the name. On platforms without process and path proof every Apply is forbidden.")

struct SecretValue {
 1: required string name
 2: required string revision
 3: required binary secret(secret="true")
}(unknown_fields="refuse",doc="Successful reader@1 response only. name is the requested canonical slot and revision is the actual current record revision. secret is a fresh copy of 1..4096 bytes, within the configured store's limit. The receiving application owns this returned copy and clears it after use; no client/provider retains or logs it. No metadata, audit, history, error, Asks record or diagnostic contains the value or a derivative.")
enum SecretReadOutcome {
 1: read
 2: unknown
 3: expired
 4: revoked
 5: lost
 6: invalid
 7: forbidden
 8: unavailable
 9: conflict
 10: unsupported_kind
}(unknown="refuse",reader="act")
struct SecretReadResult {
 1: required SecretReadOutcome outcome
 2: optional SecretValue value(omit="absent")
}(unknown_fields="refuse",doc="value is present exactly for read. Every refusal has no name, revision, value or derived byte data. Native recipient and explicit Read authority are checked before any existence/state disclosure and again before returning bytes or a state-bearing result. forbidden covers absent authority and an unproven/foreign recipient. conflict means the selected policy snapshot became stale; no bytes are returned. Runtime-managed local-key@1 is outside this collection and reads unsupported_kind only after authorization. Consumer/website restrictions constrain service-mediated Use; raw Read explicitly exports the value to the requesting application.")
service SecretReader {
 SecretReadResult Read(1:string name)(result_present="value",result_when="outcome",result_is="read",doc="Read one current saved application secret for the native Program-bound same-account requester. No caller-supplied subject/recipient/consumer/target is accepted. Requires secret.read under named-secret@1. Missing permission may admit an exact structured permission request; the original call remains refused. No value is cached across calls, and no failed/uncertain call is automatically retried.")
}(wire_name="abstraction.credentials/reader@1",doc="Separately selected requester-facing raw value disclosure. Old Apply, metadata and manage permissions confer no Read. Nil scoped policy configuration or unavailable native Program proof refuses access. Every call reloads the current slot and checks expiry/membership and current authority; every forbidden caller receives no record state. This interface changes no legacy profile's granted operation set.")

enum MetadataReadOutcome {
 1: found
 2: unknown
 3: invalid
 4: forbidden
 5: unavailable
 6: conflict
}(unknown="refuse",reader="act")
struct MetadataReadResult {
 1: required MetadataReadOutcome outcome
 2: optional Metadata current(omit="absent")
}(unknown_fields="refuse",doc="found carries only the authorized name's current metadata, including an expired/lost record or a tombstone inside retention. Other outcomes carry no current or revision. This lookup supports conditional-edit reconciliation without account List/Audit access. Runtime-managed records are outside the collection and read forbidden.")
service ScopedHolder {
 StoreResult Store(1:string expected_revision,2:Registration registration)(idempotent="true",doc="Conditionally create one name under secret.create/named-secret@1. Reuses Store's bounds, persistence and expected-revision owner. Both unsupported input kind and an existing/tombstoned excluded runtime-managed slot return unsupported_kind without current metadata/revision, before ordinary conflict handling.")
 RotateResult Rotate(1:string expected_revision,2:Rotation rotation)(idempotent="true",doc="Conditionally rotate one saved app name under secret.rotate/named-secret@1. Kind/scope stay unchanged. Reloaded excluded membership reads forbidden without current/revision; no bytes are written. Stale record revisions retain ordinary conditional conflict semantics.")
 RevokeResult Revoke(1:string expected_revision,2:string name)(idempotent="true",doc="Conditionally revoke one saved app name under secret.revoke/named-secret@1. Reloaded excluded membership reads forbidden without revision; no bytes are destroyed. Current tombstone/expiry/revision rules retain their owner.")
 MetadataReadResult Metadata(1:string name)(readonly="true",result_present="current",result_when="outcome",result_is="found",doc="Inspect one saved app name under secret.metadata.read/named-secret@1, after native recipient and permission checks. Enumerates no names, returns no values and admits no account List/Audit authority.")
}(wire_name="abstraction.credentials/holder@2",doc="Name-scoped management of saved application credentials accepted by Store. Native subject is bound at the receiver. Each method has its distinct permission and final quiet rights/identity check after waits inside the holder edit. Runtime local-key@1 is excluded. Explicit overlapping legacy/typed blocks are enforced by the shared Rights compatibility owner; permits stay profile-specific. Name permits follow current/recreated slots. No permission-administration, enumeration or raw Read authority is implied.")

service ScopedApplier {
 CheckResult Check(1:Use usage)(readonly="true",doc="Check one use through the explicit named-use@2 selector route; no secret is read. Same designated enforcer, bound subject, current saved-app-secret membership, consumer/target and expiry checks as Apply.")
 ApplyResult Apply(1:Use usage)(doc="Apply one saved app secret through the explicit named-use@2 route. Only a designated receiving enforcer may assert the submitting subject. Recheck every request, redirect and resumed range; headers leave only to that service. No fallback to the legacy named-use@1 route.")
}(wire_name="abstraction.credentials/applier@2",doc="Explicit selector-aware service-mediated Use for the saved-app-secret collection. Old applier@1 requests retain their selected authority route; current explicit equivalent blocks apply through the shared Rights owner. Missing scoped policy configuration is unavailable. Runtime-managed keys read unsupported_kind. All support is profile-specific and disclosed; Apply conveys no raw requester Read or management authority.")

// The next versions: manager@1
// replaces holder@1 and holder@2, applier@3 replaces applier@1 and applier@2,
// and reader@2 replaces reader@1. Each carries the not_permitted outcome, the shared
// rights.Subject and the store's availability on unavailable. The
// versions they replace are served beside them until 0.10.0.
enum AvailabilityCause {
 1: locked
 2: other
}(unknown="grant",reader="display")
struct MetadataV2 {
 1: required string name(length="1..64")
 2: required string kind(length="1..136")
 3: required string revision(length="1..128")
 4: required State state
 5: required Scope scope
 6: required rights.Subject registered_by
 7: required timestamp registered
 8: optional timestamp expires(omit="absent")
 9: optional string header(omit="absent",length="1..64")
 10: optional timestamp last_applied(omit="absent")
}(unknown_fields="refuse",doc="Metadata with the shared rights.Subject as registered_by. Metadata only: no field derives from the secret bytes, and registered_by is provenance that carries no proof.")
enum StoreOutcomeV2 {
 1: stored
 2: conflict
 3: invalid
 4: unsupported_kind
 5: no_secure_store
 6: exhausted
 7: forbidden
 8: unavailable
 9: not_permitted
}(unknown="refuse",reader="act")
enum RotateOutcomeV2 {
 1: rotated
 2: unknown
 3: conflict
 4: invalid
 5: no_secure_store
 6: forbidden
 7: unavailable
 8: not_permitted
}(unknown="refuse",reader="act")
enum RevokeOutcomeV2 {
 1: revoked
 2: unknown
 3: conflict
 4: invalid
 5: forbidden
 6: unavailable
 7: not_permitted
}(unknown="refuse",reader="act")
enum PageOutcomeV2 {
 1: page
 2: gap
 3: invalid
 4: forbidden
 5: unavailable
 6: not_permitted
}(unknown="refuse",reader="act")
enum MetadataReadOutcomeV2 {
 1: found
 2: unknown
 3: invalid
 4: forbidden
 5: unavailable
 6: conflict
 7: not_permitted
}(unknown="refuse",reader="act")
enum SecretReadOutcomeV2 {
 1: read
 2: unknown
 3: expired
 4: revoked
 5: lost
 6: invalid
 7: forbidden
 8: unavailable
 9: conflict
 10: unsupported_kind
 11: not_permitted
}(unknown="refuse",reader="act")
struct StoreResultV2 {
 1: required StoreOutcomeV2 outcome
 2: required string revision(length="..128")
 3: optional MetadataV2 current(omit="absent")
 4: optional AvailabilityCause availability_cause(omit="absent")
 5: optional bool unlock_prompt(omit="zero")
 6: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 7: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="StoreResult of manager@1. not_permitted is an evaluated rights refusal of the bound caller; forbidden is a caller the receiving boundary could not bind. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct RotateResultV2 {
 1: required RotateOutcomeV2 outcome
 2: required string revision(length="..128")
 3: optional MetadataV2 current(omit="absent")
 4: optional AvailabilityCause availability_cause(omit="absent")
 5: optional bool unlock_prompt(omit="zero")
 6: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 7: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="RotateResult of manager@1, with not_permitted as StoreResultV2 has it. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct RevokeResultV2 {
 1: required RevokeOutcomeV2 outcome
 2: required string revision(length="..128")
 3: optional AvailabilityCause availability_cause(omit="absent")
 4: optional bool unlock_prompt(omit="zero")
 5: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 6: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="RevokeResult of manager@1, with not_permitted as StoreResultV2 has it. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct MetadataPageV2 {
 1: required PageOutcomeV2 outcome
 2: required Limits limits
 3: required list<MetadataV2> records(length="..64")
 4: required string next(length="..256")
 5: required bool complete
 6: optional AvailabilityCause availability_cause(omit="absent")
 7: optional bool unlock_prompt(omit="zero")
 8: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 9: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="MetadataPage of manager@1, with MetadataV2 records and not_permitted as StoreResultV2 has it. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct AuditEntryV2 {
 1: required i64 sequence
 2: required timestamp time
 3: required string event(length="1..64")
 4: required string name(length="..64")
 5: required string revision(length="..128")
 6: optional rights.Subject subject(omit="absent")
 7: optional string consumer(omit="absent",length="1..136")
 8: optional string target(omit="absent",length="1..253")
 9: optional string outcome(omit="absent",length="1..64")
}(unknown_fields="refuse",doc="AuditEntry with the shared rights.Subject. Entries carry names and never values.")
struct AuditPageV2 {
 1: required PageOutcomeV2 outcome
 2: required list<AuditEntryV2> entries(length="..256")
 3: required string next(length="..256")
 4: required bool at_end
 5: optional AvailabilityCause availability_cause(omit="absent")
 6: optional bool unlock_prompt(omit="zero")
 7: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 8: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="AuditPage of manager@1, with AuditEntryV2 entries and not_permitted as StoreResultV2 has it. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct MetadataReadResultV2 {
 1: required MetadataReadOutcomeV2 outcome
 2: optional MetadataV2 current(omit="absent")
 3: optional AvailabilityCause availability_cause(omit="absent")
 4: optional bool unlock_prompt(omit="zero")
 5: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 6: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="MetadataReadResult of manager@1, with not_permitted as StoreResultV2 has it. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
service Manager {
 StoreResultV2 Store(1:string expected_revision(length="..128"),2:Registration registration,3:i64 wait_ms)(idempotent="true",doc="Conditionally register one secret, as holder@1 and holder@2 Store do. A caller holder@1 admits under holder.manage runs holder@1's Store; any other caller runs holder@2's under its secret.create grant. On a locked store the admitted call asks the OS to unlock and waits for the person's answer until wait_ms less one second; wait_ms is 0..120000, 0 keeps the call's deadline, and any other value reads invalid (CRED-B4).")
 RotateResultV2 Rotate(1:string expected_revision(length="..128"),2:Rotation rotation,3:i64 wait_ms)(idempotent="true",doc="Conditionally replace one record's bytes and expiry, admitted as Store is, under holder.manage or secret.rotate. wait_ms is Store's.")
 RevokeResultV2 Revoke(1:string expected_revision(length="..128"),2:string name(length="..64"))(idempotent="true",doc="Conditionally destroy one record's bytes and keep a tombstone, under holder.manage or secret.revoke. Revoke never asks the OS to unlock.")
 MetadataReadResultV2 Metadata(1:string name(length="..64"))(readonly="true",result_present="current",result_when="outcome",result_is="found",doc="Inspect one saved app name under secret.metadata.read, as holder@2 Metadata does.")
 MetadataPageV2 List(1:string cursor(length="..256"),2:i64 limit)(list="cursor",list_end="complete",readonly="true",doc="Read the receiving account's records and limits under holder.read, as holder@1 List does.")
 AuditPageV2 Audit(1:string cursor(length="..256"),2:i64 max_entries)(readonly="true",doc="Read the receiving account's credential events under holder.read, as holder@1 Audit does.")
}(wire_name="abstraction.credentials/manager@1",doc="The credential manager: the next version of holder@1 and holder@2. Each method admits exactly the callers one of its predecessors admits for that method; nothing else is admitted. No call returns secret bytes.")

typedef string HeaderName(length="1..64")
typedef string HeaderValue(length="1..8192")
struct UseV2 {
 1: required rights.Subject subject
 2: required string consumer(length="..136")
 3: required string name(length="..64")
 4: required string target(length="..253")
 5: optional string challenge(omit="absent",length="..4096")
 6: required string resource_profile(length="..128")
}(unknown_fields="refuse",doc="Use with the shared rights.Subject. subject is the submitting caller as the authorized enforcer bound it; serialization conveys no proof. resource_profile selects exactly abstraction.credentials/named-use@1 or abstraction.credentials/named-use@2. An unknown profile is invalid.")
struct CheckResultV2 {
 1: required ApplyOutcome outcome
 2: required string revision(length="..128")
 3: optional AvailabilityCause availability_cause(omit="absent")
 4: optional bool unlock_prompt(omit="zero")
 5: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 6: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="CheckResult of applier@3. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
struct ApplyResultV2 {
 1: required ApplyOutcome outcome
 2: required string revision(length="..128")
 3: optional map<HeaderName,HeaderValue> headers(secret="true",omit="zero",length="..8")
 4: optional AvailabilityCause availability_cause(omit="absent")
 5: optional bool unlock_prompt(omit="zero")
 6: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 7: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="ApplyResult of applier@3. headers is present exactly for applied and is sent once by the designated service. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
service ApplierV3 {
 CheckResultV2 Check(1:UseV2 usage)(readonly="true",doc="Evaluate whether Apply would succeed on the selected route. Reads no secret.")
 ApplyResultV2 Apply(1:UseV2 usage)(idempotent="true",doc="Read the secret for one outgoing request. Only a designated enforcer is accepted. resource_profile selects one predecessor's authorization route. Its refusal or outage is final.")
}(wire_name="abstraction.credentials/applier@3",doc="Enforcer-only application of a named credential to one request: the next version of applier@1 and applier@2, executing the route selected by the request. Headers cross only to a designated service.")

struct SecretReadResultV2 {
 1: required SecretReadOutcomeV2 outcome
 2: optional SecretValue value(omit="absent")
 3: optional AvailabilityCause availability_cause(omit="absent")
 4: optional bool unlock_prompt(omit="zero")
 5: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 6: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="SecretReadResult of reader@2. not_permitted is an evaluated refusal of the bound requester's Read authority; forbidden is a requester the receiving boundary could not bind. availability_cause, unlock_prompt and retry_after_ms are set only with unavailable (CRED-B4): availability_cause is locked when the configured platform credential store is locked and other otherwise; unlock_prompt is true while the OS unlock prompt shows, so the person can answer it; retry_after_ms is the calling program's remaining unlock backoff. Refusal carries the evaluated Rights decision and a pending question when one is known. They carry no secret, store path or backend text.")
service SecretReaderV2 {
 SecretReadResultV2 Read(1:string name(length="..64"))(readonly="true",result_present="value",result_when="outcome",result_is="read",doc="Read one current saved application secret for the native Program-bound requester under secret.read, as reader@1 Read does.")
}(wire_name="abstraction.credentials/reader@2",doc="The next version of reader@1: raw value disclosure to the bound requester under its distinct Read permission.")

// Key wrapping for the model host's persisted prompt cache (CRED-W1). The
// model host seals each cache envelope with its own
// 32-byte data key; this service wraps that key under the account's wrapping
// key, which never leaves the credentials service. Only 32-byte keys cross.
enum WrapKeyOutcome {
 1: wrapped
 2: invalid
 3: forbidden
 4: unavailable
}(unknown="refuse",reader="act")
struct WrapKeyResult {
 1: required WrapKeyOutcome outcome
 2: optional binary wrapped(omit="absent",length="1..128")
}(unknown_fields="refuse",doc="wrapped is present exactly for wrapped: the key sealed under the account's wrapping key with scope and aad bound to it. It is opaque to the caller, which stores it in its envelope.")
enum UnwrapKeyOutcome {
 1: unwrapped
 2: mismatch
 3: invalid
 4: forbidden
 5: unavailable
}(unknown="refuse",reader="act")
struct UnwrapKeyResult {
 1: required UnwrapKeyOutcome outcome
 2: optional binary key(secret="true",omit="absent",length="32..32")
}(unknown_fields="refuse",doc="key is present exactly for unwrapped. mismatch is a wrapped key that fails authentication under the account's current wrapping key, scope and aad: a changed scope or aad, a damaged envelope, or a wrapping key deleted since. The caller reads mismatch as a cache miss.")
service Wrap {
 WrapKeyResult WrapKey(1:string scope(length="1..256"),2:binary key(secret="true",length="32..32"),3:binary aad(length="0..1024"))(idempotent="true",doc="Wrap one 32-byte data key for scope, the account and app the envelope binds, with aad as associated data. The first call creates the account's wrapping key, kind openabstractions/wrap-key@1, in the platform's credential store.")
 UnwrapKeyResult UnwrapKey(1:string scope(length="1..256"),2:binary wrapped(length="1..128"),3:binary aad(length="0..1024"))(readonly="true",doc="Return the data key WrapKey wrapped with the same scope and aad, or mismatch.")
}(wire_name="abstraction.credentials/wrap@1",doc="Runtime-internal key wrapping (CRED-W1). Only the program the runtime designates as its model host, bound by native Program proof, may call it; every other caller reads forbidden. No call returns the wrapping key, and Store, Check, Apply and Read never reach it.")
