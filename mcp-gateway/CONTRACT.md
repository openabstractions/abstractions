# OpenAbstractions MCP gateway contract

Binds: none (an MCP projection of other services' contracts)

This page is the contract of `openabstractions-mcp`, the product adapter that
projects OA service calls to an MCP host over stdio under its own
OA identity. It owns the gateway's tool inventory, its principal and the
subject rules of agent hosts that launch it, its bounds, its handle records,
its MCP protocol versions and its command line. The services it calls keep
their own contracts; every OA call it makes uses the transport of the
abstraction-ipc contract, and
its translation of OA outcomes into MCP follows IPC-E2. [README.md](README.md)
is the walkthrough: building it and configuring OpenCode.

Trust domain: one account on one machine. The gateway is one OA client
program; the runtime binds it as the executable that runs it, and every MCP
host on the account that launches that executable shares its subject, the
gateway subject. MCP metadata from the host is untrusted data from inside
that domain.

## Reading this page

Key words follow idl/CONVENTIONS.md.

A rule id such as `MCPG-T1` is declared once, in bold brackets before its
title, at the head of the rule it names; tests cite it the same way. A
retired id is never reused. Each rule ends with one of two marks. **Held
by** names the test or check that goes red without the rule. **Untestable
here** gives the reason no test holds it yet and names the package that
brings its scenario.

| letter | topic |
|---|---|
| A | admission: the gateway's principal and the subjects of agent hosts (S12's reserved meaning) |
| E | error and outcome (S12's reserved meaning) |
| T | the tool inventory |
| B | bounds |
| H | handle records and durable work |
| V | MCP protocol versions and the adapter's own version |
| C | the command line |
| R | reply-only turns another agent's message started |

`X` (extension) is reserved and unused here.

## Tool inventory

The gateway's current tools include native method projections and composed
conveniences. The `class` column fixes each tool's
MCP annotations: `read` sets `readOnlyHint` and `idempotentHint` and
`openWorldHint: false`; `effect` sets `openWorldHint: true` and
`destructiveHint: false`; `submit` adds `idempotentHint` to `effect`;
`cancel` sets `idempotentHint`, `openWorldHint: true` and
`destructiveHint: true`. `command` sets `readOnlyHint: false`,
`idempotentHint: false`, `openWorldHint: true` and `destructiveHint: true`,
conservatively covering every routed native command class.
`read_open` keeps the read-only and idempotent hints with `openWorldHint: true`
for service-filtered questions and choices. `answer` sets `idempotentHint`,
`openWorldHint: false` and `destructiveHint: false`, with `readOnlyHint:
false`: an answer adds a rule or refuses one, and a repeated answer changes
nothing. `setup` sets `idempotentHint` and
`openWorldHint: true`, with `readOnlyHint: false`; it leaves `destructiveHint`
unspecified, retaining MCP's conservative default of true.
The `help` column says whether `--help` lists the
tool today. `scripts/unit_contracts.py` builds the gateway, reads its
`tools/list` after `oa_tools_more` adds every group, and its `--help`, and
fails when either differs from this table.

| tool | OA service | class | bound | help |
|---|---|---|---|---|
| `oa_applications_list` | `abstraction.facade/applications@2` | read | permission-filtered names, titles, instances, interfaces and contexts; 262,144 returned bytes | printed |
| `oa_applications_describe` | `abstraction.facade/applications@3` | read | FAC-M22 ApplicationListing under native caller permissions; 1 MiB native reply | printed |
| `oa_applications_enrollment_read` | `abstraction.facade/applications@3` ReadAgentEnrollment | read | own enrollment or application.read on app:<name>; another app's program is empty; 1 MiB native reply | printed |
| `oa_api_describe` | generated public method metadata | read | projected method summaries or one method's generated argument/result schemas; 1 MiB reply | printed |
| `oa_api_read` | generated Rights, Logging, Router Models/Hosts/ObserveHosts and operator readonly methods | read | exact native contract/method/arguments; 1 MiB arguments and reply; 25-second native context | printed |
| `oa_applications_commands_list` | `abstraction.facade/applications@3` | read | FAC-M32 CommandListing for one live instance; 1 MiB native reply | printed |
| `oa_applications_command_call` | `abstraction.facade/applications@3` | command | FAC-M32 GatewayCall and exact application answer record; 1 MiB native request/reply | printed |
| `oa_applications_open` | `abstraction.facade/applications@3` Open, or Activate on a runtime that answers Open unknown_method | submit | FAC-M32 declared open verb and payload for a kept application; ActivationResult with the instance and a sentence naming the app by its title; the person gets `wait_ms`, at least 5 and at most 10 minutes, to answer the "Open <app>?" question, and an unanswered question reads `status` `awaiting_permission`; when the runtime keeps the question up after the call (architect ruling 2026-11-22) the answer carries its `question` and `handle`, the person's later Allow performs the open. A call with `handle` and optional `wait_ms` in the same MCP session follows that occurrence and its exact starting instance under the existing read permissions. `oa_applications_describe` with `open_handle` reads the native state under the caller’s authority, including after reconnect or when the session no longer holds the handle; the agent's `wait_ms` caps the runtime's 40 s wait; 1 MiB native request/reply | printed |
| `oa_models_list` | `abstraction.router/router@1`, `abstraction.model/catalog@1` | read | servable names, the stores that hold each model, and the reviewed models Setup sets up here as `setup_needed` entries with profile, download and preset times | printed |
| `oa_models_connect` | composed `abstraction.asks/permission@1` Request/Observe and `abstraction.router/router@1` Hosts | setup | one fixed catalogue name; native person-only setup, actual submitted question IDs and own-caller servable readback; no key or inference input | printed |
| `oa_setup_fit` | `abstraction.model/catalog@1` | read | one use; the catalogue's ranked entries with fit word, sizes and the pick, without source or digest | printed |
| `oa_setup_prepare` | `abstraction.facade/applications@3` RequestSetup | effect | one use, code, image or video; asked, already_set_up or cannot_run with a reason; the person answers OA's own question and no download decision is reported | printed |
| `oa_inference_complete` | `abstraction.inference/chat@3`; `chat@2` on a runtime that refuses that version before Start | effect | an explicit route; 65,536 input bytes; 4,096 output tokens; 262,144 returned bytes; an optional `conversation` label of at most 128 bytes, defaulting to the connection's own chat for a local call, used only for engine slot affinity inside the caller's own cache partition | printed |
| `oa_inference_requests` | `abstraction.inference/operator@1` Requests | read | native audit.read; integer cursor and 1..256 entries with recorded selection and placement | printed |
| `oa_image_generate` | composed `abstraction.job/acceptance@1` and `operations@1` with the inference job document, `abstraction.inference/selection-operator@2` ReadEffective and `abstraction.storage/content-reader@1` | effect | listed only while the caller's `oa-image-default` policy names a local model; `prompt` with optional `size`, `model` or `selectionPolicy`, and `inputImage` with optional `mask` to edit, or `handle` alone; one local picture; at most 50 seconds of waiting; the file is created exclusively in `Pictures/OpenAbstractions` | printed |
| `oa_video_generate` | composed `abstraction.job/acceptance@1` and `operations@1` with the inference job document, `abstraction.inference/selection-operator@2` ReadEffective and `abstraction.storage/content-reader@1` | effect | listed only while the caller's `oa-video-default` policy names a local model; `prompt` with optional `model`, `preset` (`quick` or `quality`), `size` and `duration_ms`, or `handle` alone; one local video; `wait_ms` at most 50,000; answers `path` when the job ends within the wait, else `handle` and `phase`; the clip is created exclusively in `Videos/OpenAbstractions` when the job ends | printed |
| `oa_inference_job_submit` | `abstraction.job/acceptance@1` with the inference job document | submit | listed only while no listed tool serves its profile, which today is never; it stays callable for advanced profiles; a stable request key; a local or hosted video request; an immutable receipt identity; optional `wait_ms` follows the accepted job as status does | printed |
| `oa_inference_job_status` | `abstraction.job/operations@1` and `abstraction.storage/content-reader@1` | read | one opaque handle; optional `wait_ms` waits for the job to end, with progress, within the call's budget; `phase` names what the job does now; a result of at most 65,536 bytes; a finished local video of at most 64 MiB is created exclusively in `Videos/OpenAbstractions` and answered as `path`, with `message` saying why it was not or that it has no audio track (PICTURES-STORAGE ruling 5); `reason` `handle_gone` on outcome `unknown` for a handle with no readable record, and `clip_saving` on a complete job whose clip another read is saving (ruling 49.6) | printed |
| `oa_inference_job_diagnose` | `abstraction.job/operations@1` | read | one opaque handle; state, classified failure and fixed guidance, without raw failure text or result content; a submit refused at once answers its refusal word and plain sentence | printed |
| `oa_inference_job_cancel` | `abstraction.job/acceptance@1` | cancel | explicit cancellation intent for one handle | printed |
| `oa_jobs_follow` | `abstraction.job/operations@1` FollowWork | read | native acceptance scope and request identity; opaque cursor at most 256 bytes; wait 0..30000ms; 1 MiB generated reply | printed |
| `oa_logs_follow` | `abstraction.logging/reader@2` and `observer@2` | read | one registered application, the runtime, or this caller's requests; with `limit`, the newest matching records through `abstraction.logging/view@1` `Read`; at most 64 records / 65,536 encoded bytes; at most 25 seconds | printed |
| `oa_asks_request_answering` | composed `abstraction.asks/permission@1` Request/ObserveQuestion and `abstraction.asks/responder@1` RequestAnswering | effect | listed only while MCPG-A7 binds the answerer; empty input; this native program's enrollment only; person-only approval, with no caller identity input | printed |
| `oa_asks_list_answerable` | `abstraction.asks/responder@1` ListAnswerable | read_open | caller-bound cursor at most 256 bytes; 1..64 currently answerable routine questions | printed |
| `oa_asks_list_choices` | `abstraction.asks/responder@1` ListChoices | read_open | caller-bound cursor at most 256 bytes; 1..64 shared ordinary choices | printed |
| `oa_asks_answer` | `abstraction.asks/responder@1` Answer | answer | listed only while MCPG-A7 binds the answerer; exact listed question and option IDs, each 1..128 characters; current native enrollment and party checks | printed |
| `oa_asks_answer_choice` | `abstraction.asks/responder@1` AnswerChoice | answer | listed only while MCPG-A7 binds the answerer; exact shared choice and option IDs, each 1..128 characters; no permission effect | printed |
| `oa_tools_more` | this MCP session's tool list (MCPG-T1) | read | an optional group name; with none, each group and its tool names; with one, the added tools' names, descriptions and input schemas, and `notifications/tools/list_changed`; reaches no OA service | printed |
| `oa_tools_call` | the gateway's tool inventory (MCPG-T1) | command | an OA tool name and that tool's arguments object; calls any OA tool the gateway serves by name, listed or not, with the inner call carrying the inner tool's authority; refuses itself; reaches no OA service of its own | not printed |

**[MCPG-T1] The current projected set.** The tool inventory above is the
shared generic gateway's callable set, with each tool's class as its
annotations. A call to any other tool name is refused as an unknown tool. A
session's `tools/list` MUST hold the core plus the groups `oa_tools_more`
added in that session (architect ruling 27, 2026-11-24). The core is the
seven `oa_messages_*` tools the server instructions name, `oa_models_list`,
`oa_inference_complete`, `oa_applications_describe`, `oa_tools_more`,
`oa_tools_call`, the
host's own session tools and the picture and video tools under their
conditions below. A host adapter that reaches OA only through the host's tool
list keeps the tools it calls listed: the Claude Mod's `oa_messages_watch`.
A group is the area word of its tools' names (`oa_<area>_…`) and holds every
such tool outside the core; a new tool joins its group by its name. The groups
today are `applications`, `asks`, `models`, `inference`, `jobs`, `api`,
`messages`, `setup` and `logs`, as the connection's backend serves them.
`oa_tools_more` with a group answers each of the group's tools with its name,
description and input schema, and the server sends
`notifications/tools/list_changed`. With no group it lists each group with its
tool names and adds nothing. Added groups last for the MCP session; a new
session starts with the core. Every inventory tool answers a call by its
name, listed or not. The core's catalogue JSON, its public tools as the agent
catalogue projects them, stays within the owner's 30.5 KB ceiling
(`gateway.CoreCatalogueCeiling`, 30,500 bytes). A row whose bound says
"listed only while" names its condition, read once per MCP session at its
first `tools/list` through a read that consults no right: listing tools
MUST NOT raise a question. `oa_image_generate` is listed while the caller's
`oa-image-default` policy (`selection-operator@2` `ReadEffective`) names a
local model; a session that starts before then lists it in the next
session. A read that gets no answer lists it. A call to an unlisted
inventory tool answers for itself. `oa_video_generate` is listed while the
caller's `oa-video-default` policy names a local model, read the same way;
Setup writes that policy when the router serves its video set. The job tools
carry video only. `oa_inference_job_submit` is never listed, joins no group
and stays callable for advanced profiles; status, diagnose and cancel join
the `inference` group.
Held by:
`mcp-gateway/gateway/internal/agentconn/tools_disclosure_process_test.go` (`TestToolDisclosureOnTheRealHelper`),
`mcp-gateway/gateway/server_test.go` (`TestProtocolMatrixAndCuratedToolList`),
`mcp-gateway/gateway/image_test.go` (`TestToolVisibilityFollowsThePicturePolicy`,
`TestToolsListWithNoRulesRaisesNoQuestion`),
`mcp-gateway/gateway/video_watch_test.go` (`TestVideoToolIsListedWhileVideoIsServed`)
and `scripts/unit_contracts.py` (the inventory and its annotations).

The enrollment read uses the generated Applications@3 client and result codec
under this connection's actual native subject. The app itself and the native
operator retain its program path. Another app requires `application.read` on
`app:<name>` and receives no program path. It grants no operator enrollment or
update authority; the service retains typed `forbidden` for those calls.

**[MCPG-T5] Public API projection by default.** Every remote method of a public
OA service MUST be projected to MCP through its generated codecs under the
caller's native subject. Projection grants nothing. Until the emitter lands,
unprojected methods MUST be listed as Not built. An exclusion MUST name an
actual transport reason: a secret argument that cannot enter model context,
a stream/wait that the carrier cannot bound (`unbounded_stream:`), an adapter-only
method (`local_adapter:`), or a method only the person may perform, which is never
offered to agents (`person_only:`). A `projection.tsv` reason starts with the
matching prefix, and `secret:` for the first. Operator authority alone is never
an exclusion reason; the service returns its typed refusal. Held by:
`scripts/unit_contracts_test.py` (`test_new_method_and_new_not_built_row_fail`) and
`scripts/unit_contracts.py` (the projection section).

The `--mcp` IDL emitter supplies native Go codec companions and machine-readable
method/class metadata. `oa_api_describe` and `oa_api_read` expose the readonly
Rights, Logging and operator profiles listed in `projection.tsv`. Every read
resolves the exact public contract with the connection's native subject and
uses the existing generated client, argument decoder and result encoder.
Native results retain their `value` wrapper and typed outcomes. IPC-E2's
explicit refusal outcomes set `isError` and a top-level structured `outcome`.
Decoded native service errors use the generated IPC-E2 mapping. Tool results
retain the error record and generated answer text. JSON-RPC errors use the
mapped number and a neutral message. An unmapped native error uses the
internal number and logs one neutral line. Transport and uncertain errors are
returned without an automatic retry. Generic effects and Config remain Not built in
this first slice. Existing ergonomic tools retain their current behavior.
Held by: `mcp-gateway/gateway/api_test.go`
(`TestAPIReadNativeAdmissionClassesAndExactNumbers`,
`TestAPIPublicReadsUseNativeSubjectAndOperatorRefusals`,
`TestAPIProjectionMatchesGeneratedCatalogue`,
`TestAPIRefusalMappingUsesIPCOutcomeTable`,
`TestAPIReadTranslatesOnlyDecodedNativeServiceErrors`).

`projection.tsv` accounts for every native RPC method selected by the existing
public-definition and generation-target owners. A new unlisted method fails.
Methods in definitions generated only with `--no-ipc` are local primitives,
outside this RPC carrier inventory; they are not transport exclusions.
The `remote=local` exposure annotation still names a native RPC method and is
included. It does not grant a paired-computer or MCP caller authority.

The enrollment and model-setup tools compose narrower native calls. Their
presence does not project the complete Permission Request/Observe/ObserveQuestion, responder
RequestAnswering or Router Hosts APIs; those methods remain Not built in
`projection.tsv`. The four Asks list/answer tools pass every native method
argument and return its generated result under the connecting native principal.

The three AppModel tools use the generated `appmodel.thrift` codecs and native
`applications@3` client. Native mediation owns the kept manifest, class, Rights,
live ownership, inner keys, result bounds and audit. Exact generated answer text
preserves opaque JSON number forms; `structuredContent` provides its parsed
view. Non-success outcomes set `isError` under FAC-M15. Native wrapper refusals
retain their own outcome and reason with `isError: true`.

The adapter associates a caller operation with an opaque native request key
before dispatch using the existing bounded CAS state owner. The association
binds the OS account and executable, application, instance, context, epoch, tool
and caller's inner key. It stores no request body, result or effect state.
At most 1,024 associations fit in one 256 KiB file. Full or uncertain storage
refuses fresh keyed operations. Existing associations survive restarts and
native expiry; they are never evicted or reminted to escape an unknown outcome.
Keyless reads need no association. Native mediation decides validity and class
for keyless commands before effect dispatch. The six-tool message receiver
keeps its restricted inventory.

The private dedicated native-agent composition additionally exposes
`oa_messages_request_access`, `oa_messages_prepare`, `oa_messages_inbox_open`, `oa_messages_inboxes_list`, `oa_messages_send` and
`oa_messages_wait`. While its authenticated application presence does not have
that instance's inbox open, every tool, `oa_messages_inbox_open` included,
MUST answer the typed `unavailable` below and MUST NOT dispatch any other OA
call. The one exception is `oa_messages_inbox_open` reconciling an unknown
status within a current admission that no loss or refusal has ended. Every messaging tool uses its immutable native context
automatically, and `oa_messages_inbox_open` uses it when context is omitted.
Initialize instructions do not carry it, because a host may keep an earlier
connection's instructions after a reconnect. It is a fresh routing label for this child lifetime; vendor-session
mapping, reconnect recovery and idle wake remain separate acceptance.

The private `oa_messages_watch` query returns four core fields (`outcome`,
`context`, `revision`, `pending_until_unix_ms`), with additive optional fields including
`reply_until_unix_ms`, `awaited_replies`, `oldest_wake`, `reason` and `asks_wake`.
Consumers MUST validate known fields and accept unknown additions. An absent
reply hint is zero. `awaited_replies` counts wake-eligible local replies to
questions owned by this exact chat that were open when the reply was accepted
and are within both deadlines. The count supplies no permission, delivery or
acknowledgment. `oldest_wake` is the least opaque key in the same wake-eligible
set whose greatest key is `wake`. `asks_wake` is the ordered
key of the Asks occurrences this connection's enrolled program may answer
(asks ASK-R14) while its answerer is bound (MCPG-A7); it is empty when none is, and while the program is enrolled a
held watch lasts at most 15 seconds. The Claude Mod and the OpenCode plugin
wake an idle open chat once per greater key with the fixed pointer
`OpenAbstractions: a question is waiting for your answer.`. The optional closed-vocabulary
`health` input is an untrusted claim about this native connection's host
observer. `health_supported: true` advertises that input before a companion uses
it. A claim MUST NOT supply a target, body access, acknowledgment, permission,
routing, readiness, ownership, renewal or lease extension. Only existing
scheduled status upkeep may project the fixed claim text under current native
admission; recording it MUST NOT trigger upkeep. Its local C1 diagnostic remains
an untrusted claim when native projection cannot be confirmed. Host tool denial
MUST be honored, with OA status reported as unconfirmed rather than using an
alternate transport. Companion attempts remain sequential and natively bounded;
availability failures retry with capped backoff until host close, pause or
cancellation. Native refusal and invalid protocol end the receiving attempt;
connection recovery and permanent retirement follow the admission and Codex
receiver rules below.

A model can call every tool its host lists, `oa_messages_watch` included. The
watch inputs `turn`, `reserve_wake` and `wake_ticket` steer this inbox's wake
chain, so the gateway honors them only with `adapter_key`: the key the host
adapter registered for this child before any model turn. The Claude Mod
registers it on `oa_claude_session_start` after a plain start answers
`adapter: supported`. A plug's host piece passes it as `oa_chat_start`'s
`adapter_key`, or the plug's program hands it to the plug at start and the
plug latches it before it serves the first request; `oa_chat_start` then
answers `adapter: accepted`. The first key latches for the child's lifetime and a
different key is refused. `turn` without the latched key is refused always;
`reserve_wake` and `wake_ticket` are refused once a key is latched. No listed
tool input may be described as adapter-only (`scripts/unit_contracts.py`
`gateway` section). The wake prompt names a sender by an agent title only for
Setup's connector registration; another kept app reads by a plain-ASCII title
that names no agent, and anything else reads as no sender.

A plug's host piece calls `oa_chat_start` when a chat opens or is renamed,
and `oa_chat_end` when it closes. The plug serves and lists both only when
its Host reports that its host pieces call them (`HostChatLifecycle`); on
any other plug a call answers unknown tool and no adapter key latches.
`oa_messages_watch` is listed in every plug session. `oa_chat_start` takes `chat_title`,
`adapter_key` and `headers_watch: {watch, stop}`, all optional, and answers
`outcome` (`observed`, `invalid`, `refused` with `reason: adapter_key`,
`inbox_refused` or `lifecycle_form`, or `unavailable`), `context`, and `adapter: accepted` while a key is latched.
`headers_watch` asks the plug to push `notifications/openabstractions/headers`
with `{watch, state}` when the chat's headers change. It needs the call's
accepted `adapter_key` and a `watch` id that differs from that key; the
answer's `headers_watch` is `available` when the plug can push and the watch
id once a watch runs. `stop: true` ends the host's own earlier watch. A start
with `headers_watch` is never replayed to a successor helper.

A plug whose integration's host pieces of an earlier release call
`oa_<name>_session_start` or `oa_<name>_session_end`, `<name>` being its
catalogue name, serves those names as `oa_chat_start` and `oa_chat_end` with
the integration's own translation of the arguments and the answer. Once a
key is latched, the holder's start and end are accepted under either name,
another key or none on an end answers `refused` with `reason: adapter_key`,
and a start without a key binds the chat. A start without a key sets no
form; a keyed start fixes it. While no key is latched, a keyed start of the
other form answers `refused` with `reason: adapter_key` and latches nothing,
an end of the other form answers `refused` with `reason: lifecycle_form`, and
while no form is set an end of either form ends the binding. A successor
helper treats either end as the end of either start. The names are served
for as long as updates from 0.9.0 are supported.

An admitted, nonempty Claude composer prompt signals a person turn through the
keyed watch. An idle submission counts immediately. A submission that joins a
running turn waits for that turn's completion and its `ended` signal. The
gateway states an empty `TurnWake` before calling the local `PersonTurn` for
that exact inbox. An earlier runtime's `unknown_method` leaves the watch
available. Codex and OpenCode prompt events never reset a reply-loop count.

The dedicated native Codex composition alone additionally exposes the internal
`oa_codex_session_start` tool. Its input MUST be an empty object and its schema
MUST refuse arguments. It answers `observed` or `unavailable` and grants no OA
right, enrollment or vendor identity claim. The call lets the existing receiving
middleware observe independently supplied host `_meta.threadId`. The first valid
thread proven top-level binds the connection's receiving; the binding MUST never retarget or
restart while the connection lives. One helper serves a chat and its sub-agent
threads. A later call with missing, invalid or another thread's metadata leaves
the binding and its receiver running and is handled per call. Tools that are
not chat-bound run as before under the helper program's own rights; threads
gain no authority. `oa_messages_inbox_open`, `oa_messages_wait`,
`oa_messages_watch`, `oa_messages_send`, `oa_messages_reply` and
`oa_messages_prepare` act as the bound chat and MUST refuse such a call with
outcome `not_permitted` and reason "This thread isn't the Codex chat connected
to OpenAbstractions. Ask the main chat to send it." A refused send MUST NOT
become a note without a return route. Only the bound thread acts as the chat,
and no thread's wakes or inbox reach another thread. When receiving has ended
while the connection is open, the bound thread's inbox open, wait and watch
answer `unavailable` with reason "receiving ended for this connection; restart
the OA connection in Codex". Architect ruling 2026-11-22 in
`backlog/AB-1p.md`. Tool arguments and `session_id` MUST NOT supply this binding.
The shared generic gateway and other native-agent inventories omit this tool.
Held by: `TestCodexSessionStartProductionCompositionInventory`,
`TestCodexSessionStartPrivateToolUsesOnlyHostMetadata`,
`TestCodexReceivingForeignOrMissingMetadataKeepsTheBinding` and
`TestChaosCodexForeignThreadKeepsTheChatReceiving`.

Codex runs SessionStart hooks when a thread's first turn begins, and its
initialize and tools/list requests carry no thread. A restarted Codex Desktop
resumes the open thread and starts the helper with no turn. While no host
metadata has bound the connection, the Windows helper reads which processes
hold the thread writer locks in Codex's thread-writer-locks folder through the
Restart Manager, without opening them. It restores only while its parent
process started before it and at most two minutes before it, as on a restart;
an older parent may have started it for a new chat whose lock is not there yet,
and a younger one is a reused PID. When that parent, identified by PID and
creation time, holds exactly one thread lock, the helper binds that thread as
host correlation. Several, none, or another holder bind nothing. A per-thread
lock in the state folder keeps one helper on a thread: the restoring helper,
or the helper bound by host metadata, which retries it until it holds it. A
restore never replaces a binding, and later host metadata MUST name the same
thread. Native enrollment and message rights keep all authority. The bound
helper names its chat from the newest line of Codex's session index for
the thread and rereads it every 30 seconds. Held by:
`TestRestoreCodexThreadBindsTheParentsOnlyLoadedThread`,
`TestRestoreCodexThreadWaitsWhenTheLoadedThreadIsAmbiguous`,
`TestRestoreCodexThreadNeverReplacesABinding`,
`TestCodexParentEligibleOnlyJustBeforeTheHelper`,
`TestHoldCodexThreadWaitsForTheLockAndKeepsIt`,
`TestCodexLockHoldersNamesTheHoldingProcess` and
`TestFollowCodexThreadTitleCarriesARename`.

Architect ruling 3, 2026-11-22, Codex worker threads, is recorded in
`decisions/RULING-2026-11-22-codex-wake.md`.

The parent proof is the restore rule above: the parent holds that thread's
writer lock and no other. The session record is
`CODEX_HOME/sessions/YYYY/MM/DD/rollout-<time>-<thread>.jsonl`, found in the
day folders around the time the thread's UUIDv7 ID names. The helper reads only
its first line, at most 1 MiB, and opens no other Codex file. That line is
`{"type":"session_meta","payload":{...}}`, and a worker thread's payload has
`"source":{"subagent":{"thread_spawn":{"parent_thread_id":...}}}`,
`"thread_source":"subagent"` and a non-null `"parent_thread_id"`. A thread is
top-level when `payload.id` is the thread, `source` is a plain string and the
payload names no parent and no `subagent` thread source. A missing, unreadable
or different record proves nothing. A call from an unproven thread binds
nothing and is handled as another thread's call: its chat-bound tools refuse
with the reason above. `oa_messages_inboxes_list` from another thread answers
the bound chat's listing with no row marked `mine` and no `other_chats`;
`needs_permission` is unchanged. Held by:
`TestCodexSessionRecordNamesTopLevelThreads` and
`TestCodexWorkerCallingFirstLeavesTheRestartedHelperUnbound`.

A question to a retained Codex chat whose inbox is closed wakes that chat
through the Codex integration's own `wake` verb, as for every integration that
declares one. The runtime no longer starts a registered `codex-v1` recipe: a
0.9.0 `codex-v1` registration keeps its start permits, which carry to the
integration's wake when its name moves to the placed image. Held by:
`TestCodexFrom090WakesWithItsOwnSettings` and
`TestRetainedChatInboxReach`.

A sent result with reason `receiver_closed` adds "The receiving app is closed;
the message waits until it opens." A runtime that answers `<name>_closed` for
a catalogue app reads as `receiver_closed`. Held by:
`TestReceiverClosedTextNamesNoApp`.

Architect ruling 1, 2026-11-22, waking a Codex chat after its helper has
gone, is recorded in `decisions/RULING-2026-11-22-codex-wake.md`.

A closed Claude Code chat is resumed in place only while no Claude desktop
app or Claude Code CLI process (`claude.exe`) runs in this session: a missing
OA inbox proves no host absence. An unreadable process inventory counts as
running. While one runs, the `claude-v1` recipe answers in a copy: `--resume
<original> --fork-session --session-id <OA UUID>` in the original's folder,
held under the chat's context, whose helper (`--claude-resume-copy <OA UUID>`)
binds and reads the original chat's inbox. Later questions resume the same
copy while the original's session file keeps its change time; a changed
original is copied again. Every spawn names `--resume`. A Claude started
between the choice and an in-place spawn refuses that spawn (`claude_open`).
The resume accepts Claude Code 2.1.317 and every later 2.x release; an older
release or another major refuses with `cold_resume_capability_unavailable`.
The launcher reports the delivery `resumed` or `copy`. Held by:
`TestColdClaudeStartResumesInPlaceOrCopies` and
`TestColdClaudeResumeArgumentsAreOriginalSessionAndFixedReplyOnly`.

C1 installs/removes its exactly owned local SessionStart plugin through vendor
CLI plugin/marketplace commands. The person MUST review and trust it in Codex
`/hooks`. Its separate `session_start` status is `absent`, `installed`,
`unavailable` or `preserved`; hook failures MUST preserve the ordinary MCP
connect/status/disconnect outcome. Status with no hook marker MUST run no plugin
commands. Changed/unowned vendor entries and caches MUST be preserved, including
unknown entries left after factory reset. Startup/resume hooks are best effort;
installed first-start ordering and host metadata remain separate acceptance.

The native chat adapters MUST open their original source through typed
InboxOpenChat with an empty ChatBinding. Independently supplied host chat
metadata binds one canonical inbox scoped by native account, enrolled program
and host chat ID. InboxOpenChat verifies the exact source context and instance
in the same native process, then returns the runtime-allocated canonical context.
The helper declares that context before repeating the claim to open receiving.
A newer claimant ends the prior chat claim and original source occurrence;
other chats sharing its Applications instance remain live. Unbound sources remain send-only.
ApplicationPresence.Interfaces supplies no chat ownership or suppression.
SendChat retains the actual source owner while directing replies to that route.
Invalidation and EOF cancel and join only that helper's receiving association
and withdraw its exact instance. Queues and other occurrences remain intact.
The generic service filters receiving advertisement through the typed current
native instance and context. Same-agent
multiple-context discovery defers default selection to the native service;
distinct applications still require explicit selection. Live names use an
available owning-host descriptor; unavailable names remain unnamed. A second
app-server is never started to poll titles. The native service owns
permission-filtered title selection, including duplicate-title conflicts.
Chats of one program that share a title are listed with the time OA first
bound each chat, which stays through host reconnects and runtime restarts
(`TestMessagesChatReconnectKeepsListedTitle`).
Claude correlates its documented stdio child CLAUDE_CODE_SESSION_ID with the
Mod's independently obtained session ID. A stale child after clear or implicit
resume remains unbound until the host replaces it. Missing titles remain unnamed.
A model's `oa_messages_inbox_open`, `oa_messages_wait`, `oa_messages_prepare`
or `oa_messages_reply` that reaches the helper before the Mod has bound its
chat waits for that binding within the call's admission wait, then answers
from the bound chat; the host's own watch answers `unavailable` at once
(`TestClaudeInboxOpenBeforeBindingWaitsForTheChat`).
The bound Claude helper also names its chat from its session's transcript in
Claude Code's projects folder: the session's newest custom title, else its
newest Claude-made title, read every 30 seconds when the file changed from
where the last read ended, its tail first. A transcript without title lines is
read once, and afterwards only as it grows. A rename reaches OA's listing
without a person message.
The Mod's lifecycle title is applied when it changes, so its repeated older
title never reverts a rename. Held by
`TestClaudeTranscriptTitlePrefersTheSessionsCustomTitle`,
`TestClaudeTranscriptTitlesReadOnlyNewLines` and
`TestClaudeRenameReachesNativeClaimFromTheTranscript`.
Private Claude lifecycle start returns an opaque child/association generation
from adapter-lifetime memory. The Mod echoes that fixed metadata and the exact
returned launch session ID for scoped end. A session mismatch retires only that
generation and prevents later receiving starts on the child. Ordinary scoped
end permits reopening with a fresh generation. Empty, missing, stale or mismatched
teardown metadata closes nothing; EOF still cleans up the owned child. No
caller-supplied ID establishes a native chat binding. Unknown teardown completion
supplies no proof that the native association ended.
Held by `TestChaosCodexRoutingBoundAdvertisement` and
`TestVersionedReceiverDiscoveryPreservesExactTargetAndAmbiguity`.
The helper lives for its whole MCP stdio connection (owner, 2026-11-01): it
serves MCP from the first byte, and only the host closing stdio or the process
being stopped ends it (ruling 2026-11-26, 1). Its presence lease is 30
seconds. A runtime that accepts applications@3 Hold keeps it for the life of
the helper process with no renewal: the helper's process exit or the Hold
connection's end releases it, and revoked announce authority answers the Hold
at once. Each tool call still proves its inbox afresh, and a routing change or
a waiting tool call renews on demand. Without a Hold the lease is renewed every
10 seconds. Closing the MCP connection ends that association and withdraws the
instance. Each presence call (resolution aside)
runs until the end of the lease it protects: the new lease for a first
admission, the current confirmed lease for a renewal. A caller that leaves at
that deadline ends the runtime's work on the call. A chat receiver's renewal
proves its source admission once, then announces and opens its chat inbox. Until the first admission, and after any loss, every tool answers
`isError` with `outcome` `unavailable`, `state` `connecting`, `reconnecting`,
`not_turned_on` or `refused` and a plain `detail`. `not_turned_on` answers while
the runtime refuses the chat's inbox with reason `app:not_turned_on`: the chat's
app is on this computer and not turned on in this account. Its `detail` is
"<App title> is not turned on in OpenAbstractions yet. Open OpenAbstractions, go
to Apps and press Turn on next to <App title>. This chat continues by itself
after that.", where <App title> is the `title` of the app's application
manifest, the title of its row on the Apps page. Turn on changes the account's
registration enrollments; the runtime then publishes its readiness again, and
each parked chat tries its admission once more with no request of its own.
`oa_messages_inbox_open` answers that case with `outcome` `unavailable` and
the same sentence. A plug that does not know a state treats it as
`reconnecting`; a call on a supervised connection first waits
up to 10 seconds for re-admission, and a Send or Reply up to 30 seconds. One
deadline covers that call's waits for its chat receiver and for the
connection. While a call waits, the presence owner retries at once and then
every second. Losses include a runtime that is down,
restarting or asleep, a reset pipe, a lapsed lease, a decode refusal and a tool
call's failed inbox proof. A recoverable loss leaves the instance's lease to
lapse, so senders read `receiver_lapsed` and never `receiver_withdrawn` (a
closed chat) while it re-admits, and keeps the same process, MCP connection and
context: a fresh Announce and InboxOpen, after the same service resolution as at
start, open that context under a new instance, retried with backoff from one to
30 seconds. The runtime lets the same process take its context back from its
own older instance at once; another process still reads `held`. After a
runtime restart the runtime treats the helper's chat as reconnecting until it
re-admits or exits (FAC-PRES3). A Send or
Reply already admitted runs to the runtime's answer when admission is
suspended meanwhile; the host's own cancellation still ends it. Re-admission
MUST reuse the same application label, context and process; the service MUST
derive the program and its enrollment from that
process, never from the helper. Only an enrollment verdict is final: Announce,
InboxOpen or InboxOpenChat `forbidden` that `forbidden` from the next attempt, a fresh Announce and
InboxOpen one second later, confirms; InboxOpen or InboxOpenChat `ended`;
and the runtime binding the chat to another context. Transport,
decode and service errors, cancellation, an untrusted server, resolution
failures and every other outcome are losses. A final verdict withdraws the
instance, stops presence and receiving, and parks the helper. Explicit person
revocation and a chat takeover or changed context remain terminal across
updates. An ambiguous admission refusal may re-admit the retained chat once
after a verified published image or runtime generation change. A runtime IPC
EOF keeps host stdio open and waits for a native generation signal. The helper
writes one stderr line naming the terminal verdict and the step that
received it. Its lifecycle row records phase `admission_end` with the verdict
as cause and `last_loss_step`, and receiving `stopped` with reason
`admission_refused`. Every tool answers `isError`, outcome `unavailable`,
`state` `refused`, with a detail naming the verdict, the step and the next
step: the person allows the program again in OA, then starts a new chat or
restarts the OA MCP server. The helper keeps serving until the host closes
stdio or the process is stopped; a later stdio close records `connection_end`
on the same row. A later enrollment does not revive the parked connection (the
person can revoke the direction, VISION 2026-10-31). The runtime answers
`unavailable` when it cannot read the caller's account, program, process or desktop session for a call, and `forbidden` only for
established facts it does not accept. The confirmation exists because one
`forbidden` can still come from runtime state a fresh attempt replaces, such
as an instance the runtime no longer knows after a restart between the two
calls. `last_loss` holds cause words only; an Announce `forbidden` or
`unavailable` is `announce_forbidden` or `announce_unavailable`, and a loss no
narrower cause names is `error`. `last_loss_step` holds the
step: `resolve`, `source_proof`, `announce`, `inbox_open` or
`chat_inbox_open`. A lease nobody renewed is `lapsed`. A context another holder
keeps for longer than one lease length, or a runtime answer this helper's
decoder refuses as an unknown field (version skew), is retried every five
minutes with `state` `refused`; a held context is never taken over while it is
held. The Codex wake receiver joins each stopped run and starts again with capped
backoff once native admission is current. A first forbidden header observation
ends that run and requires another observation after admission is current; a
successful admitted page clears this confirmation streak. A second forbidden
observation before a successful page, or an authorization verdict that is
terminal across generations, retires receiving for this connection. Connection end or missing,
invalid or changed thread metadata also ends receiving. A temporary observation
or queue failure preserves the binding and its queued-or-unknown progress.
On a verified replacement runtime, a pre-receipt chat that OA first bound no
earlier than the current Keep is re-admitted under that Keep at its original
address, with its inbox, and gains that Keep's receipt. A boxed OpenCode
launcher chat has no start record; it is re-admitted the same way when the
person kept the helper before OA's first launcher roster could exist. Any other pre-receipt
chat has unproved Keep lineage and can return a typed allocation of its single fresh inbox. The original
address stays archived with readable history. The same host session starts a
fresh receiver and watches from the new inbox's own cursor. An existing
receipt for a different Keep, a real takeover, and a different host chat
remain terminal across runtime changes.
A resumed, forked or compacted host chat gets a new chat ID. When the host's
own session record of the new chat names its predecessor (a Claude
transcript's `derived-from` line with a `resume`, `fork` or `compact` entry, or
a top-level Codex rollout's `forked_from_id`), the helper sends it as
`InboxOpenChat`'s trailing `predecessor` argument on a session whose Describe
result admits it. An older runtime opens the chat at its own address. The runtime honours it on the chat's first binding
only, for a predecessor of the same account, program and Keep receipt that no
other chat has continued and that holds no open inbox. The new chat then
receives at the predecessor's address, with its waiting messages. The
predecessor's own later binding gets its single fresh address and the old row
lists as history. A title, folder or timing never names a predecessor.
Messages output records `Page`, `InboxPage`, `Inbox`, `Header`, `Message`,
`RemoteOrigin`, `InboxChange`, `ChatInboxChange`, `SendResult` and `StopResult`
accept additive fields. Known required fields, types, enums and bounds retain
their validation. Nested `MessageRef` and `OriginClaim`, request, claim,
identity and authority records remain closed. `PrepareResult` stays closed
because its exact `SendRequest` is retained for explicit submission.
Previously compiled closed
Messages readers require a helper update before receiving newer observation
fields; changing the server schema cannot change those binaries.

A connector update publishes over a running helper (owner R16, 2026-11-09).
The runtime keeps identifying that helper as it was first identified until
it exits. A runtime that starts after the move identifies the helper the
same way (FAC-PRES2). On Windows a dedicated helper whose image path differs from the
path it started from keeps the host's stdio and hands the connection to the
published connector at that start path. A dedicated helper or a plug does
this; a plug hands it to the program now at the path it started from (owner, 2026-11-10: a person never
restarts an agent app to fix messaging). The gap while Setup has moved the
old copy and the replacement file is still absent keeps the chat waiting
without starting a launch cooldown. The candidate is opened with links
refused and held without write or delete sharing until the started process
is confirmed to run that same file. The runtime identifies the successor when
it connects, and rights decide its standing (`ImageStanding`); a refused
successor gets no inbox and is stopped, and the moved helper keeps serving.
The successor starts with the arguments and environment
the helper started with, before the OpenCode owner removed its adapter key.
It receives the host's recorded `initialize` and `notifications/initialized`
when the host's protocol has them, and the latest session binding call
(`oa_claude_session_start` or `oa_opencode_session_start`) that the old helper
answered `observed`; `oa_claude_session_end` drops it, and an end with
`retire` stops every later replay. A successor that does not answer the
binding `observed` within 10 seconds is stopped, and the handover is retried
after 30 seconds. The answers to these replays never reach the host. A final
admission refusal that establishes revocation, actual takeover or changed
context fences every later handover of that connection. An ambiguous
`inbox_forbidden` or `announce_forbidden` parks the helper until a native
notification and fresh proof establish a published image or runtime change.
It may then try one handover with the retained binding and full native
admission. A fresh refusal waits for the next generation. The readiness
notification grants no authority. See OA5801, OA5803 and OA5805 in
`decisions/RULING-2026-11-30-removals-and-handover.md`.
Host tool calls during the switch answer at once
`OpenAbstractions updated this connector and is moving this chat to it. Try
again in a few seconds; nothing was done.`; later host lines go to the
successor, and the old process relays whole lines of at most the stdin line
limit both ways and holds no admission. The successor's first message read acknowledges the
page the old process showed the host; a page the host was not shown is
offered again. A Send the old helper answered
uncertain, matched as the gateway reconciles it (a one-call Send by receiver
and content, an explicit Send by `idempotency_key`), is answered by the relay
after the handover with `unknown` and `OpenAbstractions reconnected since this
send, so its outcome cannot be reconciled on this connection. Do not send
again; tell the person the outcome is not known.`; it never reaches the
successor. The successor's own claim of the same chat ends the moved helper's
claim at the runtime (`ended`). When the successor ends, the moved helper ends
its MCP connection; when the host closes stdio, the moved helper closes the
successor's stdin and ends after it. A runtime restart, upgrade or lapsed
lease needs no handover: the supervisor re-admits the same context, as above.
Held by `mcp-gateway/gateway/internal/agentconn/agent_handover_test.go`,
and `mcp-gateway/gateway/internal/agentconn/agent_handover_process_windows_test.go`.

The runtime's opaque ordered Page.wake owns eligibility. Adapters compare its
UTF-8 bytes with a durable per-binding submitted high-water and forward only a
nonempty greater key. Header rows, revisions, outgoing events, terminal states
and elapsed time supply no additional eligibility. Codex retains this receipt
in its protected native helper state; Claude uses documented durable $.store
under its host-session/native-context binding. A final native observation at
submission drops adapter-held stale pointers. The high-water is reserved before
the vendor call so an unknown acceptance cannot be replayed after restart.
Both adapters retain one outstanding pointer per bound thread. Its opaque
adapter-local wake ticket clears only after a successful native body Wait
presents that exact ticket for its bound program/chat/context. Manual reads
clear nothing, except a Codex slot whose pointer the host deleted unread. A
30-minute lease permits one replacement only for a strictly higher wake.
A Codex chat holds at most one OA wake in its host queue. Before the helper or
the runtime start queues a pointer, it deletes every OA wake pointer still
queued in that thread through the app-server's experimental
`thread/queue/list` and `thread/queue/delete`; other queued inputs stay. A
read by the chat while a pointer is held withdraws the OA wakes it covered: a
body Wait without that pointer's ticket, or an inbox open or a reply that
leaves nothing unread. When the host deleted the held pointer, its slot clears
and the high-water rises to the newest incoming wake key the read covered. A
failed withdrawal writes a log line and the new pointer still queues. Held by:
`TestCodexBusyChatHoldsOneQueuedWake`, `TestCodexChatOwnReadLeavesNoStaleWake`,
`TestCodexReplyWithdrawsWakeOnceAllRead` and `TestCodexTicketedReadKeepsHostQueue`. A definitive Mod admission drop may durably record host-local
knownDrop evidence and retry the same unexpired ticket through native Refresh;
the evidence is cleared before another possibly effective submit. Unknown or
accepted calls retain their slot. Model arguments cannot claim no submission.
The protected ledger bounds receipts to256 and64KiB. At capacity it evicts the
oldest receipt without a live outstanding slot; an evicted binding may wake
once again. Live/unknown slots survive capacity pressure and ordinary helper
exit/restart. Initial receiving allocation awaits the original source's
recoverable admission; final admission still retires it.
A pointer the vendor already accepted before ACK may cause one delayed empty
turn; it says to check the inbox and stop when nothing is new.
Hosts end helpers without closing stdin;
another helper's next write marks such a row `gone`. Held by:
`mcp-gateway/gateway/internal/agentconn/agent_connection_chaos_test.go`,
`mcp-gateway/gateway/internal/agentconn/agent_helper_process_test.go` and
`mcp-gateway/gateway/internal/agentconn/agent_presence_readmit_test.go`.

Every gateway composition, the plain generic gateway included, recovers a
panic in a request handler or middleware (`gateway.GuardServer`): a
`tools/call` answers `isError` with `outcome` `unknown`, another request an
error, and the connection stays open. Every composition reads stdin through
the line guard: a line that is not one JSON value is answered with JSON-RPC
error -32700, and a batch, a line that is not a JSON-RPC message, or a line
longer than 1 MiB with error -32600. The answer carries the request's id when
the line names a method and its id can be read, else id null. Each such line
is reported on stderr, an overlong line is read to its newline without being
kept, and the connection stays open. A dedicated helper that handed its
connection to a successor answers a host request the successor stopped
reading before it took with error -32603.
The `state` and `detail` members of the typed `unavailable` answer and the
panic answer's `unknown` outcome are additive public MCP surface (coordinator
disposition, 2026-11-01). Model-turn completion
has no separate lifecycle hook. Explicit host reconnect starts a fresh native
source context; its receiving context remains runtime-owned. A fresh source
supplies no uncertain-send receipt continuity. Unknown-send reconciliation through
an identical key/content also requires the original source context. A closed
connection therefore requires explicit outcome review before any resend.
Held by: `mcp-gateway/gateway/messages_test.go`,
`mcp-gateway/gateway/internal/agentconn/agent_mcp_test.go`, `mcp-gateway/gateway/internal/agentconn/agent_presence_test.go` and
`mcp-gateway/gateway/internal/agentconn/agent_presence_readmit_test.go`.

That same admitted native composition exposes `oa_asks_request_answering`,
`oa_asks_list_answerable`, `oa_asks_list_choices`, `oa_asks_answer` and
`oa_asks_answer_choice` through the existing `abstraction.asks/responder@1`
client; the three answering tools follow MCPG-A7. These tools are also listed by the shared generic gateway, whose
native subject remains subject to MCPG-A3 and the service's typed refusals.
The admitted composition's native caller remains the kept helper. Registration grants no
enrollment; RequestAnswering requests the normal person-only permission.
The shared generic gateway subject remains subject to MCPG-A3; this native
composition uses its separately admitted kept helper subject.
The authenticated principal is that native launcher. The same-account
organisational boundary authenticates no upstream vendor application, model or
parent. R3 applies to the service-proven parties, actual target publisher/file
and verified via metadata; it promises no universal OA-publisher refusal for
all adopters. R7 foreign-code exclusions and person-only enrollment remain.
The service rechecks Rights, enrollment, parties, tier, options and expiry
on each list/answer. Inputs select only bounded cursors, page limits and
record/option identifiers, and accept no authority claims. Returned question
and option text is untrusted. Unsupported services return an error without
fallback or automatic retry. Watching and idle wake remain separate.
Held by: `mcp-gateway/gateway/asks_test.go` and the existing Asks/runtime
responder admission tests.

**[MCPG-T2] `--help` lists the inventory.** `openabstractions-mcp --help` MUST
list every tool of the shared generic `tools/list` and no other. The private
native-agent composition's additional tools require the admitted lifetime above.
Held by:
`scripts/unit_contracts.py`, which reads the help's tool lines, and
`mcp-gateway/gateway/internal/agentconn/main_test.go` (`TestHelpInventoriesToolsAndAuthorityBoundary`).

**[MCPG-T3] Tools only.** The gateway MUST advertise tools and nothing else:
no roots, resources, prompts, sampling, elicitation, subscriptions, MCP Apps,
remote transport or callback into the host. Held by:
`mcp-gateway/gateway/server_test.go` (`TestProtocolMatrixAndCuratedToolList`).

**[MCPG-T4] One catalogue.** The gateway's tools and the OpenCode plugin's OA
tools MUST come from one generated catalogue, which also writes `--help`, the
README table and the installer's description. Untestable here: the tool list
is hand-written in `gateway/server.go`, `main.go` and `README.md`; CC-26 with
P-J4 generates them and removes the plugin's second catalogue.

## Admission

**[MCPG-A1] The gateway's principal is its executable.** OA binds the
gateway as the program that runs it, through the native transport (IPC-P1).
Its authority is the rights rules written for that executable's absolute
path. MCP `clientInfo`, request `_meta`, a parent process id anyone reports
and tool arguments MUST NOT select an OA subject or grant a right. Only the
runtime's own process records name the launcher a connector answers as
(asks ASK-R15, MCPG-A7). Held by:
`mcp-gateway/gateway/server_test.go`
(`TestForgedClientMetadataCannotChangePrincipalOrAuthorizeEffect`).

**[MCPG-A2] The gateway subject.** Every agent application without an
enrolled launcher of its own that starts the same gateway executable shares
one subject, named "gateway subject" in this contract, in rights and in the
Panel. Activity shows the proven program and the `clientInfo` name as "(name
reported by the app)". Two separately authorized principals need two
executables the native boundary can tell apart; a second `--state-dir` alone
gives no identity isolation. Held by, for separate principals:
`mcp-gateway/gateway/server_test.go`
(`TestSeparatePrincipalsRejectCrossScopeHandle`). Untestable here, for the
Activity wording: P-J15 and W1-14 show the gateway subject's rows.

**[MCPG-A3] The gateway subject holds no standing permit.** A call through
the gateway subject MUST NOT match a standing permit for `edit`, `commit` or
`spend`; each such call asks the person. The gateway subject MUST NOT be
enrolled as an answerer, and a question admitted on behalf of a call through
the gateway is answered by the person until the admission records a bound
initiator. No assistant answers a question about its own action. Untestable
here: answerer eligibility moves to asks in W1-14, and its scenario is an
`edit` proposal through the gateway while OpenCode is enrolled, which
OpenCode's `Answer` reads `forbidden` for.

**[MCPG-A4] An agent program gets its own subject.** An agent program whose
own launcher the person kept (P-J15) MUST reach OA as itself, and a standing
permit the person writes for that one program applies to it alone. Held by:
`serve/application_agent_enrollment_windows_test.go`
(`TestApplicationAgentNativePeerUsesCurrentKeptProgramSubject`) and
`serve/application_v3_gateway_windows_test.go`
(`TestApplicationV3GatewayNativeAgentClassRecheckedForReplay`) for native source
receiving, alongside the native Messages inbox lifecycle and original-enrollment
controls. P-J15 owns
installed host binding and receiving; a source fixture supplies no live host or
idle-delivery claim.

**[MCPG-A5] One asking bound per gateway.** The gateway subject's bound on
the questions it may raise MUST be shared by every agent host that launches
the gateway. Untestable here: the per-program asking bound is asks' (CONV-Q1);
W1-14 holds it.

**[MCPG-A6] Published content is marked untrusted.** A content block carrying
text an application published MUST carry
`_meta["org.openabstractions/untrusted"] = true` and
`annotations.audience = ["assistant"]`. A field declared `secret` never
carries a value. Held by: `mcp-gateway/gateway/messages_test.go`
(`TestMessagesToolsOnlyOnOwnedBackend`) for the private Messages consumer's two
marks and random delivery boundary; `mcp-gateway/gateway/appmodel_test.go`
(`TestAppModelCatalogueAndRawRecords`, `TestAppModelMalformedOuterRecordsRemainTyped`,
`TestAppModelResultPreservesMarkedRawJSON`) for AppModel result marks, exact JSON
text, parsed number forms and typed refusals; `serve/application_v3_gateway_windows_test.go`
(`TestApplicationV3GatewayNativeSecretRefusalAndAudit`) for the native AppModel
secret-value refusal. The native Messages adapter uses generated message codecs
and sanitized OA attribution; generic shared backends offer no Messages tools.
Untestable here: broader W3-14 published-content marking remains pending under
the existing "Published content is untrusted" requirement in
`research/release-0.8.0/PLAN.md`. These checks cover the Messages and AppModel
constructors, without a coverage claim for every other published-content path.

**[MCPG-A7] Connector helpers cannot use the existing answering services.**
A connector never lists `oa_asks_request_answering`, `oa_asks_answer` or
`oa_asks_answer_choice` through `tools/list` or `oa_tools_more`. A call
answers `isError` with the text "Answering is being moved to a safer check."
before admission or any OA service. The runtime also refuses older helpers
and produces no Asks wake (ASK-R15, question 32). On Windows an agent helper
still holds the process that started it, opened while it is running and
created before the helper. The private responder-wait read retains evidence
for A-1. Other tools continue to follow their existing rules.
Held by: `mcp-gateway/gateway/asks_test.go`
(`TestAsksAnsweringUnlistedAndRefusedUntilBound`, `TestAsksAnswerToolHints`),
`mcp-gateway/gateway/internal/agentconn/asks_answering_test.go`
(`TestHelperWithoutALauncherRefusesAsksAnswering`) for the Claude, Codex and
OpenCode helpers, `mcp-gateway/gateway/internal/agentconn/asks_launcher_windows_test.go`
(`TestLauncherHeldPinsTheProcessThatStartedIt`) and
`mcp-gateway/gateway/internal/agentconn/asks_wake_test.go` (`TestMessagesWatchWakesNoUnboundAnswerer`).

## Reply-only turns (S5)

**[MCPG-R1] A peer-started turn is reply-only.** A turn OA starts in a chat
because another agent's message arrived MUST be reply-only until the person
allows more, in the words of the architect ruling
`decisions/RULING-2026-11-22-S5-reply-only.md`. The 0.8.1 parts are built:

- The gateway marks the inbox's turn at the adapter's keyed wake
  reservation, at a read that confirms a wake key, and, for Codex, at a body
  read while the queued pointer is held. The adapter's keyed turn signal or
  the 30-minute wake lease ends the mark; the model cannot end it. A wake
  waits until the chat is idle; if a person's prompt entered first, the wake
  is put back and marks nothing. The mark is
  set on the wake prompt's own message id, and a tool call is limited only
  when its assistant message answers that prompt (the host's parent message id). A
  person's prompt that arrives during a woken turn is normal for every step
  that answers it; calls already running stay limited. Without a proven step
  association a step in a previously woken chat stays limited. While the mark stands, every OA tool outside the ruling's list is refused before admission
  with the ruling's reason. `oa_messages_reply` may answer a local message
  the helper remembers from an exact sender chat read during the live mark.
  The last 256 local body reads are kept through mark changes, with only
  their message IDs, sender programs and contexts. A helper restart clears
  them. A paired message can be answered only in the mark that read it.
  `oa_applications_command_call` passes only
  an app-model read tool or a command the kept manifest classes read or
  reveal. `oa_messages_send` passes to the sender chat of a local peer
  message the turn read: the program and context of its `from` and
  `from_context`, a note or question, with a `reply_to` only to a remembered
  local message from the exact destination chat. A reply does not renew the
  mark. The runtime still checks the current account and receiving chat,
  expiry, question state and loop limits. The one-call form may leave out the context when the turn read
  from one chat of that program, and Prepare then picks that chat. The
  backend checks the exact chat Prepare chose before it sends and answers
  `forbidden` with reason `reply_only_thread` for any other. A send to anyone
  else, a new thread, a withdrawal and a paired route stay refused.
  `oa_messages_prepare` sends nothing and passes. A refusal tells the agent
  to end its turn and tell the person when asking cannot change it; three
  refused calls in a row write one warning to the log.
  (`messages_reply_only.go`, `gateway/reply_only.go`)
- The receiving program's rule `abstraction.facade/application.message_full_tools`
  on the sender chat `app:<sender>/chat/<chat>`, or on `app:<sender>` for
  every chat, lifts the mark. The gateway decides it as that program;
  `oa_messages_watch` reports the live answer as `peer_full_tools` while a
  mark stands. Full use needs a rule for every sender chat the turn read; a
  sender on a paired computer is marked `remote:<from>`, which no local rule
  names, so its turn never gets full use.
- A refused agent calls `oa_messages_request_full_tools`, which a reply-only
  turn keeps. It asks about one sender chat per call. The gateway calls the
  runtime's `Messages.RequestFullTools` with `ask`, which raises the
  receiving program's ordinary first-use question on that sender chat. The
  tool answers `allowed`, `pending` with the question id, `not_allowed`,
  `unavailable` (a paired sender, or no runtime) or `not_reply_only`. With a
  live mark but no sender the result is `unavailable` and no question is
  asked. Missing or expired marks confer no permission. The host hooks lift
  their limits the same way. Another chat of the same sender
  stays reply-only. A keyed wake reservation starts a new mark. Older
  keyless Claude and OpenCode adapters can add senders to a live mark.
  Codex reserves through its wake ledger. Its `oa_messages_watch` refuses
  adapter reservation fields, and `oa_messages_wait` still takes its wake
  ticket. A live mark always refuses answering asks, answering choices and
  requesting answering rights. A full-tools Allow leaves that rule in force.
  Listing asks remains available.
- **Known limit, person-started turns**
  (decisions/RULING-2026-11-28-s5-person-turn.md). A peer message body read
  in a turn the person started does not restrict that turn's tools. The body
  stays framed as untrusted text with its sender named, and the host's own
  approvals govern the tools. A peer's text can still steer what the agent
  does in that turn, within those approvals.
- The Claude Mod (`claude-plugin/hooks/register.js`) marks the turn its
  wake pointer starts and refuses every tool outside the list through its
  `tool.call` hook. Read, Glob and Grep pass only inside the chat's
  working directory after the host resolves links; a working directory that
  is a drive or file-system root or a home folder allows none, and the
  refusal says so. A turn is reply-only exactly when the Mod submitted its
  prompt as a wake pointer it validated: the ticket it reserved and the
  pointer text it holds for that ticket. Every other prompt that enters,
  whatever its origin (`composer`, `sdk`, `bridge`, a cross-session send,
  another plugin) or text, an imitated pointer included, starts a normal turn
  and ends the mark; delivered into a running woken turn, it ends the mark
  when that turn completes. A peer message read inside such a normal turn is
  the known limit below: untrusted text, not tool-restricted. The
  mark is kept per conversation in the plugin store across a reload. Full use is asked of OA again after every `oa_messages_wait`.
- The OpenCode plugin (`adopters/opencode/reply-only.js`) does the same
  through `tool.execute.before`, including the folder rule and the re-ask
  after every read. Its mark comes only from its own `promptAsync` pointer;
  the next busy turn it did not start ends it.
- Codex: OA enforces the rule on OA's tools only. Codex's built-in tools
  follow Codex's own approval policy. An ordinary Codex body read reports
  the live mark's `peer_full_tools` choice at the top level and in separate
  assistant guidance outside the peer text. The queued pointer is unchanged.
  An OA refusal names the tool that can ask for more access.
- A cold start of Claude for a peer message keeps its fixed reply-only
  profile (`agent_cold_resume.go`): no built-in tools and only the Messages
  reply tools. The pair rule does not widen it in 0.8.1.

Held by: `mcp-gateway/gateway/internal/agentconn/messages_reply_only_test.go`,
`mcp-gateway/gateway/internal/agentconn/messages_reply_only_thread_test.go` (the thread rule for Codex,
Claude and OpenCode through the production server),
`mcp-gateway/gateway/internal/agentconn/messages_reply_only_promotion_test.go`
(`TestReplyOnlyPromotionAllowsOneThreadFor24Hours`),
`serve/messages_full_tools_windows_test.go`,
`mcp-gateway/gateway/connector/claude-plugin/hooks/register.test.mjs` (S5 tests),
`adopters/opencode/test/reply-only.test.mjs`,
`monitor/rights_message_tools_test.go`,
`serve/messages_full_tools_catalog_test.go` (the receiver-only decision with the runtime's real policy).

## Errors and outcomes

**[MCPG-E1] OA outcomes are tool results.** An OA refusal or outcome word MUST
reach the host as a tool result with `isError: true`, the word in its
structured content as `outcome`, and the refusal record when the refusal has
one (IPC-E2). Gateway protocol failures use JSON-RPC errors. Generic API reads
also use JSON-RPC errors for decoded native service errors that map to a
JSON-RPC number under IPC-E2, including the internal fallback in MCPG-T5.
Held by: `mcp-gateway/gateway/api_test.go`
(`TestAPIReadTranslatesOnlyDecodedNativeServiceErrors`).

## Bounds

**[MCPG-B1] Bounded calls.** The gateway MUST run at most eight calls at once
and refuse a ninth at once. Each call has a two-minute deadline except
`oa_inference_complete`, which follows the accepted chat under the caller's
context. An explicit `wait_ms` bounds observation, with the working handle available
to resume on the connection. Progress notifications carry observed changes.
Caller cancellation or connection close cancels the accepted chat. Text
inference takes at most 65,536 input bytes and 4,096 output tokens, with
`max_output` defaulting to 1,024. Held by: `mcp-gateway/gateway/oa_test.go`
(`TestFoldCompletionBoundsAllRetainedFields`,
`TestFoldCompletionStopsAndCancelsOversizedIteratorEarly`) for the output
bounds. Untestable here, for the eight-call and deadline bounds: no test
saturates the server; CC-26's catalogue declares the bounds as data and its
test holds them.

**[MCPG-B2] Curated listings.** Application discovery is read-only and omits
executable paths, start guidance and activation recipes. OA filters each
snapshot for the gateway's own principal. Held by:
`mcp-gateway/gateway/applications_test.go`
(`TestApplicationsOutputIsCuratedAndBounded`) and
`mcp-gateway/gateway/server_test.go`
(`TestApplicationDirectoryUsesFixedPrincipalAndHonorsCancellation`).

**[MCPG-B3] Hosting is explicit.** Durable generation takes `hosting:
"local"` with no credential, or `hosting: "hosted"` with a credential name.
Every other combination is refused for good with a sentence that says what
to send instead. Text inference takes `hosting: "local"`, or hosted with a
credential name. Held by: `mcp-gateway/gateway/job_routing_test.go`
(`TestJobRequestRoutesLocalWithoutCredentialAndHostedWithIt`,
`TestJobRoutingRefusalsSayWhatToSend`).

## Handle records and durable work

**[MCPG-H1] Handle records.** Submission MUST write a random opaque handle
record, atomically and synced to disk, before it submits. The record holds
the exact OA endpoint binding, logical owner, contract, guarantees and
request identity, and no prompt, result, credential, provider header or
secret. Held by: `mcp-gateway/gateway/native_integration_test.go`
(`TestNativePrincipalsAndDurableRecoveryThroughMCP`).

**[MCPG-H2] A stable request key.** Submission MUST take a caller-chosen
`request_key`. The same key with the same specification reconciles the saved
identity; the same key with a changed specification is refused. Held by:
`mcp-gateway/gateway/native_integration_test.go`
(`TestNativePrincipalsAndDurableRecoveryThroughMCP`).

**[MCPG-H3] Disconnecting cancels nothing.** An MCP disconnect MUST leave
accepted work running; cancellation is the explicit cancel tool. A handle
from another principal is refused. Held by:
`mcp-gateway/gateway/server_test.go`
(`TestAcceptedJobSurvivesMCPDisconnectAndCancelIsExplicit`,
`TestSeparatePrincipalsRejectCrossScopeHandle`).

**[MCPG-H4] Diagnosis reads one handle.** The diagnosis tool reads one known
handle under the gateway's own authorization and returns its state, a
classified failure and fixed guidance. It returns no prompt, result,
credential name or free-text failure message, and changes nothing. Held by:
`mcp-gateway/gateway/oa_diagnose_test.go`
(`TestDiagnosisExposesTypedFailureOnly`,
`TestDiagnosisMapsUnknownProviderCauseToOther`).

**[MCPG-H6] One picture tool.** `oa_image_generate` MUST make or edit one
local picture as a durable job (`MCPG-H1`, `MCPG-H2`, with a gateway-made request
key that the permission retry reuses) and save it under the person's account
in `<Pictures>/OpenAbstractions/image-<local time>.<ext>`. The Pictures folder
comes from storage `layout.ResolvePerson` (STO-L2, STO-L5); a refusal is
answered with its reason, and nothing is asked or started. With no `model`
the first candidate of the caller's effective `selectionPolicy`, by default
`oa-image-default`, is used. An edit names `inputImage` and an optional PNG
`mask`; their media types come from their first bytes, read through the
caller's content reader, and the job runs in edit mode; a missing policy answers `Pictures are not set up yet.` and a hosted
first candidate `Pictures are set to a hosted model, which this tool does not
use yet.` The call follows the job for at most 50 seconds and its whole
budget, the person's first-use answer included, is 55 seconds. A finished
picture is read by digest, verified by size, SHA-256 and media type, and
created exclusively; a taken name gains `-2` … `-20`, and no file is
replaced. The answer is `Saved to <path>. To edit it, pass inputImage
<digest>.` with `{path, digest}`; a picture still being made answers `Still
making the picture. Call oa_image_generate with handle "<h>" to wait for
it.` The same handle after its save answers the file already saved while it
holds the picture. A wrong argument is refused at once with `outcome: invalid`, `field`
and `allowed`. `oa_inference_job_submit` refuses a picture with `Pictures use
oa_image_generate.` Held by: `mcp-gateway/gateway/image_test.go` and
`mcp-gateway/gateway/job_routing_test.go` (`TestJobSubmitRefusesAPicture`).

**[MCPG-H5] The state folder.** Handle records live in the storage data class
location for the gateway. Untestable here: the default is still
`os.UserConfigDir()/OpenAbstractions/mcp-gateway` (Divergences); P2-5 moves
it and reconciles handles written under the old path, with its test.

## Versions

**[MCPG-V1] MCP protocol versions.** The gateway MUST accept MCP `2026-07-28`
and `2025-11-25`, and answer an offer of any other version with one of those.
Held by: `mcp-gateway/gateway/server_test.go`
(`TestProtocolMatrixAndCuratedToolList`,
`TestUnknownProtocolOfferNegotiatesExplicitSupportedVersion`).

**[MCPG-V2] The adapter's version is the release's.** The implementation
version the gateway reports MUST equal the release version it ships in. The
adapter version, the MCP protocol version and the OA service versions are
separate facts. Untestable here: the gateway reports `0.1.0-dev`
(Divergences); the release check that compares it belongs to the release
tooling, outside this package.

## Command line

`plugin claude install|update|remove --project ABS --state-dir ABS --claude ABS`
delegates personal setup for that project to the native Claude Code CLI's LOCAL
plugin/marketplace modes. Its selected local settings and private ownership
record must match before update or removal; shared project settings are preserved.
This opt-in package lifecycle supplies no session, permission, message-delivery
or wake proof. Held by: `mcp-gateway/gateway/internal/agentconn/claude_plugin_test.go@c926e63007`.

The Codex companion uses the selected native CLI's user-scoped MCP configuration,
shared by desktop, CLI and IDE. `connect codex --state-dir ABS --codex ABS_EXE`,
`disconnect codex` and `connections codex` read only the named entry through
`mcp get NAME --json`. OA never edits TOML or lists the account's other entries.
Positive private ownership and exact readback are required for idempotence and
removal; unknown, foreign or changed entries are preserved. Removal uses the
installed management image and can name a revoked/deleted saved target without
executing it. Vendor remove is name-based and cannot atomically exclude an
external edit after preflight. Saved setup supplies no connection, permission or
wake proof. Held by: `mcp-gateway/gateway/internal/agentconn/codex_setup_test.go@568ec30a35`.

**[MCPG-C1] Explicit command modes.** The default `openabstractions-mcp`
invocation serves stdio, with the existing `--state-dir ABSOLUTE_PATH` option.
`--help` prints usage, the tool inventory, authority boundary and supported MCP
versions to standard error and exits 0. `--check` is an opt-in bounded diagnostic:
it reports MCP connection separately from the read-only applications and cached
models probes, uses owned transient state and a trusted explicit endpoint without
activation, and exits within twenty seconds. Its zero exit requires both reads
and confirmed child cleanup; output contains counts and fixed error categories.

The additive `connect claude` and `disconnect claude` modes require `--project
ABSOLUTE_PATH --state-dir ABSOLUTE_PATH`, with optional `--claude
ABSOLUTE_CODE_CLI_PATH` and `--name NAME` (default `openabstractions`). They manage
only project-scoped Claude Code registration through its supported vendor CLI.
Disconnect also accepts `--registered-program ABSOLUTE_PATH`: a trusted management
image removes only the exact command owned by the existing marker/current entry,
without opening or executing that configured target. Connect refuses this flag.
The agent `connect` modes, the project plugin `install|update` modes and the
agent `update` modes accept `--helper-program ABSOLUTE_PATH --helper-key FILE_KEY`
together. They save that agent helper in the agent's settings. The gateway opens
the helper for its file identity, refuses it when the key differs, and never
starts it. Without the pair they save the gateway itself. An inactive ownership
record blocks no Connect. An active record whose exact entry is still in the
settings moves to the named helper. A failed setup command prints
`OA_AGENT_SETUP_ERROR <agent> <reason>` on standard error, where the
reason is `record`, `settings_file`, `foreign_entry`, `cli`, `not_saved`,
`helper`, `deadline` or `other`. An agent integration's own program serves
`--oa-instance`, `--state-dir ABSOLUTE_PATH` and an empty command line, and exits
2 with one line for any other.
The vendor CLI is the public configuration writer. Exact public project-record
readback and a bounded private ownership marker guard idempotence and removal;
foreign, changed or unowned same-name entries are preserved at preflight. The
vendor's name-based removal has no compare-and-delete: a replacement after
validation can be removed. Setup provides no atomic guarantee against external
concurrent configuration edits. Registration saved,
host approval/connection and OA capability access are separate facts. Removing
registration leaves job state and OA grants intact.

`connections claude --state-dir ABSOLUTE_PATH` reads the existing private setup
markers and their selected public project records. It emits bounded JSON saved
registration facts, including exact project/program file keys and saved names;
those keys are observations, not identity grants. It admits at most 128 entries
in that one state directory (one extra detects overflow), and returns at most
64 connections and 1 MiB of JSON.
Missing, changed, corrupt or over-bound ownership is unavailable, never a partial
empty-success claim. It creates no state, runs no vendor command and scans no
projects or agent profiles. It makes no host approval, live connection, permission
or Messages claim. A complete page exits 0; unavailable exits 1 with no current
connection claims. Held by: `mcp-gateway/gateway/internal/agentconn/claude_connections_test.go@c926e63007`.

An unavailable target image leaves its owned configuration visible with an empty
program key. That row supplies configuration-removal provenance only; it supplies
no native image identity, enrollment or execution authority. The installed
management gateway performs the existing positive-marker removal without opening
or executing that target. Held by: `mcp-gateway/gateway/internal/agentconn/claude_connections_test.go@c926e63007` and
`mcp-gateway/gateway/internal/agentconn/claude_setup_management_test.go@c926e63007`.

Unknown flags or arguments outside these explicit modes exit 2; recognized help
exits 0. A state folder that cannot be created, failed server or failed setup
operation exits 1. The default stdio form and existing state-directory behavior
remain compatible. Held by: `mcp-gateway/gateway/internal/agentconn/main_test.go`
(`TestHelpInventoriesToolsAndAuthorityBoundary`), `mcp-gateway/gateway/internal/agentconn/check_test.go`
and `mcp-gateway/gateway/internal/agentconn/claude_setup_test.go@c926e63007`.

## Divergences

The generic `oa_api_call` tool and generic effects are not built. The
existing bounded legacy adapters in the
tool table transform or restrict native arguments/results; they do not claim
complete generated method projection. `projection.tsv` lists those unbuilt
method projections honestly as `not_built`, rather than transport exclusions.
Its Not built rows reference `backlog/MCP-API-EMITTER.md` (0.9.0) and are
shrink-only against the existing merge-base owner: a new method cannot acquire
a new Not built allowance. Initial adoption is bounded by the public native
RPC methods already present at that merge base. Current exact generated
projections and real transport exclusions remain separately classified.

`oa_messages_prepare` is a private read-only MCP intent constructor for a new
question or note. It resolves friendly receiver labels through current native
authorized inbox discovery, refuses missing/ambiguous/refused discovery, and
constructs one complete existing Send input. A lifetime defaults to 600 seconds
and is bounded to 1..604800 seconds. Questions receive a future absolute
Unix-millisecond answer deadline no later than expiry. The existing random-key
and clock primitives are sampled once for the returned intent. The model retains
`send_arguments` before Send and passes that object verbatim, including on
explicit unknown-outcome reconciliation. Prepare sends nothing, grants nothing,
keeps no intent/dedupe store, and supplies no receipt or permission lease. A new
Prepare invocation constructs a new intent; it cannot reconstruct a previous
send after uncertainty. Existing Send validation, queue-before-open semantics,
native authority and receipt replay remain unchanged. When no inbox of the
receiver is live, Prepare's `reason` names the receiver context's most recent
presence end, `receiver_withdrawn` or `receiver_lapsed`, and only to a sender
whose message right is granted. The runtime keeps these ends in memory: after a
runtime restart a sender reads `receiver_unavailable` until a new end is
recorded.

`oa_messages_send` also takes a one-call form: `receiver` and `body`, with
optional `context`, `kind` and `subject` and no other field. The gateway runs
the same native Prepare on this connection and sends its exact request. A
Prepare outcome other than prepared returns unchanged, with `next` stating that
nothing was sent. When that Send's outcome is `unknown` or `unavailable`, the
connection keeps the prepared request, and the same one-call Send again
reconciles with those identical arguments; a settled outcome drops it. Every
uncertain Send result carries one assistant line naming that reconciliation.
Prepare's prepared result carries `next`, the one call to make now.

The dedicated native Messages access tool admits one stable-key permission
request and observes that admission within the active MCP call's existing
two-minute budget. It never resubmits admission while waiting. An Allow answer
is separate from its rule effect: reporting permitted requires a current Rights
decision and a live receiver inbox returned by the enforcing Messages owner.
Refusal, unknown/unavailable, caller cancellation and deadline retain their
meaning; a retained pending/answered result at the deadline supplies no grant,
delivery or idle-model wake. Friendly Claude/Codex labels select existing
registered receivers; native services retain all identity/enrollment authority.
The model discovers authorized inbox/context values through tools and never
asks the person for internal application names or connection tokens.

- The gateway reports version `0.1.0-dev` (`MCPG-V2`).
- The default state folder is under `os.UserConfigDir()` (`MCPG-H5`).
- The tool list is written by hand in three places (`MCPG-T4`).
- Product connection setup follows the selected host's supported mechanism;
  version-specific receiving and installed qualification remain separate.

## Not built

- `oa_api_call`, generic effects and every `not_built` method row in
  `projection.tsv`, tracked by `backlog/MCP-API-EMITTER.md` for 0.9.0.

- The generated tool catalogue shared with the OpenCode plugin (`MCPG-T4`;
  CC-26 with P-J4).
- The read-only help-desk tools `oa_runtime_status`, `oa_diagnose(ref)` and
  `oa_can(action, resource)` (P-J4). Each joins the inventory with its row.
- Per-program subjects for agent programs with their own launcher
  (`MCPG-A4`; P-J15).
- The untrusted-content marks (`MCPG-A6`; W3-14).
