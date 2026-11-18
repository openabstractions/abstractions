namespace * abstraction.inference.api
include "../abstraction-rights/rights.thrift"
include "../abstraction-job/acceptance.thrift"

// Model calls the runtime performs for an application: messages, parts, tools,
// usage and typed refusals, independent of any vendor wire. The service picks
// a host through the router, applies a named credential to hosted requests
// itself, and streams the reply as bounded pages of deltas. Use chat@4
// (ChatV4) for model calls: it is the newest chat version, with named
// models, retry-safe request keys, reasoning levels and stored message lists.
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
 3: bad_binary(stage="grammar")
 4: number_spelling(stage="grammar")
 5: wrong_type(stage="grammar")
 6: depth_exceeded(stage="grammar")
 7: duplicate_key(stage="grammar")
 8: duplicate_field(stage="structure")
 9: unknown_field(stage="structure")
 10: missing_field(stage="structure")
 11: bad_enum(stage="structure")
 12: bad_value(stage="structure")
 13: encoded_size(stage="structure")
 14: trailing_bytes(stage="document")
}

// Guarantees a request states. Without either, hosts on the receiving
// machine serve it, then the person's paired runtimes it consented to;
// local-only@1 keeps it on the receiving machine, hosted-allowed@1 adds
// third-party hosted servers, and a request naming both is invalid. A hosted server serves a request only when the request
// also names that host's credential. The member identifiers are source names;
// their wire annotations preserve the published guarantee words. The codec
// carries future words to the service, which validates every guarantee and
// returns invalid before selecting a host or performing an upstream request.
enum RequestGuarantee {
 1: local_only(wire="abstraction.inference/local-only@1")
 2: hosted_allowed(wire="abstraction.inference/hosted-allowed@1")
}(unknown="grant",reader="validate")
// Request features a host may lack. A host that lacks one the request uses is
// refused as unsupported_feature with reason feature:<name> before any request
// leaves the service. A code provider declares the features it serves.
const list<string> features = ["abstraction.inference/tools@1", "abstraction.inference/json-schema@1", "abstraction.inference/vision@1"]
// Rights actions this capability enforces. complete is decided on resource
// host:<name> for the bound caller before any upstream request; host.manage,
// key.issue and audit.read are decided on resource account for the operator@1
// host, key and audit calls. selection-operator@2 edits decide selection.manage
// on resource account; another program's reads and edits decide
// selection.manage_for. A program reads its own policies without a grant.
// Closed by INF-R1.
const list<string> resource_actions = ["abstraction.inference/complete", "abstraction.inference/host.manage", "abstraction.inference/key.issue", "abstraction.inference/audit.read", "abstraction.inference/selection.manage", "abstraction.inference/selection.manage_for"] (catalogue = "closed", closed_by = "INF-R1")
// The credentials kind a gateway key minted for the gateway is held as.
// The credential manager never applies it to an outgoing request; the gateway verifies a
// presented key against it.
const list<string> local_key_kinds = ["openabstractions/local-key@1"]
// Host kinds earlier runtimes knew. The runtime reads a host's wires (router
// wire_kinds and models_wires) and no name in this list. A package adds a kind
// through the router's host kinds, and no value is added here.
const list<string> local_host_kinds = ["ollama", "lmstudio", "lemonade", "whispercpp", "piper", "comfyui", "swarmui", "docker-model-runner", "foundry-local"]
// Profiles a host serves, the seed of an open catalogue: a later profile is a
// member here or <owner>/<name>@<n>. HostEntry.profiles records them, and
// chat@1 picks only a host serving chat (router@1 Pick profile).
const list<string> host_profiles = ["chat", "embed", "transcription", "speech", "image", "live", "video"]
// The declared_by words of a host: operator for one added through operator@1,
// the product's name for a host that product's own record declared (its
// environment variable, server configuration file, settings store or status
// command, never a port scan), installation for a declaration file the
// installation placed beside the runtime executable, and default for a
// runtime at the router's built-in address because the product records none.
// The product names are those earlier runtimes knew. A package adds a kind
// through the router's host kinds, and no value is added here.
const list<string> host_declarers = ["operator", "ollama", "lmstudio", "docker-model-runner", "foundry-local", "installation", "default"]
// The consumer contract name the service gives abstraction.credentials
// applier@1 for every outgoing request to a hosted server.
const list<string> credential_consumers = ["abstraction.inference/chat@1", "abstraction.inference/embed@1", "abstraction.inference/transcription@1", "abstraction.inference/speech@1", "abstraction.inference/live@1", "abstraction.inference/image@1"]

enum Role {
 1: system
 2: user
 3: assistant
 4: tool
}(unknown="refuse",reader="act")
enum PartKind {
 1: text
 2: image
 3: tool_call
 4: tool_result
}(unknown="refuse",reader="act")
struct Part {
 1: required PartKind kind
 2: optional string text(omit="zero")
 3: optional string digest(omit="zero")
 4: optional string media_type(omit="zero")
 5: optional string call_id(omit="zero")
 6: optional string name(omit="zero")
 7: optional string arguments(omit="zero")
}(unknown_fields="refuse",doc="One piece of a message. text: text. image: only in a user message; digest is a canonical lowercase sha256 digest, media_type is one of image/png, image/jpeg, image/gif or image/webp, and the bytes are resolved under the original caller's rights and verified before upstream. No image bytes travel in a request. tool_call: call_id, name and arguments, a JSON text. tool_result: call_id and text. Fields a kind does not name are empty. In a delta, a part extends the reply part at its index: text and arguments append, and call_id, name, digest and media_type are set by the first delta of that index.")
struct Message {
 1: required Role role
 2: required list<Part> parts
}(unknown_fields="refuse",doc="parts is 1..4096 parts in a request. A reply message has role assistant.")
struct Tool {
 1: required string name
 2: required string description
 3: required string parameters
}(unknown_fields="refuse",doc="A function the model may call. name is 1..64 bytes of A-Z a-z 0-9 _ -; parameters is a JSON Schema object as JSON text.")
struct Temperature {
 1: required i64 milli
}(unknown_fields="refuse",doc="Sampling temperature in thousandths, 0..2000.")
struct Options {
 1: optional i64 max_output(omit="zero")
 2: optional Temperature temperature(omit="absent")
 3: optional list<string> stop(omit="zero")
 4: optional string json_schema(omit="zero")
}(unknown_fields="refuse",doc="max_output bounds output tokens (0 is the host's default). temperature, when absent, is the host's default. stop is 0..8 sequences. json_schema is a JSON Schema object as JSON text the reply must satisfy; a host without abstraction.inference/json-schema@1 refuses it.")
struct Request {
 1: required string model
 2: required list<Message> messages
 3: optional list<Tool> tools(omit="zero")
 4: optional Options options(omit="absent")
 5: optional map<string,string> extensions(omit="zero")
 6: optional list<string> required_extensions(omit="zero")
 7: required list<RequestGuarantee> guarantees
 8: optional string credential(omit="zero")
}(document="true",unknown_fields="refuse",doc="model is a model family or any alias a host lists it under, as abstraction.router/router@1 folds names. messages is 1..65536. tools is 0..4096. extensions holds vendor-prefixed keys <owner>/<name> with string values; a host ignores a key it does not know unless required_extensions names it, and then refuses unsupported_feature with reason extension:<key>. guarantees holds RequestGuarantee members. credential names an abstraction.credentials entry of the caller's account that a hosted server may spend under. The request carries no base URL, key, header or host name, and the encoded request fits one 1 MiB control frame.")
// chat@2 carries the same message and execution controls as chat@1 Request.
// Target supplies exactly one explicit model or named service-owned policy.
struct Target {
 1: optional string model(omit="zero")
 2: optional string selection_policy(omit="zero")
}(unknown_fields="refuse",doc="Exactly one nonempty member is required. model makes one explicit model request. selection_policy names a policy scoped to the bound account and observed program. The stored policy supplies each candidate's placement and hosted credential as the caller's explicit preference, subject to live rights and budget checks; it grants no authority.")
struct RequestContent {
 1: required list<Message> messages
 2: optional list<Tool> tools(omit="zero")
 3: optional Options options(omit="absent")
 4: optional map<string,string> extensions(omit="zero")
 5: optional list<string> required_extensions(omit="zero")
 6: required list<RequestGuarantee> guarantees
 7: optional string credential(omit="zero")
}(unknown_fields="refuse",doc="The chat@1 Request fields except model, with identical message, tool, option and extension validation and limits. An explicit model target uses guarantees and credential exactly as chat@1 does. A named policy target requires an empty guarantees list and empty credential; its stored candidates supply those choices for each attempt, and the service checks live rights and budget independently. Nonempty inline values in policy mode are invalid.")
struct RequestV2 {
 1: required Target target
 2: required RequestContent content
}(unknown_fields="refuse",doc="One chat call. Target is exclusive and nonempty. A named policy is resolved by the service for the proven caller before host selection; the caller leaves content.guarantees empty and content.credential empty in policy mode.")
struct Usage {
 1: required i64 input
 2: required i64 output
 3: required i64 cached
}(unknown_fields="refuse",doc="Token counts the host reported: input, output, and cached input tokens counted within input. Zero where the host reported none.")
struct Cost {
 1: required i64 micros
 2: required string currency
}(unknown_fields="refuse",doc="Spend the host reported for this reply, counted in millionths of currency, rounded up per reported cost, an ISO 4217 code or the host's own credit unit. Absent when the host reports no cost.")
enum ReplyOutcome {
 1: completed
 2: refused
 3: not_permitted
 4: budget_exceeded
 5: unsupported_feature
 6: no_host
 7: cancelled
 8: unavailable
 9: invalid
 10: forbidden
 11: exhausted
}(unknown="refuse",reader="act")
enum StopReason {
 1: no_stop
 2: end
 3: max_output
 4: stop_sequence
 5: tool_calls
 6: content_filter
 7: other
}(unknown="refuse",reader="act")
struct Reply {
 1: required ReplyOutcome outcome
 2: required string reason
 3: required Message message
 4: required StopReason stop_reason
 5: required Usage usage
 6: required string host
 7: required string model
 8: optional Cost cost(omit="absent")
}(unknown_fields="refuse",doc="The result of one operation. completed carries the assistant message and stop_reason other than no_stop; every other outcome carries no_stop. refused means the host answered and refused the request: reason upstream:<status>, or upstream:context_length_exceeded:<window>:<input> when the request exceeds the context window, each number in tokens and 0 when unknown. not_permitted carries reason rights:<word> for the complete decision on host:<name>, or credential:<outcome>:<name> for an applier refusal. budget_exceeded carries ceiling:<unit>:<credential>. unsupported_feature carries feature:<name> or extension:<key>. no_host carries router:<verdict>. cancelled carries cancel, idle or caller. unavailable carries rights:unavailable, credential:unavailable:<name> or upstream:<detail>; parts already delivered stay delivered. host and model name what served it, and are empty when nothing did. In the terminal delta message.parts is empty; the parts arrived in the deltas before it.")
enum DeltaKind {
 1: part
 2: usage
 3: end
 4: segment
 5: audio
 6: transcript
 7: image_progress
 8: image_result
}(unknown="refuse",reader="act")
struct Delta {
 1: required i64 sequence
 2: required DeltaKind kind
 3: optional i64 index(omit="zero")
 4: optional Part part(omit="absent")
 5: optional Usage usage(omit="absent")
 6: optional Reply end(omit="absent")
 7: optional TranscriptSegment segment(omit="absent")
 8: optional TranscriptionReply transcription_end(omit="absent")
 9: optional AudioChunk audio(omit="absent")
 10: optional SpeechReply speech_end(omit="absent")
 11: optional LiveTranscript transcript(omit="absent")
 12: optional LiveReply live_end(omit="absent")
 13: optional ImageProgress image_progress(omit="absent")
 14: optional ImageResult image_result(omit="absent")
 15: optional ImageReply image_end(omit="absent")
}(unknown_fields="refuse",doc="[Delta](https://openabstractions.github.io/reference.html#concept-inference.operation-delta): sequence numbers an operation's deltas from 0 without gaps. chat operations use part, usage and end; transcription uses segment and transcription_end; speech uses audio chunks and speech_end; live uses transcript, audio and live_end; image uses image_progress, image_result and image_end. Text and audio bytes are bounded so every delta fits one service frame.")
enum StartOutcome {
 1: accepted
 2: not_permitted
 3: budget_exceeded
 4: unsupported_feature
 5: no_host
 6: unavailable
 7: invalid
 8: forbidden
 9: exhausted
}(unknown="refuse",reader="act")
struct Admission {
 1: required StartOutcome outcome
 2: required string reason
 3: required string operation
 4: required string host
 5: required string model
 6: required i64 retention_ms
 7: required i64 idle_ms
 8: required i64 retained_deltas
}(unknown_fields="refuse",doc="[Admission](https://openabstractions.github.io/reference.html#concept-inference.operation-admission): accepted carries an operation id of 1..128 bytes, the chosen host and model, and the provider's bounds: an ended operation stays observable for retention_ms; an operation with no Observe in flight or received for idle_ms is cancelled with reason idle, and its upstream request closed; the newest retained_deltas deltas stay readable. Every refusal carries the same reason words as Reply, an empty operation, host and model, and zero bounds. exhausted means the caller's concurrent operations are at the provider's bound. unavailable may carry integration_update:<app>: an installed integration that brings this capability waits for its update.")
enum SelectionReason {
 1: explicit_model
 2: preferred
 3: preferred_route_unavailable
}(unknown="refuse",reader="act")
struct AdmissionV2 {
 1: required StartOutcome outcome
 2: required string reason
 3: required string operation
 4: required string host
 5: required string model
 6: required i64 retention_ms
 7: required i64 idle_ms
 8: required i64 retained_deltas
 9: optional string preferred_model(omit="zero")
 10: optional SelectionReason selection_reason(omit="absent")
}(unknown_fields="refuse",doc="The chat@2 admission. On accepted, host and model are the actual route, preferred_model is the first policy candidate or explicit model, and selection_reason says why that route was selected. preferred_route_unavailable requires fresh definitive pre-dispatch listing unavailability and makes no claim that every host is offline. Every refusal has empty operation, host and model, zero bounds, and omits both selection fields. RequestContent optional tools has the same absent-or-empty meaning as chat@1 Request.tools.")
enum PageOutcome {
 1: page
 2: gap
 3: unknown
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct DeltaPage {
 1: required PageOutcome outcome
 2: required list<Delta> deltas
 3: required i64 next
 4: required bool at_end
}(unknown_fields="refuse",doc="[DeltaPage](https://openabstractions.github.io/reference.html#concept-inference.operation-delta-page): page carries 0..max_deltas deltas from sequence cursor in order, within max_bytes of their compact JSON encoding except that a first delta larger than max_bytes is returned alone. next is the sequence after the last delta returned. at_end is true when the page holds the end delta or cursor is already past it. gap means cursor is older than the retained deltas: it carries no deltas and next set to the oldest retained sequence, from which a caller that accepts the loss continues. unknown means no operation of that id is visible to the caller: never started by it, retired after retention, or from an earlier provider epoch. Other refusals carry no deltas, next equal to cursor and at_end false.")
enum CancelOutcome {
 1: cancelled
 2: ended
 3: unknown
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct Cancellation {
 1: required CancelOutcome outcome
 2: optional ReplyOutcome reply_outcome(omit="absent")
}(unknown_fields="refuse",doc="cancelled means this call stopped the operation and closed its upstream request; the end delta reads cancelled with reason cancel. ended means the operation had already ended, and reply_outcome says how. Both carry reply_outcome; other outcomes carry none.")
service Chat {
 Admission Start(1:Request request)(remote="call", doc="Admit one model call for the bound caller and begin it. In order: argument shape (invalid), guarantees and host selection through the router (no_host), host features and required extensions (unsupported_feature), the rights decision for abstraction.inference/complete on host:<name> (not_permitted, or unavailable when the decision point cannot answer), the credential's ceiling (budget_exceeded), the caller's concurrent operations (exhausted), then for a hosted server the credentials applier (not_permitted or unavailable). Nothing leaves the service before every check passes. Deltas are observed with Observe.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",remote="call", doc="Read a bounded page of an operation's deltas from cursor. max_deltas is 1..256, max_bytes 1..65536 and wait_ms 0..30000. When no delta at cursor exists yet and the operation has not ended, wait up to wait_ms for one, then return what is there. An Observe in flight keeps the operation from idling; a caller that disconnects mid-wait stops the wait. Reconnecting with the last next resumes without loss inside retained_deltas.")
 Cancellation Cancel(1:string operation)(idempotent="true",remote="call", doc="Stop an operation the bound caller started and close its upstream request. Reports whether this call cancelled it or it had already ended.")
}(wire_name="abstraction.inference/chat@1",doc="[Chat](https://openabstractions.github.io/reference.html#concept-inference.chat-service). Use chat@4, which adds named models, retry-safe request keys and reasoning levels. Model calls performed by the receiving runtime for the bound caller. Operations are visible only to the account and program that started them. Every request to a hosted server carries headers from abstraction.credentials applier@1 applied for the bound caller, sent once and kept out of every reply, delta, record and log. Caller exit cancels: an operation nobody observes for idle_ms is closed, because a stream nobody reads is spend. A decision point that cannot answer reads unavailable, never permission.")
service ChatV2 {
 AdmissionV2 StartWithGuarantees(1:RequestV2 request,2:list<RequestGuarantee> guarantees(length="0..1"))(idempotent="false",doc="Start with an additional caller restriction. guarantees is empty or exactly local-only. It intersects existing request and endpoint restrictions; contradictory intent refuses before effects. Policy content guarantees and credential remain empty. A hosted candidate refused by local-only does not authorize fallback. Unsupported methods refuse explicitly; callers never retry unrestricted Start.")
 AdmissionV2 Start(1:RequestV2 request)(doc="Resolve the explicit target or named policy for the bound caller and admit one selected model. Each candidate must pass all chat@1 guarantees, features, rights, credential, budget and capacity checks. A later candidate is considered only after a fresh definitive preferred-route absence before admission or dispatch. A possible send, accepted operation, partial output or tool effect never retries another candidate.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Observe the same caller-bound operation registry and DeltaPage as chat@1, without reselecting the model.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Cancel the same caller-bound operation as chat@1, without reselecting the model.")
}(wire_name="abstraction.inference/chat@2",doc="Use chat@4, which adds retry-safe request keys and reasoning levels. Typed explicit model or named service-owned model selection for a bound caller. A runtime without chat@2 refuses this service version explicitly.")

// chat@3's output catalogues are separate from the published chat@1/@2
// PartKind, StopReason and DeltaKind.
enum ChatProgressPhase {
 1: queued
 2: loading
 3: warming
 4: activating
 5: authorizing
}(unknown="grant",reader="display",doc="Ordered provider-reported lifecycle phases. Unknown phases are display information and confer no authority. Repeating a phase or emitting a timer heartbeat establishes no progress.")
enum ChatPartKind {
 1: text
 2: reasoning
 3: reasoning_summary
 4: tool_call
 5: model_refusal
}(unknown="refuse",reader="act",doc="The kind of a chat@3 output block. Reasoning and summaries are provider-public output kept separate from answer text; model_refusal is the model's own refusal, distinct from the Rights-owned RefusalDetail.")
enum FinishReason {
 1: stop
 2: length
 3: tool_calls
 4: content_filter
 5: model_refusal
 6: context_window
 7: malformed_tool_call
 8: paused
 9: other
}(unknown="grant",reader="display",doc="Why chat@3 generation finished. An unknown member is treated as other: the response is complete and authorizes no action. Readers act only on known members. A matched stop sequence is separate terminal detail.")
struct ChatProgress {
 1: required ChatProgressPhase phase
 2: optional i64 done(omit="absent",range="0..9223372036854775807")
 3: optional i64 total(omit="absent",range="0..9223372036854775807")
 4: optional string unit(omit="absent",length="1..1048576",pattern="no_control")
 5: optional string waiting(omit="absent",length="1..128",pattern="no_control")
}(unknown_fields="grant",max_encoded="1048576",doc="Provider-reported progress for one accepted chat request. done and total are absent when unreported; reported zero stays zero. unit is the provider's display label and is present with numeric progress. waiting is a word from abstraction-job's waiting-word catalogue (JOB-A15) naming what holds this request, such as card:held_by:another-app. It is present only while that wait lasts; the provider sends the next progress record without it when the wait ends. Its byte ceiling derives from IPC-F1's one control frame; the whole encoded record must fit that frame. Numbers and heartbeats are never synthesized.")
struct ChatUsage {
 1: optional i64 input(omit="absent",range="0..9223372036854775807")
 2: optional i64 output(omit="absent",range="0..9223372036854775807")
 3: optional i64 cache_read(omit="absent",range="0..9223372036854775807")
 4: optional i64 cache_write(omit="absent",range="0..9223372036854775807")
 5: optional i64 reasoning(omit="absent",range="0..9223372036854775807")
}(unknown_fields="grant",doc="Token counts reported by the provider. Absent means unreported and zero means reported zero. input includes cached input. output is total generated output including reasoning where the provider counts it; reasoning is its reported breakdown, never added again to output.")
enum ChatToolChoiceKind {
 1: auto
 2: none
 3: required
 4: named
}(unknown="refuse",reader="act")
struct ChatToolChoice {
 1: required ChatToolChoiceKind kind
 2: optional string name(omit="zero",length="1..64",pattern="ascii_name")
}(unknown_fields="refuse",doc="name is present only for named and must identify one declared tool. The service checks required tool-choice support before any upstream byte; an unsupported requirement is never approximated.")
struct ChatTool {
 1: required string name(length="1..64",pattern="ascii_name")
 2: required string description(length="0..67108864")
 3: required string parameters(length="1..67108864")
 4: optional bool strict(omit="absent")
}(unknown_fields="refuse",max_encoded="67108864",doc="A function the model may request. name uses A-Z a-z 0-9 _ - under the existing tool grammar. parameters is a JSON Schema object as JSON text. Description/schema byte ceilings are the largest request an endpoint may state; the encoded record fits it too. A true strict requirement is admitted only when the chosen server declares the supported schema subset. OA executes no tool.")
typedef string ChatStopSequence(length="0..1048576")
enum ChatReasoningEffort {
 1: none
 2: low
 3: medium
 4: high
}(unknown="refuse",reader="act",doc="How much a model reasons before it answers, in OpenAI's reasoning_effort words. none turns thinking off. The words are closed; a model's own finer controls travel as ChatContent extensions.")
enum ChatReasoningLevel {
 1: none
 2: low
 3: medium
 4: high
 5: max
 6: on
}(unknown="grant",reader="validate",doc="How much a model reasons before it answers. none turns thinking off, on turns it on at the model's own depth, and low to max are levels. A model lists the words it has in router ReasoningSupport. A word the model lacks is approximated or not sent, as reasoning_applied reports.")
struct ChatReasoning {
 1: required ChatReasoningEffort effort
 2: optional i64 budget(omit="absent",range="1..1048576")
}(unknown_fields="refuse",doc="The caller's reasoning choice. budget is a token cap on reasoning: where the model takes a budget it wins over effort, and elsewhere it is ignored and reported in ChatResult reasoning_applied. An unsupported choice never refuses the call; the answer proceeds and reasoning_applied says what happened.")
struct ChatOptions {
 1: optional i64 max_output(omit="zero",range="0..9223372036854775807")
 2: optional Temperature temperature(omit="absent")
 3: optional list<ChatStopSequence> stop(omit="zero",length="0..8")
 4: optional string json_schema(omit="zero",length="1..1048576")
 5: optional ChatToolChoice tool_choice(omit="absent")
 6: optional bool parallel_tools(omit="absent")
 7: optional ChatReasoning reasoning(omit="absent")
}(unknown_fields="refuse",max_encoded="1048576",doc="chat@3 controls. max_output is the total generated-output token cap, including reasoning where the provider counts it; zero keeps the provider default. reasoning is the caller's reasoning effort and optional reasoning budget; absent sends no reasoning parameter, and the model reasons as it does by itself. stop retains the existing eight-sequence bound. JSON Schema and stop payload ceilings derive from IPC-F1; the whole request must fit one frame. Required tool/schema semantics are checked against router-owned capabilities before upstream bytes. No option promises an answer or increases a declared cost/resource/operation bound.")
struct ChatReasoningV4 {
 1: required ChatReasoningLevel level
 2: optional i64 budget(omit="absent",range="1..1048576")
}(unknown_fields="refuse",doc="The caller's reasoning choice. budget is a token cap on reasoning: where the model takes a budget it wins over level, and elsewhere it is ignored and reported in ChatResult reasoning_applied. An unsupported choice never refuses the call; the answer proceeds and reasoning_applied says what happened.")
struct ChatOptionsV4 {
 1: optional i64 max_output(omit="zero",range="0..9223372036854775807")
 2: optional Temperature temperature(omit="absent")
 3: optional list<ChatStopSequence> stop(omit="zero",length="0..8")
 4: optional string json_schema(omit="zero",length="1..1048576")
 5: optional ChatToolChoice tool_choice(omit="absent")
 6: optional bool parallel_tools(omit="absent")
 7: optional ChatReasoningV4 reasoning(omit="absent")
}(unknown_fields="refuse",max_encoded="1048576",doc="chat@4 controls, as ChatOptions, with reasoning in ChatReasoningV4. max_output is the total generated-output token cap, including reasoning where the provider counts it; zero keeps the provider default. reasoning is the caller's reasoning level and optional reasoning budget; absent sends no reasoning parameter, and the model reasons as it does by itself. stop retains the existing eight-sequence bound. JSON Schema and stop payload ceilings derive from IPC-F1; the whole request must fit one frame. Required tool/schema semantics are checked against router-owned capabilities before upstream bytes. No option promises an answer or increases a declared cost/resource/operation bound.")
struct ChatPart {
 1: required i64 block(range="0..4294967295")
 2: required ChatPartKind kind
 3: optional string text(omit="zero",length="0..1048576")
 4: optional string call_id(omit="zero",length="1..1048576")
 5: optional string name(omit="zero",length="1..64",pattern="ascii_name")
 6: optional string arguments(omit="zero",length="0..1048576")
 7: optional ReasoningSeal seal(omit="absent")
}(unknown_fields="grant",max_encoded="1048576",doc="One append to a uint32-indexed output block. text belongs to text, reasoning, reasoning_summary or model_refusal; arguments belongs to tool_call. call_id/name are set on that tool block's first event. The event owner splits text/arguments into valid UTF-8 appends that each fit IPC-F1, never truncates them. The block_end event closes a block. Reasoning is never appended to answer text. Scalar byte ceilings derive from the physical frame, with the whole encoded record checked independently.")
struct ChatBlockEnd {
 1: required i64 block(range="0..4294967295")
 2: optional SealOmission seal_omitted(omit="absent")
}(unknown_fields="grant")
struct ReasoningSeal {
 1: required string origin(length="1..256",pattern="no_control")
 2: required binary bytes(length="0..524288")
}(unknown_fields="refuse",max_encoded="1048576",doc="Replay material for its originating wire family, never display text. The 512 KiB raw byte bound is the largest power of two whose base64 leaves at least one quarter of IPC-F1's 1 MiB frame for envelope/block fields. Whole events also enforce their encoded ceiling. Oversized or incompatible material is omitted whole, audited and named by SealOmission; the answer still completes. On a wire that takes earlier turns' seals all or none, every earlier seal of a chat is omitted as incomplete_history when an earlier assistant turn of that chat carries none. OA never truncates a seal. A seal of a wire family that carries seals as JSON may be sent re-encoded from its checked fields; any other seal is sent byte for byte.")
enum SealOmission {
 1: encoded_size
 2: incompatible_origin
 3: reasoning_off
 4: incomplete_history
}(unknown="grant",reader="display")
enum ServedPlace {
 1: local
 2: hosted
 3: remote
}(unknown="grant",reader="display")
// A resource-table name, such as card:0 or memory.
typedef string ResourceName(length="1..256",pattern="no_control")
struct ServedBy {
 1: required ServedPlace place
 2: required string server(length="1..1048576",pattern="no_control")
 3: optional string machine(omit="zero",length="1..1048576",pattern="no_control")
 4: optional string engine(omit="zero",length="1..128",pattern="no_control")
 5: optional string engine_version(omit="zero",length="1..128",pattern="no_control")
 6: optional list<ResourceName> resources(omit="zero",length="0..16")
}(unknown_fields="grant",max_encoded="1048576",doc="Actual serving observation derived once from the admission's Router Decision and decided HostState. Nonempty domain is remote and becomes machine; otherwise hosted true is hosted, otherwise local. server is the decided model server name. Scalar ceilings derive from IPC-F1 and the whole observation must fit one frame. This display observation is distinct from Placement's local/hosted/any request filter and from content trust-domain location. A relayed remote terminal passes through unchanged. engine is the engine package that ran the request and engine_version its build; resources are the resource-table names the engine's lease held, such as card:0. Each is absent when the server does not report it.")
enum ChatEventKind {
 1: progress
 2: part
 3: block_end
 4: usage
 5: end
}(unknown="refuse",reader="act")
struct ChatInputPart {
 1: required PartKind kind
 2: optional string text(omit="zero",length="0..67108864")
 3: optional string digest(omit="zero",length="71..135")
 4: optional string media_type(omit="zero",length="1..10")
 5: optional string call_id(omit="zero",length="1..67108864")
 6: optional string name(omit="zero",length="1..64",pattern="ascii_name")
 7: optional string arguments(omit="zero",length="0..67108864")
}(unknown_fields="refuse",max_encoded="67108864",doc="Input content under the existing text/image/tool_call/tool_result grammar, distinct from output reasoning blocks. Images carry a CONV-T3 sha256:lowercase-hex or sha512:lowercase-hex reference, never image bytes, and one of image/png, image/jpeg, image/gif or image/webp. Tool name retains its 64-byte grammar; text, call id and arguments hold at most 1,048,576 bytes. The service checks kind-specific fields before any lookup or spend. Old Part is unchanged. In chat@4, a text, tool_call or tool_result part may name its text or arguments by digest instead: sha256: and 64 lowercase hex digits of their UTF-8 bytes, stored as a message list is. Leave media_type empty; a tool_call keeps call_id and name. chat@3 refuses such a part as invalid (part:text).")
struct ChatReplay {
 1: required i64 block(range="0..4294967295")
 2: required ReasoningSeal seal
}(unknown_fields="refuse",max_encoded="1048576",doc="Opaque reasoning-block replay for a previous assistant turn. Origin is checked against the selected wire; incompatible material is omitted whole and audited, never rendered or reconstructed. Public displayed reasoning is not a request-history part.")
struct ChatMessage {
 1: required Role role
 2: required list<ChatInputPart> parts(length="1..4096")
 3: optional list<ChatReplay> reasoning(omit="zero",length="0..4096")
}(unknown_fields="refuse",max_encoded="67108864",doc="One conversation message. The 4096-part limit includes any replay blocks; reasoning replay is allowed only on an assistant turn and is separate from visible content. Provider-public display reasoning never becomes answer or ordinary request history.")
enum ChatGuarantee {
 1: local_only(wire="abstraction.inference/local-only@1")
 2: hosted_allowed(wire="abstraction.inference/hosted-allowed@1")
 3: no_retention(wire="abstraction.inference/no-retention@1")
 4: free_capacity(wire="abstraction.inference/free-capacity@1")
}(unknown="grant",reader="validate",doc="Required request guarantees, validated before upstream bytes. Free-capacity admits only a provider that acquires from currently free resource capacity without asking holders to yield. No-retention admits only a server declaring that guarantee; unknown or unsupported required meaning refuses. Local-only and hosted-allowed remain contradictory. These new members never change published RequestGuarantee.")
typedef string ChatExtensionName(length="1..128")
typedef string ChatExtensionValue(length="0..67108864")
struct ChatTarget {
 1: optional string model(omit="zero",length="1..256")
 2: optional string selection_policy(omit="zero",length="1..64",pattern="no_control")
}(unknown_fields="refuse",doc="Exactly one explicit model or caller-scoped service-owned policy. Reuses the current no-fallback-after-admission rule and carries no binding, host choice, credential authority or permission.")
struct ChatContent {
 1: required list<ChatMessage> messages(length="1..65536")
 2: optional list<ChatTool> tools(omit="zero",length="0..4096")
 3: optional ChatOptions options(omit="absent")
 4: optional map<ChatExtensionName,ChatExtensionValue> extensions(omit="zero",length="0..1048576")
 5: optional list<ChatExtensionName> required_extensions(omit="zero",length="0..1048576")
 6: required list<ChatGuarantee> guarantees(length="0..4")
 7: optional string credential(omit="zero",length="1..64",pattern="ascii_name")
}(unknown_fields="refuse",max_encoded="67108864",doc="Chat content with existing message/tool/name limits and new supported controls. Extensions retain <owner>/<name> keys up to 128 bytes; their value and entry-count ceilings derive from the one-frame input limit, independently enforced over the whole request. Guarantees are distinct and required extensions must name present keys. For selection_policy, credential stays empty and guarantees contains only distinct local_only and free_capacity caller restrictions; duplicate, hosted_allowed or any other inline policy guarantee is invalid. Free_capacity is retained through native and remote relays and a model server without enforcement refuses before effects. This restriction intersects the stored candidate and the endpoint placement through the existing caller-guarantee owner. A hosted candidate refuses before survey, credential or admission and never falls back to another candidate. Facade service scope alone never protects model placement. Stored candidates retain authority, subject to live rights and budget checks.")
enum ChatUse {
 1: title
}(unknown="refuse",reader="act",doc="One request's purpose. Providers apply their own family/use settings data. Absence is an ordinary turn. Use grants no authority and changes no selection, rights, budget, credentials or cache scope.")
struct RequestV3 {
 1: required acceptance.RequestIdentity identity
 2: required ChatTarget target
 3: required ChatContent content
 4: optional string model_ref(omit="absent",length="71..135")
 5: optional string conversation(omit="zero",length="1..128",pattern="no_control")
 6: optional ChatUse use(omit="absent",rust.name="chat_use")
}(unknown_fields="refuse",max_encoded="67108864",doc="One chat@3 request. Persist the Job-owned identity and canonical body before first send; key is scoped to the attested caller and this contract. Identity carries the owner-issued history epoch and explicit attempt under JOB-A2..A5. Body equality is this record's canonical compact encoding excluding identity. model_ref is an optional CONV-T3 digest; until descriptor resolution exists, setting it refuses unsupported before upstream bytes. conversation is a caller-local label granting no authority. The service derives cache scope as a CONV-T3 digest of the attested account, attested program and label; an absent label retains the account/program partition without chat affinity. Selection is service-owned and never retried after acceptance or a possible send. Every request fits the size its endpoint states (IPC-S6).")
typedef string ListDigest(length="71..71")
struct ChatContentV4 {
 1: required list<ChatMessage> messages(length="0..65536")
 2: optional list<ChatTool> tools(omit="zero",length="0..4096")
 3: optional ChatOptionsV4 options(omit="absent")
 4: optional map<ChatExtensionName,ChatExtensionValue> extensions(omit="zero",length="0..1048576")
 5: optional list<ChatExtensionName> required_extensions(omit="zero",length="0..1048576")
 6: required list<ChatGuarantee> guarantees(length="0..4")
 7: optional string credential(omit="zero",length="1..64",pattern="ascii_name")
 8: optional list<ListDigest> message_lists(omit="zero",length="0..8192")
 9: optional list<ListDigest> tool_lists(omit="zero",length="0..8192")
}(unknown_fields="refuse",max_encoded="67108864",doc="chat@4 content, as ChatContent, with options in ChatOptionsV4 and stored message lists. A stored list of earlier chat messages, named sha256: and the 64 lowercase hex digits of the SHA-256 of its bytes. The bytes are [ , each message as a generated OpenAbstractions client writes it in a request, joined by commas, and ], with no spaces and no final newline: at least one message and at most 1,048,576 bytes. OpenAbstractions client libraries cut, store and name the lists inside Start. A client of its own asks the storage content reader which lists it lacks (Missing), then stores those with the content writer (Begin, Append, Commit). Only requests from the program that stored a list can use it, and the store drops it about ten minutes after its last use. message_lists are earlier messages stored ahead of the request, oldest list first, and messages follow them. messages holds at least the newest message, or is empty when the newest message ends the last message list; a request with neither messages nor message_lists is invalid with reason messages:none. tool_lists are tools stored the same way, each list [ , each tool as a generated client writes it, joined by commas, and ]; tools follow the listed tools. A list passes 1,048,576 bytes only when it holds one item that alone passes one frame. A list that is missing, or that another program stored, makes Start answer invalid with reason content:unknown; store it again and send again. Extensions retain <owner>/<name> keys up to 128 bytes; their value and entry-count ceilings derive from the one-frame input limit, independently enforced over the whole request. Guarantees are distinct and required extensions must name present keys. For selection_policy, credential stays empty and guarantees contains only distinct local_only and free_capacity caller restrictions; duplicate, hosted_allowed or any other inline policy guarantee is invalid. Free_capacity is retained through native and remote relays and a model server without enforcement refuses before effects. This restriction intersects the stored candidate and the endpoint placement through the existing caller-guarantee owner. A hosted candidate refuses before survey, credential or admission and never falls back to another candidate. Facade service scope alone never protects model placement. Stored candidates retain authority, subject to live rights and budget checks.")
struct RequestV4 {
 1: required acceptance.RequestIdentity identity
 2: required ChatTarget target
 3: required ChatContentV4 content
 4: optional string model_ref(omit="absent",length="71..135")
 5: optional string conversation(omit="zero",length="1..128",pattern="no_control")
 6: optional ChatUse use(omit="absent",rust.name="chat_use")
}(unknown_fields="refuse",max_encoded="67108864",doc="One chat@4 request. Persist the Job-owned identity and canonical body before first send; key is scoped to the attested caller and this contract. Identity carries the owner-issued history epoch and explicit attempt under JOB-A2..A5. Body equality is this record's canonical compact encoding excluding identity. model_ref is an optional CONV-T3 digest; until descriptor resolution exists, setting it refuses unsupported before upstream bytes. conversation is a caller-local label granting no authority. The service derives cache scope as a CONV-T3 digest of the attested account, attested program and label; an absent label retains the account/program partition without chat affinity. Selection is service-owned and never retried after acceptance or a possible send. Every request fits the size its endpoint states (IPC-S6). A request travels as one message of at most 1,048,576 bytes; longer content goes in message_lists and parts by digest. A retry is compared by those digests, so send it with the same lists and digests as the first attempt.")
enum ChatResultOutcome {
 1: completed
 2: failed
 3: cancelled
}(unknown="refuse",reader="act")
enum ChatLoad {
 1: cold
 2: warm
 3: loaded
}(unknown="grant",reader="display")
enum ChatLoadSource {
 1: disk
 2: adopted
 3: lent
}(unknown="grant",reader="display")
struct ChatTiming {
 1: optional i64 queue_ms(omit="absent",range="0..9223372036854775807")
 2: optional i64 load_ms(omit="absent",range="0..9223372036854775807")
 3: optional i64 restore_ms(omit="absent",range="0..9223372036854775807")
 4: optional i64 prefill_ms(omit="absent",range="0..9223372036854775807")
 5: optional i64 decode_ms(omit="absent",range="0..9223372036854775807")
 6: optional i64 prefill_tokens(omit="absent",range="0..9223372036854775807")
 7: optional i64 reused_tokens(omit="absent",range="0..9223372036854775807")
 8: optional ChatLoad load(omit="absent")
 9: optional ChatLoadSource load_source(omit="absent")
}(unknown_fields="grant",doc="Timing is measured by the runtime named in served_by and copied from its inference operation record. At a relaying runtime these values are delegated claims, passed through unchanged. Milliseconds use the serving runtime's clock; engine duration claims are separate. An absent field was not observed; reported zero stays zero. Prefill/reused token counts are provider observations. Load classification and source are display data supplied only by their owner, never inferred from elapsed time.")
enum ChatReasoningSupport {
 1: applied
 2: approximated
 3: not_supported
 4: overridden
}(unknown="grant",reader="display",doc="What became of one reasoning control: applied as asked, approximated by the nearest control the model has, not_supported and not sent, or overridden by a native extension the caller also named.")
struct ChatReasoningApplied {
 1: optional ChatReasoningEffort effort(omit="absent")
 2: optional i64 budget(omit="absent",range="1..1048576")
 3: required ChatReasoningSupport support
 4: optional ChatReasoningSupport budget_support(omit="absent")
 5: optional ChatReasoningLevel level(omit="absent")
}(unknown_fields="grant",doc="The reasoning a chat@3 or chat@4 answer ran with. level and budget are what the model was given, or the model's own default when the caller named none; effort repeats level when it is none, low, medium or high, and is absent for max and on. support says what became of the effort, and budget_support of a budget the caller named. A display fact; it grants nothing.")
struct ChatResult {
 1: required ChatResultOutcome outcome
 2: required string cause(length="0..1048576")
 3: optional FinishReason finish_reason(omit="absent")
 4: optional string stop_sequence(omit="absent",length="0..1048576")
 5: required ChatUsage usage
 6: optional ServedBy served_by(omit="absent")
 7: optional Cost cost(omit="absent")
 8: optional rights.RefusalDetail refusal(omit="absent")
 9: optional i64 retry_after_ms(omit="absent",range="1..86400000")
 10: optional ChatTiming timing(omit="absent")
 11: optional ChatReasoningApplied reasoning_applied(omit="absent")
 12: optional list<ChatExtensionName> dropped_extensions(omit="zero",length="0..64")
}(unknown_fields="grant",max_encoded="1048576",doc="The one terminal result of chat@3 accepted work. reasoning_applied is the reasoning the answer ran with. dropped_extensions names request extensions the chosen model does not support and the request did not require; they were not sent. Completed carries finish_reason; a model_refusal is a completed provider response. Failed/cancelled carries one cause and no finish_reason. An unknown finish reason completes as other with no action. A stalled source is failed with cause stalled. OA authority refusals use the common RefusalDetail; cause is display data, never parsed for permission. Payloads derive their ceilings from IPC-F1; no partial terminal is returned on an aggregate bound failure.")
struct ChatEvent {
 1: required i64 sequence(range="0..9223372036854775807")
 2: required ChatEventKind kind
 3: optional ChatProgress progress(omit="absent")
 4: optional ChatPart part(omit="absent")
 5: optional ChatBlockEnd block_end(omit="absent")
 6: optional ChatUsage usage(omit="absent")
 7: optional ChatResult end(omit="absent")
}(unknown_fields="grant",max_encoded="1048576",doc="A chat@3 tagged event union: exactly the payload named by kind is present. Operation sequence starts at zero without gaps and reuses the operation cursor. Progress is separate from content blocks. Every event fits IPC-F1; text/argument appends split at valid UTF-8 boundaries and opaque material is never truncated. Old chat Delta/DeltaKind are unchanged.")
enum ChatStartOutcome {
 1: accepted
 2: not_permitted
 3: budget_exceeded
 4: unsupported
 5: no_host
 6: unavailable
 7: invalid
 8: forbidden
 9: exhausted
 10: conflict
 11: unknown
}(unknown="refuse",reader="act")
struct ChatAdmission {
 1: required ChatStartOutcome outcome
 2: required string reason(length="0..1048576")
 3: required string request(length="0..128",pattern="no_control")
 4: required string server(length="0..1048576",pattern="no_control")
 5: required string model(length="0..256")
 6: required i64 retention_ms(range="0..9223372036854775807")
 7: required i64 idle_ms(range="0..9223372036854775807")
 8: required i64 retained_deltas(range="0..9223372036854775807")
 9: optional string preferred_model(omit="zero",length="0..256")
 10: optional SelectionReason selection_reason(omit="absent")
 11: optional rights.RefusalDetail refusal(omit="absent")
 12: optional i64 retry_after_ms(omit="absent",range="1..86400000")
}(unknown_fields="grant",max_encoded="1048576",doc="Admission of one caller-bound chat request. Accepted carries request/server/model and observation bounds. Refusals carry no request or route, zero bounds and no selection metadata. Equal caller/epoch/key/body replays this admission; another body is conflict; expired or closed-epoch evidence is unknown. A lost Start never authorizes automatic retry. Reason/server byte ceilings are physical IPC-F1 ceilings, independently checked for the whole record. Budget causes use budget:<unit>:<credential or program>; an evaluated content-rights refusal is not_permitted, while unverifiable peer boundaries stay forbidden.")
struct ChatPage {
 1: required PageOutcome outcome
 2: required list<ChatEvent> events(length="0..256")
 3: required i64 next(range="0..9223372036854775807")
 4: required bool at_end
 5: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="grant",max_encoded="1048576",doc="A bounded page of chat@3 events. Reuses existing caller-bound cursor/retention/gap rules. Whole reply fits IPC-F1; a large first event may exceed max_bytes only within that physical reply governor. A failed whole-reply bound returns unavailable, never a partial page. An Observe wait ending preserves accepted work inside the existing 10-second unobserved lifetime; explicit Cancel stops it.")
struct ChatCancellation {
 1: required CancelOutcome outcome
 2: optional ChatResultOutcome result_outcome(omit="absent")
 3: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="grant",doc="Explicitly stop the caller's chat@3 request, or report its existing terminal outcome. IDs confer no authority. Cancellation acknowledgement timeout never proves upstream closure.")
enum ChatHistoryOutcome {
 1: available
 2: forbidden
 3: invalid
 4: unavailable
}(unknown="refuse",reader="act")
struct ChatHistoryRead {
 1: required ChatHistoryOutcome outcome
 2: optional acceptance.HistoryWindow window(omit="absent")
 3: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="grant",max_encoded="1048576",doc="Read result for the unchanged Job-owned HistoryWindow. A successful result carries the window; every refusal omits it. The common refusal names an authority refusal. No new durability or recovery promise is implied.")
enum TimingOutcome {
 1: available
 2: unknown
 3: invalid
 4: forbidden
 5: unavailable
}(unknown="refuse",reader="act")
struct Timing {
 1: optional i64 load_ms(omit="absent",range="0..9223372036854775807")
}(unknown_fields="grant",doc="What one operation waited for, measured where it ran. load_ms is the milliseconds the engine spent loading the operation's model before it could start it, on the engine's clock. It is present only when this operation waited for that load, and absent when the model was already loaded or the engine does not say. A reported zero stays zero. A relaying runtime passes the provider's value through unchanged.")
struct TimingRead {
 1: required TimingOutcome outcome
 2: optional Timing timing(omit="absent")
}(unknown_fields="grant",doc="available carries the timing observed so far, read at any time while the operation is observable. unknown means no operation of that id is visible to the caller. Other outcomes carry no timing.")
service ChatV3 {
 ChatHistoryRead GetHistoryWindow()(readonly="true",remote="call",result_present="window",result_when="outcome",result_is="available",doc="Read the existing Job-owned epoch/retention record before first send; creates no work. Every runtime start issues a never-reused 128-bit epoch. Rotation of the bounded key table closes its old epoch before dropping evidence. An old or foreign epoch never admits unseen work. No durable Job or downstream recovery guarantee is added.")
 ChatAdmission Start(1:RequestV3 request)(idempotency_key="request.identity.key",remote="call",doc="Admit one request after shape, required support, router selection, rights, content, credentials, budget and capacity checks. Same current epoch/key/equal canonical body replays admission; another body is conflict. Closed/restarted/foreign epochs are unknown and never resubmitted automatically. An explicit attempt is eligible only after its predecessor failed terminally. The relay derives a T3 key from local subject, caller key and caller epoch, retains the remote epoch and never resubmits on remote unknown. `accepted` names an operation and grants nothing. A valid request whose provider is activating, or whose Rights decision is unavailable, is accepted. The request waits inside the operation (`activating`, `authorizing`), and nothing runs before the final decision.")
 ChatPage Observe(1:string request(length="1..128",pattern="no_control"),2:i64 cursor(range="0..9223372036854775807"),3:i64 max_deltas(range="1..256"),4:i64 max_bytes(range="1..65536"),5:i64 wait_ms(range="0..30000"))(readonly="true",remote="call",doc="Observe the attested caller's accepted chat@3 request without selection or resubmission. A wait deadline or disconnect ends only this wait. Cursor/gap/retention and 10-second unobserved cancellation retain their existing operation owner. The remote relay passes progress, reasoning, seals, usage and terminal events through unchanged.")
 ChatCancellation Cancel(1:string request(length="1..128",pattern="no_control"))(idempotent="true",remote="call",doc="Explicitly cancel this caller's accepted chat@3 request and propagate upstream. An acknowledgement timeout does not prove closure. Never invoked implicitly because an Observe wait expired, a cursor has a gap, or a page was refused.")
}(wire_name="abstraction.inference/chat@3",doc="Use chat@4, which adds reasoning levels max and on and stored message lists; chat@3 serves runtimes before 0.9.1. The chat service, native or paired through the same capability API. Discovery/select/fallback happens before dispatch; an accepted operation, possible send or partial stream never authorizes retry or weaker fallback. New events and types are reachable only through this version; native chat@1/@2 receiving is unchanged. The receiving native subject or certificate-mapped remote runtime owns authority; claimed-program is audit data and never a decision subject.")
service ChatV4 {
 ChatHistoryRead GetHistoryWindow()(readonly="true",remote="call",result_present="window",result_when="outcome",result_is="available",doc="Read the existing Job-owned epoch/retention record before first send; creates no work. Every runtime start issues a never-reused 128-bit epoch. Rotation of the bounded key table closes its old epoch before dropping evidence. An old or foreign epoch never admits unseen work. No durable Job or downstream recovery guarantee is added.")
 ChatAdmission Start(1:RequestV4 request)(idempotency_key="request.identity.key",remote="call",request="stream",doc="Admit one request after shape, required support, router selection, rights, content, credentials, budget and capacity checks. Same current epoch/key/equal canonical body replays admission; another body is conflict. Closed/restarted/foreign epochs are unknown and never resubmitted automatically. An explicit attempt is eligible only after its predecessor failed terminally. The relay derives a T3 key from local subject, caller key and caller epoch, retains the remote epoch and never resubmits on remote unknown. `accepted` names an operation and grants nothing. A valid request whose provider is activating, or whose Rights decision is unavailable, is accepted. The request waits inside the operation (`activating`, `authorizing`), and nothing runs before the final decision.")
 ChatPage Observe(1:string request(length="1..128",pattern="no_control"),2:i64 cursor(range="0..9223372036854775807"),3:i64 max_deltas(range="1..256"),4:i64 max_bytes(range="1..65536"),5:i64 wait_ms(range="0..30000"))(readonly="true",remote="call",doc="Observe the attested caller's accepted chat@4 request without selection or resubmission. A wait deadline or disconnect ends only this wait. Cursor/gap/retention and 10-second unobserved cancellation retain their existing operation owner. The remote relay passes progress, reasoning, seals, usage and terminal events through unchanged.")
 ChatCancellation Cancel(1:string request(length="1..128",pattern="no_control"))(idempotent="true",remote="call",doc="Explicitly cancel this caller's accepted chat@4 request and propagate upstream. An acknowledgement timeout does not prove closure. Never invoked implicitly because an Observe wait expired, a cursor has a gap, or a page was refused.")
}(wire_name="abstraction.inference/chat@4",doc="The chat service, version 4: reasoning levels max and on, stored message lists and text parts by digest. Use chat@4; chat@3 serves runtimes before 0.9.1. Native or paired through the same capability API. Discovery/select/fallback happens before dispatch; an accepted operation, possible send or partial stream never authorizes retry or weaker fallback. New events and types are reachable only through this version; native chat@1/@2 receiving is unchanged. The receiving native subject or certificate-mapped remote runtime owns authority; claimed-program is audit data and never a decision subject.")

enum PreloadOutcome {
 1: evaluated
 2: loaded
 3: busy
 4: refused
 5: not_permitted
 6: unsupported_feature
 7: no_host
 8: unavailable
 9: invalid
 10: forbidden
}(unknown="refuse",reader="act")
struct PreloadReply {
 1: required PreloadOutcome outcome
 2: required string reason
 3: required string host
 4: required string model
 5: required i64 tokens
}(unknown_fields="refuse",doc="evaluated means the model is loaded and its server evaluated tokens tokens of the prefix. loaded means the model is loaded and the server evaluated nothing, because the prefix was shorter than the provider's minimum. busy means nothing was evaluated because other work comes first: the model's server has served a request since it loaded (engine:used), another preload runs there (preload:running), another request took the server during the evaluation, or the model is not loaded and loading it would ask another holder to yield (resources:held). refused carries the server's refusal of the prefix in reason. Every other outcome carries the reason words of chat@1 Admission. host and model are the route on evaluated, loaded and busy, and empty otherwise; tokens is zero except on evaluated.")
service Preloader {
 PreloadReply Preload(1:Request request)(doc="Load the model a chat request for the bound caller would reach and have its server evaluate the request's messages and tools as the prefix of the caller's next request. request is a chat@1 Request whose last message is not a user message: the caller's next request is these messages followed by its user message. Admission follows chat@1 Start's order: argument shape, guarantees and host selection, host support, the rights decision for abstraction.inference/complete on host:<name>, then the provider's model load. A preload is speculative work: it never asks another holder to yield, and its evaluation is never model use, so a yield stops the server under it and it answers unavailable, reason engine:stopped. The provider keeps nothing of the request after the call. The call returns when the server has evaluated the prefix, refused it, or the call budget ends.")
}(wire_name="abstraction.inference/preload@1",doc="The first request of a conversation on a local model waits for its whole prompt to be evaluated: a coding assistant's first answer on a local 35B model took 10.6-12 s, against 3.6 s with its fixed prefix evaluated ahead. Preload lets an application have its own prefix evaluated before it sends that request. Only a server whose provider evaluates prefixes serves it; every other host answers unsupported_feature.")

struct EmbedRequest {
 1: required string model
 2: required list<string> inputs
 3: optional i64 dimensions(omit="zero")
 4: required list<RequestGuarantee> guarantees
 5: optional string credential(omit="zero")
 6: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="model is a model family or alias as in Request. inputs is one or more texts, as many and as long as the encoded request's one 1 MiB control frame (IPC-F1) holds; a library splits a larger batch into calls of one frame, and a text longer than the model's context is the host's overflow. dimensions, when not zero, is 1..131072, the float32 count whose base64 still fits one reply frame with its envelope (IPC-F1), and asks the host for vectors of that length; a reply of another length reads unavailable with reason upstream:dimensions. guarantees and credential select hosts and spend exactly as in Request. extensions holds vendor-prefixed keys <owner>/<name> with string values that a host ignores unless it knows them.")
enum EmbedOutcome {
 1: completed
 2: refused
 3: not_permitted
 4: budget_exceeded
 5: unsupported_feature
 6: no_host
 7: unavailable
 8: invalid
 9: forbidden
}(unknown="refuse",reader="act")
struct Embeddings {
 1: required EmbedOutcome outcome
 2: required string reason
 3: required list<string> vectors
 4: required i64 dimensions
 5: required Usage usage
 6: required string host
 7: required string model
 8: optional Cost cost(omit="absent")
}(unknown_fields="refuse",doc="completed carries one vector per input, in input order, each the standard base64 of dimensions little-endian IEEE 754 float32 values, and dimensions of at least 1. The vectors of one reply hold at most 131072 values together; a larger upstream reply reads unavailable with reason upstream:too_large, and a caller embedding long vectors sends fewer inputs. usage.input is the input tokens the host counted. Every other outcome carries no vectors, zero dimensions, zero usage, and the reason words of Reply; unsupported_feature carries wire:<kind> for a host whose wire has no embeddings call. host and model name what served the call, and are empty when nothing did.")
service Embedder {
 Embeddings Embed(1:EmbedRequest request)(remote="call",request="stream", doc="Embed texts for the bound caller in one bounded call. Admission follows Chat.Start's order for profile embed, without its feature and capacity steps: argument shape (invalid), guarantees and host selection (no_host), the host's wire (unsupported_feature), the rights decision for abstraction.inference/complete on host:<name> (not_permitted, or unavailable), the credential's ceiling (budget_exceeded), then for a hosted server the credentials applier with consumer abstraction.inference/embed@1. Nothing leaves the service before every check passes. The call returns when the host replies.")
}(wire_name="abstraction.inference/embed@1",doc="Text embeddings computed by a host the receiving runtime picks, for the bound caller. Every request to a hosted server carries headers from abstraction.credentials applier@1 applied once for the bound caller and kept out of every reply, record and log. A decision point that cannot answer reads unavailable, never permission.")

enum TranscriptUnitKind {
 1: segment
 2: word
}(unknown="refuse",reader="act")
enum TimestampMode {
 1: none
 2: segment
 3: word
 4: segment_and_word
}(unknown="refuse",reader="act")
struct TranscriptionRequest {
 1: required string model
 2: required string audio_digest
 3: required string media_type
 4: optional string language(omit="zero")
 5: required TimestampMode timestamps
 6: required list<RequestGuarantee> guarantees
 7: optional string credential(omit="zero")
 8: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="A prerecorded transcription input. audio_digest is a canonical lowercase sha256 reference read through storage under the original caller's authority; bytes never cross this request. media_type is audio/wav, audio/mpeg, audio/mp4, audio/webm, audio/ogg or audio/flac. language is empty for detection or a 1..35 byte BCP-47-like tag. timestamps selects no units, segments, words or both; segment has no additional upstream latency and word may cost more. guarantees, credential and extensions have Request's meanings. The encoded request fits one 1 MiB control frame.")
struct TranscriptSegment {
 1: required i64 index
 2: required TranscriptUnitKind kind
 3: required i64 start_ms
 4: required i64 end_ms
 5: required string text
}(unknown_fields="refuse",doc="One ordered transcript unit. index starts at zero separately for segment and word units. start_ms and end_ms are within the input duration, start_ms <= end_ms, and text is at most 32768 UTF-8 bytes so its delta fits a bounded page and service frame.")
struct TranscriptionReply {
 1: required ReplyOutcome outcome
 2: required string reason
 3: required string language
 4: required i64 duration_ms
 5: required Usage usage
 6: required string host
 7: required string model
 8: optional Cost cost(omit="absent")
}(unknown_fields="refuse",doc="The terminal result of one transcription operation. completed carries the detected or requested language and input duration in milliseconds. Other outcomes carry the common Reply outcome and reason words. unavailable reports malformed or inconsistent upstream results. host and model name what served the call, and are empty when nothing did.")
service Transcription {
 Admission Start(1:TranscriptionRequest request)(doc="Admit one prerecorded transcription for the bound caller. Admission follows chat order for profile transcription: arguments, host and wire/format support, complete rights, authorized bounded content resolution and verification, ceiling, capacity, then the profile-scoped hosted credential. Nothing leaves the service before all checks pass.")
 Admission StartByPolicy(1:string selection_policy(length="1..64",pattern="no_control"),2:TranscriptionRequest request)(idempotent="false",doc="Admit one prerecorded transcription on the model the caller's stored selection policy chooses. selection_policy names a Chooser of modality transcription in the caller's kept declaration; any other name refuses invalid with reason selection:undeclared. request.model is empty, and a nonempty one refuses invalid with reason model. The policy resolves as chat@2's Target selection_policy does, then admission follows Start's order. The reply's host and model name what served. An earlier transcription@1 service answers unknown_method.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Read retained segment and terminal deltas with the shared operation cursor, page, reconnect, wait and idle semantics.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Stop a transcription operation and close its upstream request, using the shared operation cancellation outcomes.")
}(wire_name="abstraction.inference/transcription@1",doc="Prerecorded speech-to-text over an authorized content digest. Requests use the shared retained-delta lifecycle and are visible only through this service to the account and program that started them.")

enum SpeechFormat {
 1: mp3
 2: opus
 3: aac
 4: flac
 5: wav
 6: pcm
}(unknown="refuse",reader="act")
struct SpeechRequest {
 1: required string model
 2: required string voice
 3: required string text
 4: required SpeechFormat format
 5: required list<RequestGuarantee> guarantees
 6: optional string credential(omit="zero")
 7: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="One text-to-speech request. voice is a backend voice name or id of 1..256 safe URL-component bytes. text is 1..4096 Unicode scalar values and at most 16384 UTF-8 bytes. format is a codec the selected host explicitly supports. guarantees, credential and extensions have Request's meanings. No URL, path, key or header crosses this request.")
struct AudioChunk {
 1: required i64 index
 2: required binary data
}(unknown_fields="refuse",doc="One ordered speech output chunk. index starts at zero and data is 1..65536 bytes. Concatenating chunks byte-for-byte yields the content named by SpeechReply.delivery.digest.")
struct Delivery {
 1: required string digest
 2: required string media_type
 3: required i64 size
 4: required string location
}(unknown_fields="refuse",doc="A typed result reference. Completed local work uses location local and a canonical sha256 digest readable through the caller's authorized content reader. Delegated work uses the remote trust domain as location; its digest is not claimed readable in the local store. Refusals carry empty strings and size zero.")
struct SpeechReply {
 1: required ReplyOutcome outcome
 2: required string reason
 3: required Delivery delivery
 4: required i64 characters
 5: required Usage usage
 6: required string host
 7: required string model
 8: optional Cost cost(omit="absent")
}(unknown_fields="refuse",doc="The terminal result of one speech operation. completed carries the exact concatenated audio as a typed delivery and the Unicode scalar count charged. Other outcomes carry an empty delivery. host and model name what served the call.")
service Speech {
 Admission Start(1:SpeechRequest request)(doc="Admit text-to-speech for the bound caller. Admission follows chat order for profile speech: arguments, host and wire/format support, complete rights, authorized output-write preflight, ceiling, capacity, then the profile-scoped hosted credential. Nothing leaves the service before every check passes.")
 Admission StartByPolicy(1:string selection_policy(length="1..64",pattern="no_control"),2:SpeechRequest request)(idempotent="false",doc="Admit text-to-speech on the model the caller's stored selection policy chooses. selection_policy names a Chooser of modality speech in the caller's kept declaration; any other name refuses invalid with reason selection:undeclared. request.model is empty, and a nonempty one refuses invalid with reason model. The policy resolves as chat@2's Target selection_policy does, then admission follows Start's order. An empty voice takes the chosen alias's first listed voice, or the host's default when the alias lists none. A voice missing from the alias's listed voices refuses invalid with reason voice. The reply's host and model name what served. An earlier speech@1 service answers unknown_method.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Read retained audio and terminal deltas with the shared operation cursor, page, reconnect, wait and idle semantics.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Stop a speech operation and close its upstream request, using the shared operation cancellation outcomes.")
}(wire_name="abstraction.inference/speech@1",doc="Streaming text-to-speech with bounded audio deltas and a final storage reference. Requests are visible only through this service to the account and program that started them.")

enum LiveFormat {
 1: pcm16_24000
}(unknown="refuse",reader="act")
struct LiveRequest {
 1: required string model
 2: required string voice
 3: required LiveFormat format
 4: required list<RequestGuarantee> guarantees
 5: optional string credential(omit="zero")
 6: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="One live audio response session. pcm16_24000 is mono signed 16-bit little-endian PCM at 24000 Hz for input and output. Voice is 1..256 safe URL-component bytes. Guarantees and credential have Request meanings. Start creates one session; Commit finishes its input and requests one final model response.")
enum LiveInputOutcome {
 1: accepted
 2: duplicate
 3: out_of_order
 4: closed
 5: invalid
 6: unknown
 7: forbidden
 8: unavailable
 9: exhausted
}(unknown="refuse",reader="act")
struct LiveInputResult {
 1: required LiveInputOutcome outcome
 2: required i64 next_sequence
}(unknown_fields="refuse",doc="next_sequence is the next Append sequence expected, starting at zero. A retry of the most recently acknowledged identical frame is duplicate and sends nothing upstream. Other repeated or skipped sequences are out_of_order. After Commit no Append is accepted. An uncertain upstream write ends the session as unavailable; the service never retries it.")
struct LiveTranscript {
 1: required string text
 2: required bool is_final
}(unknown_fields="refuse",doc="One bounded output transcript fragment, at most 16384 UTF-8 bytes. Fragments append in delta order. A final marker may have empty text. It marks transcript completion, not session completion.")
struct LiveReply {
 1: required ReplyOutcome outcome
 2: required string reason
 3: required Delivery delivery
 4: required Usage usage
 5: required i64 input_audio_bytes
 6: required i64 output_audio_bytes
 7: required string host
 8: required string model
}(unknown_fields="refuse",doc="Final live-session outcome. Completed output audio is committed through the original caller's authorized content writer; delivery names those exact bytes. Failed sessions carry empty delivery. Input and output byte counts describe PCM processed, and usage carries upstream token counts.")
service Live {
 Admission Start(1:LiveRequest request)(doc="Admit a live session after host support, complete permission, output-write preflight, budget, shared capacity and credential checks. The service owns the upstream session. Observe reports setup failures after admission.")
 LiveInputResult Append(1:string operation,2:i64 sequence,3:binary audio)(doc="Append 1..65536 even-sized PCM bytes at the expected sequence. Bounded input and idle limits apply. Concurrent appends are serialized; only confirmed sends advance next_sequence.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Read retained transcript, audio and terminal deltas using shared cursor and wait semantics.")
 LiveInputResult Commit(1:string operation)(doc="Close input and request the final response. A repeated Commit is duplicate. Observe continues until terminal delivery or failure; Commit does not wait for synthesis to finish.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Immediately stop the live session and its upstream connection. Uses shared operation cancellation and ownership semantics.")
}(wire_name="abstraction.inference/live@1",doc="Live audio through bounded native IPC calls. One session produces one final response. A new response starts a new session. Credentials and vendor WebSockets stay in the service.")

enum ImageMode {
 1: generate
 2: edit
}(unknown="refuse",reader="act")
struct ImageRequest {
 1: required string model
 2: required ImageMode mode
 3: required string prompt
 4: required string size
 5: required i64 count
 6: optional string image_digest(omit="zero")
 7: optional string image_media_type(omit="zero")
 8: optional string mask_digest(omit="zero")
 9: optional string mask_media_type(omit="zero")
 10: required list<RequestGuarantee> guarantees
 11: optional string credential(omit="zero")
 12: optional list<string> required_extensions(omit="zero")
 13: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="One image generation or edit request. prompt is 1..32768 UTF-8 bytes. size is auto or WIDTHxHEIGHT with positive decimal dimensions. count is 1..10. Generate carries no input digests. Edit carries one canonical image SHA-256 digest and media type and may carry one canonical mask digest and media type. Input media types are PNG, JPEG or WebP; masks are PNG. Digests are authorized and resolved only by the selected runtime. extensions holds declared vendor workflow or template controls; a named required extension absent from the selected adapter is refused before paid work. No URL, file path, key, header, inline image or workflow crosses this request.")
struct ImageRequestContent {
 1: required ImageMode mode
 2: required string prompt
 3: required string size
 4: required i64 count
 5: optional string image_digest(omit="zero")
 6: optional string image_media_type(omit="zero")
 7: optional string mask_digest(omit="zero")
 8: optional string mask_media_type(omit="zero")
 9: required list<RequestGuarantee> guarantees
 10: optional string credential(omit="zero")
 11: optional list<string> required_extensions(omit="zero")
 12: optional map<string,string> extensions(omit="zero")
}(unknown_fields="refuse",doc="The image@1 ImageRequest fields except model, with identical validation and bounds. An explicit model target uses guarantees and credential as image@1 does. A named policy target requires empty guarantees and credential; each stored candidate supplies these choices under live admission checks.")
struct ImageRequestV2 {
 1: required Target target
 2: required ImageRequestContent content
}(unknown_fields="refuse",doc="One image call with exactly one explicit model or named policy. The policy is scoped to the proven account and observed program. A policy target cannot override candidate placement or credential inline.")
struct ImageProgress {
 1: optional i64 percent(omit="zero")
 2: required string message
}(unknown_fields="refuse",doc="One bounded progress update. percent, when nonzero, is 1..100; zero means the backend reported no numeric progress. message is at most 4096 UTF-8 bytes and contains no submitted content or credential material.")
struct ImageResult {
 1: required i64 index
 2: required Delivery delivery
}(unknown_fields="refuse",doc="One completed image in request order. index is 0..count-1. delivery identifies an authorized PNG, JPEG or WebP result and the runtime that owns it.")
struct ImageReply {
 1: required ReplyOutcome outcome
 2: required string reason
 3: required list<Delivery> deliveries
 4: required i64 images
 5: required Usage usage
 6: required string host
 7: required string model
 8: optional Cost cost(omit="absent")
}(unknown_fields="refuse",doc="The terminal result of one image operation. Completed carries exactly count ordered deliveries equal to the streamed image_result deltas and images is the charged output count. Other outcomes carry no deliveries. host and model name what served the call. unavailable may carry integration_update:<app>: an installed integration that brings this capability waits for its update.")
service Image {
 Admission Start(1:ImageRequest request)(doc="Admit image generation or edit for the bound caller. Admission checks arguments, explicit host mode/size/count support, complete rights, authorized input and mask resolution, output-write preflight, ceiling, shared capacity and the profile-scoped credential before paid work.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Read retained progress, result and terminal deltas with the shared operation cursor, page, reconnect, wait and idle semantics.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Stop image work, including queue polling, and cancel the upstream job where its wire supports cancellation.")
 TimingRead GetTiming(1:string operation(length="0..128"))(readonly="true",doc="Read what this caller's image operation waited for. Creates no work. operation is at most 128 bytes, the length of an operation id that Admission returns; an empty or longer id reads invalid. An earlier image service answers unknown_method, which reads as no timing.")
}(wire_name="abstraction.inference/image@1",doc="Image generation and edit with authorized digest inputs, bounded progress and typed result deliveries. Requests are visible only through this service to the account and program that started them.")
service ImageV2 {
 AdmissionV2 StartWithGuarantees(1:ImageRequestV2 request,2:list<RequestGuarantee> guarantees(length="0..1"))(idempotent="false",doc="Start with an additional caller restriction. guarantees is empty or exactly local-only. It intersects existing request and endpoint restrictions; contradictory intent refuses before effects. Policy content guarantees and credential remain empty. A hosted candidate refused by local-only does not authorize fallback. Unsupported methods refuse explicitly; callers never retry unrestricted Start.")
 AdmissionV2 Start(1:ImageRequestV2 request)(doc="Select an explicit model or a bounded named policy before image admission. A selected route runs one image@1 admission; fallback is limited to a proven unavailable route before admission.")
 DeltaPage Observe(1:string operation,2:i64 cursor,3:i64 max_deltas,4:i64 max_bytes,5:i64 wait_ms)(idempotent="true",doc="Observe an image@2 operation through the shared image lifecycle.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Cancel an image@2 operation through the shared image lifecycle.")
 TimingRead GetTiming(1:string operation(length="0..128"))(readonly="true",doc="Read what this caller's image operation waited for. Creates no work. operation is at most 128 bytes, the length of an operation id that Admission returns; an empty or longer id reads invalid. An earlier image service answers unknown_method, which reads as no timing.")
}(wire_name="abstraction.inference/image@2",doc="Image generation and edit using the account and program scoped selection policy. Image@1 remains available for explicit model calls.")
// video@1 is the provider-facing half of video generation (INF-G5). An
// application submits video as job kind inference with profile video
// (job.thrift); the runtime's job executor selects a native provider that
// registers service abstraction.inference/video@1 and calls this service.
struct VideoRequest {
 1: required string model
 2: required string prompt
 3: required string size
 4: required i64 duration_ms
 5: optional i64 fps(omit="zero")
 6: optional i64 seed(omit="zero")
 7: optional string image_digest(omit="zero")
 8: optional string image_media_type(omit="zero")
 9: optional list<string> required_extensions(omit="zero")
 10: optional map<string,string> extensions(omit="zero")
 11: required string request_id
}(unknown_fields="refuse",doc="One video generation forwarded by a designated runtime. request_id is 1..128 bytes the runtime chooses for one piece of work, its job operation id; a Start repeating a request_id the provider holds names that same operation (INF-G7). model is a name the provider lists. prompt is 1..32768 UTF-8 bytes. size is auto or WIDTHxHEIGHT with each side 64..4096 and a multiple of 8. duration_ms is 1..600000. fps is 1..120, and zero selects the model preset's rate. seed is 1..2^53, and zero lets the provider choose. image_digest and image_media_type name one optional PNG, JPEG or WebP initial frame the runtime stages in the provider's content store before Start; a provider refuses a Start naming a digest its store does not hold as invalid with reason content:unknown and never generates that clip from the prompt alone. Steps, guidance scale, flow shift, scheduler and decoder belong to the provider's preset for the model (INF-G8) and have no field here. extensions carries openabstractions/claimed-program and the caller's vendor controls with abstraction.inference/image@1 semantics: a provider ignores an unknown key unless required_extensions names it, refuses a required key it does not support as unsupported_feature with reason extension:<key>, and never applies a key that would override its preset.")
struct VideoAdmission {
 1: required StartOutcome outcome
 2: required string reason
 3: required string operation
 4: required i64 retention_ms
}(unknown_fields="refuse",doc="accepted carries an operation id of 1..128 bytes and retention_ms, how long the operation stays observable after it ends. An accepted operation runs until it ends or Cancel stops it; it is never cancelled for want of Observe. Every refusal carries the Reply reason words, an empty operation and zero retention_ms.")
enum VideoState {
 1: queued
 2: generating
 3: completed
 4: failed
 5: cancelled
 6: unknown
 7: invalid
 8: forbidden
 9: unavailable
}(unknown="refuse",reader="act")
struct VideoObservation {
 1: required VideoState status
 2: optional i64 step(omit="zero")
 3: optional i64 steps(omit="zero")
 4: optional i64 queue_position(omit="zero")
 5: optional string reason(omit="zero")
 6: optional Delivery delivery(omit="absent")
}(unknown_fields="refuse",doc="The provider's current view of one operation. queued may carry queue_position, 1 for the next to run, or zero when the engine reports none. generating may carry step of steps, 1 <= step <= steps; a provider that knows only a fraction reports it in its own steps, such as percent of 100. completed carries exactly one local delivery: a canonical sha256 digest in the provider's content store, media_type video/mp4, video/webm or video/avi (video/x-msvideo is read as video/avi), and its size; the container carries any audio track. failed carries reason, at most 4096 UTF-8 bytes with no submitted content or credential material. unknown means no operation of that id is visible to the caller: never started by it, retired after retention, or lost when the provider or its engine restarted. invalid, forbidden and unavailable are refusals of this call. Only completed carries a delivery; only queued and generating carry progress.")
service Video {
 VideoAdmission Start(1:VideoRequest request)(doc="Admit one video for the bound designated runtime after argument, model, extension, rights and input checks, before engine work. A Start whose request_id the provider already holds from the same caller starts nothing, ignores the request's frame and returns that operation's admission again, and a runtime whose reply was lost sends the same Start again. Any other Start naming an image_digest the provider's content store does not hold is refused as invalid with reason content:unknown, and nothing is generated from the prompt alone. A provider holds each request_id until at least 24 hours after its operation ends; a provider that restarted holds none and admits the Start as new work (INF-G5, INF-G7).")
 VideoObservation Observe(1:string operation)(readonly="true",doc="Return the operation's current state without waiting.")
 Cancellation Cancel(1:string operation)(idempotent="true",doc="Stop the operation and its engine job. cancelled means this call stopped it; ended carries how it had already ended; unknown means no such operation is visible.")
}(wire_name="abstraction.inference/video@1",doc="Video generation by a native provider for its designated runtime. Operations are visible only to the program that started them and live in the provider's memory: a provider or engine restart forgets them, and Observe then answers unknown.")

struct CeilingLimit {
 1: optional i64 tokens_per_day(omit="zero")
 2: optional i64 micros_per_day(omit="zero")
 3: optional i64 requests_per_day(omit="zero")
 4: optional i64 images_per_day(omit="zero")
 5: optional i64 audio_seconds_per_day(omit="zero")
 6: optional i64 characters_per_day(omit="zero")
}(unknown_fields="refuse",doc="A credential's daily limits per UTC day: tokens (input plus output), spend counted in currency millionths, rounded up per reported cost, requests, images, audio seconds and characters. Zero or absent means no limit in that unit. The provider enforces every configured unit at admission and records the applicable units when each profile ends.")
// The request extension a runtime delegating to a remote runtime sets to the
// program that asked it. The remote records it as a claim attributed to the
// caller its certificate maps to, and never decides on it.
const list<string> claim_extensions = ["openabstractions/claimed-program"]
struct HostEntry {
 1: required string name
 2: required bool hosted
 3: required string kind
 4: required string base
 5: optional string credential(omit="zero")
 6: optional CeilingLimit ceiling(omit="absent")
 7: optional list<string> profiles(omit="zero")
 8: optional string declared_by(omit="zero")
}(unknown_fields="refuse",doc="One host the runtime reaches, kept as an abstraction.facade/registry@1 declaration of role host. A remote runtime is a declaration of role remote; router@1 Hosts lists its hosts as <name>/<host>. profiles holds 1..16 distinct host_profiles members or <owner>/<name>@<n>; empty in AddHost selects the wire's default: openai-compatible and every local kind serve chat, embed, transcription, speech and image, and anthropic-messages and any other wire serve chat. declared_by is asserted by the runtime, operator for a host added through AddHost, and AddHost refuses a non-empty value as invalid. name is 1..64 bytes of a-z 0-9 _ - and unique. A local host (hosted false) names a local_host_kinds member as both name and kind, and the base URL of that runtime on this machine, and carries no credential or ceiling. A hosted server names a wire kind (router wire_kinds or <owner>/<name>@<n>), its https or loopback http API root, the abstraction.credentials name the service applies to it, and optionally that credential's ceiling. base carries no user information, query or fragment.")
struct Spend {
 1: required string day
 2: required i64 tokens
 3: required i64 micros
 4: optional i64 requests(omit="zero")
 5: optional i64 audio_seconds(omit="zero")
 6: optional i64 characters(omit="zero")
 7: optional i64 images(omit="zero")
}(unknown_fields="refuse",doc="What a credential has spent on UTC day (YYYY-MM-DD), counted from provider replies: tokens, currency millionths rounded up per reported cost, requests, generated images, whole audio seconds and characters.")
struct HostState {
 1: required HostEntry entry
 2: required bool up
 3: required string why
 4: optional Spend spend(omit="absent")
}(unknown_fields="refuse",doc="A configured host and the router's latest reading of it: up, or why not. spend is present for a hosted server that names a credential.")
enum ListOutcome {
 1: page
 2: invalid
 3: forbidden
 4: unavailable
}(unknown="refuse",reader="act")
struct HostList {
 1: required ListOutcome outcome
 2: required string revision
 3: required list<HostState> hosts
}(unknown_fields="refuse",doc="page carries every configured host, at most 64, and the configuration revision AddHost and RemoveHost take. invalid is reserved for a request this provider cannot interpret. Refusals carry an empty revision and no hosts.")
enum EditOutcome {
 1: applied
 2: conflict
 3: unknown
 4: invalid
 5: no_secure_store
 6: forbidden
 7: unavailable
}(unknown="refuse",reader="act")
struct HostChange {
 1: required EditOutcome outcome
 2: required string revision
 3: required string reason
}(unknown_fields="refuse",doc="applied carries the new configuration revision; the runtime reads the hosts again at once. conflict means expected_revision is not current, or AddHost named an existing host, and carries the current revision. unknown means RemoveHost named no host. invalid carries the field in reason. Other outcomes carry an empty revision. no_secure_store is not used by host edits.")
enum KeyState {
 1: active
 2: revoked
 3: lost
}(unknown="refuse",reader="act")
struct LocalKey {
 1: required string program
 2: required string name
 3: optional string credential(omit="zero")
 4: required i64 issued_unix_ms
 5: required string issued_by
 6: required KeyState state
}(unknown_fields="refuse",doc="A gateway key minted for one program. program is the normalized absolute executable path the gateway requires of the bound peer presenting the key, or msix:<package family> for a program inside an installed package, which the gateway compares with the family of the packaged peer presenting the key. name is the abstraction.credentials record holding it as kind openabstractions/local-key@1. credential, when present, is the hosted credential name the gateway's requests may spend under; without it the gateway's chat, messages and embed requests reach this machine and the person's paired runtimes, and its other requests are local-only. issued_unix_ms is when it was minted, in milliseconds since the Unix epoch. issued_by is the operator program that issued it. lost means the platform store no longer holds the key. Metadata only; no field derives from the key.")
struct KeyList {
 1: required ListOutcome outcome
 2: required list<LocalKey> keys
}(unknown_fields="refuse",doc="page carries every retained gateway key of the receiving account, at most 256, revoked ones included. Refusals carry no keys.")
struct KeyIssued {
 1: required EditOutcome outcome
 2: required string reason
 3: optional string key(omit="zero")
 4: optional LocalKey record(omit="absent")
}(unknown_fields="refuse",doc="applied carries the key, once, and its record. The key is the only secret operator@1 ever returns: the runtime minted it, it authorizes nothing by itself, and no later call reads it back. The operator gives it to the program, for example as that program's API key setting. On applied, reason is empty, or for a key minted for a script host it is the script-host warning the person reads beside the key. conflict means the program holds an active key; revoke it first. invalid carries the field in reason. no_secure_store means the runtime has no platform store to hold it. Other outcomes carry no key and no record.")
struct KeyRevoked {
 1: required EditOutcome outcome
}(unknown_fields="refuse",doc="applied destroys the key in the platform store; the gateway refuses it from the next request. unknown means the program holds no active key.")
enum AuditRoute {
 1: native
 2: window
 3: remote
}(unknown="refuse",reader="act")
struct AuditEntry {
 1: required i64 sequence
 2: required i64 unix_ms
 3: required AuditRoute route
 4: required string rung
 5: required string program
 6: required string operation
 7: required string host
 8: required string model
 9: required string credential
 10: required string outcome
 11: required string reason
 12: required i64 tokens_in
 13: required i64 tokens_out
 14: required i64 wall_ms
 15: required string ceiling
 16: optional string domain(omit="zero")
 17: optional string claim(omit="zero")
 18: optional string profile(omit="zero")
 19: optional i64 audio_seconds(omit="zero")
 20: optional i64 characters(omit="zero")
 21: optional i64 images(omit="zero")
}(unknown_fields="refuse",doc="profile is the host profile of the call; empty is chat. audio_seconds is the rounded-up input duration counted for transcription, characters is text sent for speech, and images is the generated image count. domain names the other trust domain of a decision: on the delegating runtime the remote host it went to, and on the remote runtime the caller its client certificate maps to. claim, on the remote runtime, is the program the delegating runtime says asked, attributed to domain; it decides nothing. route remote is a call that arrived over the remote transport, whose rung names that transport. One decision in journal order, at unix_ms milliseconds since the Unix epoch: an ended operation, an admission refusal, or a gateway refusal before admission. Entries carry names and counts, never headers, credentials or content.")
enum AuditOutcome {
 1: page
 2: gap
 3: invalid
 4: forbidden
 5: unavailable
}(unknown="refuse",reader="act")
struct AuditPage {
 1: required AuditOutcome outcome
 2: required list<AuditEntry> entries
 3: required i64 next
 4: required bool at_end
}(unknown_fields="refuse",doc="page carries at most max_entries entries from sequence cursor in order. The runtime retains its newest entries across restarts; a cursor older than the oldest retained entry reads gap with next at the oldest retained sequence and no entries. at_end is true when no entry after the page exists yet. Other refusals carry no entries, next equal to cursor and at_end false.")
typedef string RequestHostName(length="1..4096")
enum CostBasis {
 1: reported
 2: listed
 3: subscription
}(unknown="grant",reader="display",doc="Where a request's cost came from. reported: the host reported it in the reply. listed: the reply's tokens times the per-token rates the host's own model listing stated when the request ran. subscription: the host bills this request under a flat plan, and the entry carries no cost.")
struct RequestEntry {
 1: required AuditEntry entry
 2: optional string preferred_model(omit="zero",length="0..256")
 3: optional list<RequestHostName> unavailable_hosts(omit="zero",length="0..64")
 4: optional string selection(omit="zero",length="0..64",pattern="no_control")
 5: optional ServedPlace placement(omit="absent")
 6: optional Cost cost(omit="absent")
 7: optional CostBasis cost_basis(omit="absent")
 8: optional ServedBy served_by(omit="absent")
 9: optional string host_reason(omit="zero",length="1..1024",pattern="no_control")
}(unknown_fields="grant",doc="One retained inference decision with its recorded selection and execution placement. entry is the unchanged audit decision. unavailable_hosts names the preferred hosts unavailable when fallback was selected. Absent placement means it was not recorded; it is never inferred from the caller or host name. cost is the price of the call as the host reported it in its response, in the same record a reply carries; OpenAbstractions keeps no price list; cost comes from the host, as cost_basis says. Absent cost and cost_basis mean the host stated no price. served_by is who served the request, recorded when it ended, in the same record a reply carries: the model server, the paired machine, the engine package and its build, and the resources its lease held. It is a fact of the request at that time; a later update or removal of the engine leaves it unchanged. Absent served_by means the runtime recorded none: an entry written before 0.9.1, or a decision refused before a host was chosen. placement repeats served_by.place. host_reason is the paired runtime's own reason when it refused a relayed start; reason keeps this runtime's word. Both are display data and decide nothing.")
struct RequestPage {
 1: required AuditOutcome outcome
 2: required list<RequestEntry> entries(length="0..256")
 3: required i64 next
 4: required bool at_end
}(unknown_fields="refuse",max_encoded="1048576",doc="The same journal, sequence, retention and cursor outcomes as AuditPage, with recorded request selection and placement. A page that cannot fit the encoded page bound reads unavailable with no entries, next equal to cursor and at_end false; it never returns a partial page.")
struct GatewayState {
 1: required ListOutcome outcome
 2: required string revision
 3: required bool open
 4: required string address
 5: required bool listening
 6: required string listening_address
 7: required string why
}(unknown_fields="refuse",doc="page carries the gateway setting kept in the runtime state at revision, and the gateway in this runtime now. open and address are the setting; it is off by default and address is empty until one is set. listening is true when the gateway accepts connections at listening_address. A window opened for this process by serve runtime --gateway reads listening with the setting unchanged. why names the failure when open is set and the gateway is not listening, as listen:<detail>. Refusals carry an empty revision, addresses and why, and open and listening false.")
struct GatewayChange {
 1: required EditOutcome outcome
 2: required string revision
 3: required string reason
}(unknown_fields="refuse",doc="applied carries the new setting revision; the runtime has opened or closed the gateway before replying. conflict means expected_revision is not current and carries the current revision. invalid carries the field in reason: address when it is not 127.0.0.1:<port>. unavailable carries listen:<detail> in reason when the setting was written and the gateway could not listen. Other outcomes carry an empty revision.")
typedef string ExtensionOrigin(length="1..128")
struct OllamaState {
 1: required ListOutcome outcome
 2: required string revision(length="0..128")
 3: required bool standard_port
 4: required bool port_free
 5: required bool listening
 6: required list<ExtensionOrigin> extension_origins(length="0..16")
 7: required string why(length="0..1024")
}(unknown_fields="grant",doc="page carries the Ollama surface setting kept in the runtime state at revision, and the port in this runtime now. standard_port is the person's switch: the gateway also answers Ollama's API on 127.0.0.1:11434. port_free is true when nothing else listens on 11434; listening is true when OA holds it now. extension_origins are the browser extension origins the /api routes answer, each exactly chrome-extension://<id> or moz-extension://<uuid>. why names the failure when standard_port is set and the port is not held, as listen:<detail>. Refusals carry an empty revision, origins and why, and every flag false.")
struct OllamaChange {
 1: required EditOutcome outcome
 2: required string revision(length="0..128")
 3: required string reason(length="0..1024")
}(unknown_fields="refuse",doc="applied carries the new setting revision; the runtime has opened or closed the standard port before replying. conflict means expected_revision is not current and carries the current revision. invalid carries the field in reason: extension_origins when an entry is not exactly one chrome-extension://<id> or moz-extension://<uuid>. unavailable carries listen:<detail> in reason when the setting was written and the port could not be held. Other outcomes carry an empty revision.")
struct ProgramBudget {
 1: optional i64 tokens_per_day(omit="zero",range="0..9223372036854775807")
 2: optional i64 micros_per_day(omit="zero",range="0..9223372036854775807")
 3: optional i64 requests_per_day(omit="zero",range="0..9223372036854775807")
 4: optional i64 images_per_day(omit="zero",range="0..9223372036854775807")
 5: optional i64 audio_seconds_per_day(omit="zero",range="0..9223372036854775807")
 6: optional i64 characters_per_day(omit="zero",range="0..9223372036854775807")
}(unknown_fields="refuse",doc="One program's budget for a credential per UTC day: observed input plus output tokens, currency millionths rounded up per reported cost, requests, generated images, whole audio seconds and characters. Every value is nonnegative; zero means no limit in that unit. A present all-zero budget records an explicit No limit choice. This budget grants no credential use or inference authority.")
enum ProgramBudgetReadOutcome {
 1: page
 2: invalid
 3: forbidden
 4: unavailable
 5: unsupported
}(unknown="refuse",reader="act")
enum ProgramBudgetEditOutcome {
 1: applied
 2: conflict
 3: invalid
 4: forbidden
 5: unavailable
 6: unsupported
}(unknown="refuse",reader="act")
struct ProgramBudgetEntry {
 1: required string program(length="1..4096")
 2: optional ProgramBudget budget(omit="absent")
 3: required Spend spend
 4: optional bool cost_unreported(omit="zero")
}(unknown_fields="refuse",doc="One native program's configured budget and observed spend for the requested credential. An absent budget means no configured choice, with usage preserved; a present all-zero budget is an explicit No limit choice. Program is the normalized native identity, never an upstream model or forwarded claim. cost_unreported is true when a missing cost observation in the current UTC day blocks this program and credential's configured money budget. Usage and this flag can change without changing the configuration revision; refresh ProgramBudgets to read them.")
typedef string ProfileIdentifier(length="1..256")
struct ProgramBudgetPage {
 1: required ProgramBudgetReadOutcome outcome
 2: required string revision(length="0..128",pattern="no_control")
 3: required list<ProgramBudgetEntry> entries(length="0..256")
 4: required list<ProfileIdentifier> profiles(length="0..16")
}(unknown_fields="refuse",max_encoded="1048576",doc="page carries the credential's program budget configuration revision, at most 256 entries in program order, and the implemented charged host profiles covered by this owner's admission and accounting. Usage changes do not change the configuration revision. Refusals carry an empty revision and no entries or profiles. unsupported is the native client projection of an older operator's unknown_method; it confirms no budget.")
struct ProgramBudgetResult {
 1: required ProgramBudgetEditOutcome outcome
 2: required string revision(length="0..128",pattern="no_control")
 3: required string reason(length="0..256",pattern="no_control")
}(unknown_fields="refuse",doc="applied confirms durable budget configuration, preserving observed usage. conflict carries the current configuration revision; invalid names the invalid field in reason. Other refusals carry an empty revision. unsupported is the native client projection of an older operator's unknown_method and confirms no write.")
struct ProgramBudgetChange {
 1: required string expected_revision(length="0..128")
 2: required string credential(length="0..64")
 3: required string program(length="0..4096")
 4: optional ProgramBudget budget(omit="absent")
}(unknown_fields="refuse",doc="One conditional budget choice for a receiving-account native program. Absent budget removes the configured choice without erasing usage; a present all-zero budget records explicit No limit. The native presenter supplies the program from the stored question's proven target.")
enum OperatorObservationOutcome {
 1: changed
 2: unchanged
 3: gap
 4: forbidden
 5: unavailable
 6: invalid
}(unknown="refuse",reader="act")
struct OperatorObservation {
 1: required OperatorObservationOutcome outcome
 2: required string next(length="0..256",pattern="no_control")
}(unknown_fields="refuse",doc="Signal-only invalidation of operator@1 Hosts, Keys, Requests, Gateway and the standard-port read (INF-P6). Changed and unchanged carry the next cursor; an empty after answers changed at once with the current cursor. Gap carries the supplied cursor; restart with an empty after. Forbidden, unavailable and invalid carry an empty next. It carries no records: the caller reads again through the reads it invalidates.")
service Operator {
 HostList Hosts()(readonly="true",doc="Read the configured hosts, their router state and each hosted credential's spend today, from the registry's declarations of role host. Gated by abstraction.inference/host.manage on resource account.")
 HostChange AddHost(1:string expected_revision,2:HostEntry host)(idempotent="true",doc="Conditionally add one host, kept as a registry declaration of role host. Gated by host.manage. For the bound operator program and the runtime's other operator programs it also writes the permit rule abstraction.inference/complete on host:<name>, and for a hosted server with a credential it writes the runtime's own permit rule abstraction.credentials/apply on credential:<name>, which the router's listing reads need. Existing rules are left as they are.")
 HostChange RemoveHost(1:string expected_revision,2:string name)(idempotent="true",doc="Conditionally remove one host; operations already admitted run to their end. Gated by host.manage. A host the installation or a product declared is disabled by name instead of removed. Rules are left as they are.")
 KeyList Keys()(readonly="true",doc="Read the gateway keys of the receiving account. Gated by abstraction.inference/key.issue on resource account.")
 KeyIssued IssueKey(1:string program,2:string credential)(doc="Mint a gateway key for program, an absolute executable path, and hold it in the platform store. credential, when not empty, names the hosted credential the gateway's requests for that program may spend under. Gated by key.issue. The key grants nothing: the gateway still binds the peer, requires that program, and decides abstraction.inference/complete and credentials apply for it.")
 KeyRevoked RevokeKey(1:string program)(doc="Destroy the active gateway key of program. Gated by key.issue.")
 AuditPage Audit(1:i64 cursor,2:i64 max_entries)(readonly="true",doc="Read retained inference decisions from both routes. Gated by abstraction.inference/audit.read on resource account. cursor 0 starts at the oldest retained entry; max_entries is 1..256.")
 RequestPage Requests(1:i64 cursor,2:i64 max_entries)(readonly="true",doc="Read retained inference requests from both routes with recorded selection, placement and who served each request. Uses the Audit journal, cursor and retention. Gated by abstraction.inference/audit.read on resource account. cursor 0 starts at the oldest retained entry; max_entries is 1..256.")
 GatewayState Gateway()(readonly="true",doc="Read the gateway setting and whether the gateway listens now. Gated by abstraction.inference/host.manage on resource account.")
 GatewayChange SetGateway(1:string expected_revision,2:bool open,3:string address)(idempotent="true",doc="Conditionally write the gateway setting to the runtime state and apply it to the running runtime: open listens on address, and closed stops the listener and every gateway connection. address is 127.0.0.1:<port>; empty keeps the recorded address when opening, and 127.0.0.1:8793 when none is recorded. The setting survives a restart. Gated by host.manage.")
 OllamaState Ollama()(readonly="true",doc="Read the Ollama surface setting, whether port 11434 is free and whether OA holds it now. Gated by abstraction.inference/host.manage on resource account.")
 OperatorObservation ObserveOperator(1:string after(length="0..256",pattern="no_control"),2:i64 wait_ms(range="0..30000"))(readonly="true",observe="after",observe_gap="gap",observe_on="changed,unchanged",doc="Wait up to wait_ms milliseconds for anything the Hosts, Keys, Requests, Gateway or standard-port read would answer differently: a key change, a gateway or standard-port setting, a host reading or a new request record (INF-P6). Each read counts only when the caller holds that read's rule, rechecked after every read and wake; a caller holding none of them is forbidden. Runtime restart or a foreign caller cursor gives gap. An earlier operator@1 answers unknown_method.")
 OllamaChange SetOllama(1:string expected_revision(length="0..128"),2:bool standard_port,3:list<ExtensionOrigin> extension_origins(length="0..16"))(idempotent="true",doc="Conditionally write the Ollama surface setting to the runtime state and apply it to the running runtime: standard_port listens on 127.0.0.1:11434 for Ollama's API, and off stops that listener and its connections. extension_origins replaces the list of browser extension origins the /api routes answer; a web origin is never accepted. The setting survives a restart. Gated by host.manage.")
 ProgramBudgetPage ProgramBudgets(1:string credential(length="0..64"))(readonly="true",doc="Read one credential's durable per-program budgets and observed usage in the existing ceiling owner. Gated by abstraction.inference/host.manage on resource account for the native bound operator.")
 ProgramBudgetResult SetProgramBudget(1:ProgramBudgetChange request)(idempotent="true",doc="Conditionally set one receiving-account native program's budget for credential in the existing ceiling state. Absent budget removes its configured limit while retaining usage; a present all-zero budget records explicit No limit. Gated by host.manage. The native presenter supplies the question's bound program; this operation grants no credential use or inference authority.")
}(wire_name="abstraction.inference/operator@1",doc="Administer the runtime's inference hosts, the gateway and its gateway keys, and read the inference audit. Each call is a rights decision for the bound operator subject; same-account identity alone grants nothing. A decision point that cannot answer reads unavailable.")

enum CandidatePlacement {
 1: local
 2: hosted
}(unknown="refuse",reader="act")
enum SelectionReadOutcome {
 1: found
 2: unknown
 3: invalid
 4: forbidden
 5: unavailable
}(unknown="refuse",reader="act")
struct SelectionChange {
 1: required EditOutcome outcome
 2: required string revision
 3: required string reason
}(unknown_fields="refuse",doc="applied carries the new revision. conflict carries the current revision when expected_revision did not match. unknown is used by Delete for an absent policy. A creation requires an empty expected_revision.")
struct SelectionCandidateV2 {
 1: required string model
 2: required CandidatePlacement placement
 3: optional string credential(omit="zero")
 4: optional string provider(omit="zero")
}(unknown_fields="refuse",doc="One ordered candidate for chat@2 or image@2. provider optionally pins the logical current registry declaration ID within this candidate. The service checks the current eligible host and declaration generation. A missing or stale pin refuses without another provider choice. A model alias does not assert binary or model artifact identity.")
struct SelectionPolicyV2 {
 1: required string name
 2: required list<SelectionCandidateV2> candidates
}(unknown_fields="refuse",doc="A 1..8 candidate policy in the bound account and observed program. The first candidate is preferred. Pinned and unpinned policies use one service-owned store.")
struct SelectionReadV2 {
 1: required SelectionReadOutcome outcome
 2: required string revision
 3: optional SelectionPolicyV2 policy(omit="absent")
}(unknown_fields="refuse",doc="found carries the policy and its revision. Other outcomes carry no policy or revision.")
service SelectionOperatorV2 {
 SelectionReadV2 ReadEffective(1:string name(length="1..64"))(readonly="true",doc="Read the bound native caller's effective named policy with no management grant. The caller's program policy wins; the same named account default applies only after proven absence, then the profile's account default. A record the person saved is returned as saved. In a record OA chose, candidates no host here lists are left out; with none left, or with no record, OA's pick of a local model this caller may complete is returned with an empty revision. Store failure or corruption refuses without fallback. This pure snapshot performs no activation, reservation, inference or permission change and does not promise that a future request is executable.")
 SelectionReadV2 Read(1:string target_program,2:string name)(readonly="true",doc="Read a policy for target_program in the bound account. Empty or the caller's own normalized executable reads self scope with no grant; another absolute canonical executable needs selection.manage_for on account. target_program names the managed scope, never the caller identity.")
 SelectionChange Put(1:string target_program,2:string expected_revision,3:SelectionPolicyV2 policy)(idempotent="true",doc="Conditionally create or replace a policy for target_program in the shared store. Empty or self target needs selection.manage; another program needs selection.manage_for on account.")
 SelectionChange DeletePolicy(1:string target_program,2:string expected_revision,3:string name)(idempotent="true",doc="Conditionally delete a policy for target_program in the shared store. Empty or self target needs selection.manage; another program needs selection.manage_for on account.")
 SelectionReadV2 ReadAccountDefault(1:string name(length="1..64"))(readonly="true",doc="Read the account default for this named policy in the bound native account. Requires selection.manage_for. Raw program policies remain separately readable through Read.")
 SelectionChange PutAccountDefault(1:string expected_revision(length="0..256"),2:SelectionPolicyV2 policy)(idempotent="true",doc="Conditionally create or replace the account default for this named policy. Requires selection.manage_for on the bound native account. It applies only when the requesting program has no policy of the same name and grants no execution, host or credential authority.")
 SelectionChange DeleteAccountDefault(1:string expected_revision(length="0..256"),2:string name(length="1..64"))(idempotent="true",doc="Conditionally delete the account default for this named policy. Requires selection.manage_for on the bound native account.")
}(wire_name="abstraction.inference/selection-operator@2",doc="Manage program policies and account defaults in the bound native account, with optional logical provider pins. Cross-program management and every account-default method require selection.manage_for; the target program is a policy namespace, never requesting identity. Raw reads of the bound program need no grant; program edits retain selection.manage. Inference applies the same named account default only after proven absence of a program policy.")
