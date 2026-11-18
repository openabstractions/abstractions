namespace * abstraction.facade.applications
include "appmodel.thrift"
include "facade.thrift"
include "registration.thrift"
include "../abstraction-download/request.thrift"
include "../abstraction-router/router.thrift"
include "../abstraction-asks/asks.thrift"
include "../abstraction-job/acceptance.thrift"

// The signed native application service. applications@2 stays byte-compatible.
encoding json {
 escape="minimal"
 indent="2"
 map_keys="utf8-bytes"
 numbers="integer-decimal"
 opaque="verbatim"
 terminator="newline"
 duplicate_keys="refuse"
 depth_limit="1000"
}
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: depth_exceeded(stage="grammar")
 6: duplicate_key(stage="grammar")
 7: duplicate_field(stage="structure")
 8: unknown_field(stage="structure")
 9: missing_field(stage="structure")
 10: bad_enum(stage="structure")
 11: bad_value(stage="structure")
 12: encoded_size(stage="structure")
 13: trailing_bytes(stage="document")
}

enum Outcome {
 1: applied
 2: page
 3: unknown
 4: stale
 5: conflict
 6: invalid
 7: forbidden
 8: unavailable
}(unknown="refuse",reader="act")

struct NamedApplicationTarget {
  1: required string name(length="1..64")
}(unknown_fields="refuse",doc="One registered application name. The receiving Facade owns lookup and native eligibility; a name supplies no identity or grant.")

struct CapturedAgentApplication {
  1: required string name(length="1..64")
  2: required string program(length="1..4096")
  3: required string file_key(length="1..1024")
  4: required string enrollment_revision(length="1..256")
}(unknown_fields="refuse",doc="Facade-owned current native agent image and person-Keep enrollment capture. Requesters cannot supply this evidence. Retained consent must revalidate it at effect application.")

struct AgentMessageResource {
  1: required CapturedAgentApplication sender
  2: required CapturedAgentApplication receiver
}(unknown_fields="refuse",doc="The exact named-agent-message@1 consent resource. Facade captures both native parties; it admits only One selection. Consent applies to the receiver's registered name slot through the existing exact message rule owner.")
enum ActivationOutcome {
 1: ready
 2: unknown
 3: disabled
 4: forbidden
 5: invalid
 6: launch_refused
 7: identity_refused
 8: not_ready
 9: unavailable
}(unknown="refuse",reader="act")
enum HostActivationOutcome {
 1: applied
 2: refused
 3: unavailable
}(unknown="refuse",reader="act")
struct HostActivationResult {
 1: required HostActivationOutcome outcome
 2: required string reason(length="0..4096")
}(document="true",unknown_fields="refuse",doc="Host-only standalone delivery document, read and written with its generated named codec on the existing owned private channel. applied requires an empty reason and means the owning UI activation handler finished delivery. refused/unavailable carry bounded untrusted detail. This record carries no context, revision, effects or job. The runtime independently owns every service ready/instance/started claim; RPC receipt or this host statement alone cannot establish readiness. Existing tools/call uses the declared application-local verb and its original schema-valid payload bytes. No transport or authority is introduced.")
struct RegisterRequest {
 1: required string program(length="1..4096",pattern="no_control")
 2: required string expected_revision(length="0..256",pattern="no_control")
}(unknown_fields="refuse",doc="Program locator for independently held signature-covered manifest extraction. Empty revision creates only; replacement requires the current revision. Actual source context chooses provenance. Own signed self-registration is limited to one unconfirmed entry and starts pending approval. Installation provenance alone grants no approval.")
struct ConnectExpectation {
 1: required string application(length="1..64",pattern="no_control")
 2: required string program(length="1..4096",pattern="no_control")
 3: required string sha256(length="64..64",pattern="ascii_name")
}(unknown_fields="refuse",doc="Setup's pin for one app: the name, program path and lowercase SHA-256 of the exact installed image. The runtime keeps it for ten minutes and one use. The pin grants no requested permissions.")
enum BoxSource {
 1: none
 2: declaration
 3: person
}(unknown="grant",reader="display",doc="Who set an app's box state (box-by-declaration ruling 2026-11-23). none: no adopter declaration and no choice of the person; the app runs outside a box. declaration: the adopter OA ships declares a box for the app it starts. person: the person's own choice through the Panel or openabstractions box app, which wins over the declaration. It labels the state and selects nothing; boxed carries the state. A reader shows a source it does not know without naming who set it (box state wire ruling 2026-11-23).")
struct ApplicationBox {
 1: required Outcome outcome
 2: required string application(length="0..40",pattern="no_control")
 3: required bool boxed
 4: required BoxSource source
 5: required string reason(length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="One app's box state: whether OA starts it in its box, and who set that. application is the box's app name, the <app> of box:<app>/<workspace>. page answers ReadBox and applied answers SetBox, each with the state now in force. forbidden, invalid and unavailable carry boxed false, source none, an empty application and a reason; they change nothing. Open: a later release adds optional members, and an older reader skips them (box state wire ruling 2026-11-23).")
struct BoxGrant {
 1: required string folder(length="1..1024",pattern="no_control")
 2: required bool read
 3: required bool picked
}(unknown_fields="grant",doc="One folder the person gave an app's box, kept until removed (box ruling O4). read is read and run access; otherwise change access. picked is true when the person picked it (GrantBoxFolder or openabstractions box grant) rather than allowed the app's request.")
struct BoxWorkspace {
 1: required string workspace(length="1..1024",pattern="no_control")
 2: required list<BoxGrant> grants(length="0..32")
}(unknown_fields="grant",doc="One box of the app, box:<app>/<workspace>, with its kept grants.")
struct BoxGrants {
 1: required Outcome outcome
 2: required string application(length="0..40",pattern="no_control")
 3: required list<BoxWorkspace> workspaces(length="0..8")
 4: required i64 omitted
 5: required string reason(length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="An app's boxes and their kept grants (ruling 2026-11-27 panel-declarations item 3). page answers ReadBoxGrants and applied answers GrantBoxFolder, each with the grants now in force. omitted counts the workspaces and grants left out: at most 8 workspaces with 32 grants each, and a path over 1024 bytes is left out. forbidden, invalid and unavailable carry no workspaces and a reason.")
struct PanelReading {
 1: required Outcome outcome
 2: required string application(length="0..64",pattern="no_control")
 3: optional registration.PanelManifest manifest(omit="absent")
 4: optional string digest(omit="zero",length="0..71",pattern="no_control")
 5: required string reason(length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="One registered app's kept Panel manifest (ruling 2026-11-27 panel-declarations ruling 0). page carries the kept document and its sha256:<hex> digest, or neither when the app declares none. unknown means no registered app has the name. forbidden, invalid and unavailable carry a reason.")
struct ChangeRequest {
 1: required string application(length="1..64",pattern="no_control")
 2: required string expected_revision(length="1..256",pattern="no_control")
}(unknown_fields="refuse")
enum ConnectOutcome {
 1: applied
 2: unchanged
 3: conflict
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct ConnectResult {
 1: required ConnectOutcome outcome
 2: required string revision(length="0..256",pattern="no_control")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse")
enum AgentEnrollmentState {
 1: none
 2: pending
 3: enrolled
}(unknown="refuse",reader="act",doc="Trusted directory state. Pending means a person-only question was admitted; it supplies no agent class. Enrollment grants no access, messaging or answering permission.")
struct AgentEnrollmentRequest {
 1: required string application(length="1..64",pattern="no_control")
 2: required string expected_revision(length="0..256",pattern="no_control")
 3: required bool enabled
 4: optional bool bind_catalogue_host(omit="absent")
}(unknown_fields="refuse",doc="Operator-only conditional enrollment intent for an existing native directory entry, including a legacy entry. The optional catalogue-host flag asks the runtime to verify and bind the official host from its own catalogue and installed image evidence. No program locator, manifest class or trusted identity is supplied by the caller. Empty revision creates only when no enrollment record exists. Enabling asks the person; disabling revokes without a new question.")
struct AgentEnrollment {
 1: required string application(length="1..64",pattern="no_control")
 2: required string program(length="0..4096",pattern="no_control")
 3: required string revision(length="0..256",pattern="no_control")
 4: required AgentEnrollmentState state
}(unknown_fields="refuse",doc="Authorized operator view of the current exact native program and enrollment revision. None with empty revision means no enrollment record. Pending is not approval. Legacy entries require no fabricated applications@3 Registration or signed server manifest.")
struct AgentEnrollmentResult {
 1: required Outcome outcome
 2: optional AgentEnrollment enrollment(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="page reads current state; applied records conditional intent, whose state may remain pending until an authenticated person answer. Refusals disclose no enrollment. Stale revision conflicts. Generic Keep and answerer enrollment confer no agent class.")
struct AgentUpdateMember {
 1: required string application(length="1..64",pattern="no_control")
 2: required string expected_revision(length="0..256",pattern="no_control")
 3: required string staged_program(length="0..4096",pattern="no_control")
}(unknown_fields="refuse",doc="Operator nomination of an existing enrolled connection and a staged replacement. Native service captures all identities; names and revisions supply no approval.")
struct AgentUpdateRequest {
 1: required list<AgentUpdateMember> members(length="0..8")
 2: required string source_program(length="0..4096",pattern="no_control")
 3: optional string undo_of(omit="absent",length="1..64",pattern="no_control")
 4: optional string review_of(omit="absent",length="1..64",pattern="no_control")
}(unknown_fields="refuse",doc="Bounded exact batch. Installed source and staged identities are captured and verified by the service. Equal intent reuses its person-only occurrence; changed input conflicts. undo_of nominates a new child intent under an authenticated native notification action, bound to exactly the parent's member set and retained prior bytes. It never reopens or changes the parent's terminal commit and admits no synthetic person occurrence. review_of locates a committed Undo child suppressing this exact source generation or a declined same-source intent, under the same current account, bindings and enrollment revisions and a subset of its members. It is mutually exclusive with undo_of, grants nothing, and always requests a new actual person-only Update/Not now question; it never classifies as maintenance. An identical replay reuses that question. Background requests leave review_of empty and retain Not now.")
struct AgentUpdateImage {
 1: required string application(length="1..64",pattern="no_control")
 2: required string program(length="1..4096",pattern="no_control")
 3: required string file_key(length="1..1024",pattern="no_control")
}(unknown_fields="refuse",doc="Service-captured staged identity for exact retained-intent recovery. Matching bytes alone never establish custody of an existing staging file.")
enum AgentUpdatePhase {
 1: staged
 2: committed
 3: ready
}(unknown="refuse",reader="act",doc="staged holds the exact prepared intent; committed means exact helper publication passed native Commit; ready means every member is enrolled, the registrations are current and each member's image pin names its staged image. A repeated Commit on a committed intent reaches ready once those three hold.")
struct AgentUpdateResult {
 1: required Outcome outcome
 2: required string intent(length="0..64",pattern="no_control")
 3: required string question(length="0..1024",pattern="no_control")
 4: required list<AgentEnrollment> enrollments(length="0..8")
 5: required string reason(length="0..4096")
 6: required list<AgentUpdateImage> staged_images(length="0..8")
 7: optional AgentUpdatePhase phase(omit="absent")
 8: optional i64 ready_unix_ms(omit="absent",range="1..9223372036854775807")
}(unknown_fields="refuse",doc="Prepare returns the retained exact intent and native person question, or retained Keep maintenance. Applied retained intents carry phase. ready_unix_ms is present exactly at ready and retains the service's immutable successful readback time in milliseconds since the Unix epoch. Completion notification follows only ready evidence. Commit consumes the actual person answer or retained Keep and exact published images; pending, changed or refused input grants nothing. An intent identifier is a locator, never an approval token.")
struct SignInStart {
 1: required bool wanted
 2: required bool runtime
 3: required bool presenter
}(unknown_fields="refuse",doc="This account's sign-in start, which the runtime's Applications-driven reconciler owns. wanted is true while the account has a confirmed application registration. runtime and presenter are true when that sign-in entry of this installation is in place for the account; presenter is false when the installation has no Panel. The record grants nothing and changes no entry.")
struct SignInStartResult {
 1: required Outcome outcome
 2: optional SignInStart state(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="page carries state. Refusals carry no state. unavailable is a platform without sign-in integration, an isolated runtime, or an entry the runtime cannot read.")
enum SetupOutcome {
 1: asked
 2: already_set_up
 3: cannot_run
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct SetupResult {
 1: required SetupOutcome outcome
 2: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="asked: the person is asked in OpenAbstractions' own setup question, or already is; the answer is the person's and is never reported here. already_set_up: this machine serves the use's pick and the account's chat default selects it. cannot_run: no catalogue entry for the use fits or is served on this machine, and reason states the figures; or no presenter watches, and reason says OpenAbstractions' popup host is not running. No outcome reports a download decision.")
struct SetupRequest {
 1: required string id(length="1..64",pattern="no_control")
 2: required string use(length="1..16",pattern="no_control",rust.name="setup_use")
 3: required string application(length="1..128",pattern="no_control")
}(unknown_fields="refuse",doc="One pending setup request: an opaque id, the use and the requesting app's display name. It carries no program, account or grant.")
struct SetupRequestRead {
 1: required Outcome outcome
 2: optional SetupRequest request(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="page carries a pending request newer than after, or none when the wait ended without one. Refusals carry no request. This result carries no question answer or presenter lifecycle.")
enum SetupReceiptOutcome {
 2: started
 4: completed
}(unknown="refuse",reader="act",doc="Presenter-only setup lifecycle. started admits the runtime's person-only Asks setup.models occurrence; completed follows a successfully finished step. A person's answer travels only through Asks operator@1, never a presenter receipt. No state grants permission, enrollment or installation authority.")
struct SetupPresenterReceipt {
 1: required SetupReceiptOutcome outcome
 2: required string occurrence(length="0..64",pattern="no_control")
 3: required string request(length="0..64",pattern="no_control")
 4: required map<asks.CatalogueSlotName,asks.CatalogueSlotValue> facts(length="0..32")
 5: required string key(length="0..48",pattern="no_control")
}(unknown_fields="refuse",doc="Authenticated native operator's presenter state, never a person's answer. started requires a presenter-minted 48-character lowercase hexadecimal key, empty occurrence and strict setup.models catalogue facts from the frozen native plan, and names the received app request or empty request for a fresh Settings start. Facts contain model/plan references and at most16 target rows; Asks owns title, instruction and disclosures. Existing directory targets require their exact current program/revision; an explicitly unregistered target allows only empty revision and stays unregistered until independent Confirm. Retain the key and identical facts/request for explicit reconciliation after a lost reply; the Book replays the same question. A changed request conflicts. completed names the current Asks question id and requires empty key/request/facts. Runtime derives cooldown solely from the Book's not_now answer and answer time. No display fact grants authority.")
struct SetupStepReport {
 1: required Outcome outcome
 2: required string reason(length="0..4096")
 3: optional string question(length="1..64",pattern="no_control",omit="absent")
}(unknown_fields="refuse",doc="page after started carries the runtime's person-only Asks setup.models question id. The native presenter reads and answers that exact occurrence through operator@1 AnswerQuestionIfPending. completed carries no question. Refusals carry no question. This locator grants nothing.")
struct ActivateRequest {
 1: required string application(length="1..64",pattern="no_control")
 2: optional string verb(length="1..64",pattern="no_control",omit="absent")
 3: required json payload(length="2..65536")
 4: optional string context(length="1..128",pattern="no_control",omit="absent")
 5: optional bool default_verb(omit="absent")
}(unknown_fields="refuse",doc="Payload is a JSON object of at most65536 encoded bytes conforming to the declared verb schema. Context is a local routing key, never a live epoch or authority. Unknown/ambiguous supplied context is invalid/context; unknown verb is invalid/verb. An omitted verb with default_verb true selects the sole currently eligible routine verb inside Activate. Empty or omitted verb without that opt-in, or zero or multiple eligible verbs, return invalid/missing_verb. A nonempty verb with default_verb true returns invalid/verb. Absent context may reuse an owned instance/share an authorized start. Unowned GUI remains visible and commands unavailable/owned_host; no implicit duplicate GUI or attach token.")
struct Query {
 1: required string application(length="0..64",pattern="no_control")
 2: required string cursor(length="0..256",pattern="no_control")
 3: required i32 limit
 4: required i32 wait_ms
}(unknown_fields="refuse",doc="Application filter or empty, limit1..64 and wait_ms0..30000. Caller-filtered epoch cursor; permissions, revision and lease expiry rechecked during wait and before return. Empty cursor answers immediately; stale restarts from empty. Hidden entries/changes remain undisclosed. No activation.")
struct Change {
 1: required Outcome outcome
 2: required string revision(length="0..256",pattern="no_control")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="Register, Update and Remove answer an outcome, the registration's revision and a reason. An empty reason comes with applied, and with a refusal whose authority check answered it. One of these words. asks: The question service is not running; register again once OpenAbstractions has started fully. capacity: The account holds the most registrations it keeps; the person removes an app before this one registers. changed: The program's image, manifest or name changed while the person was asked; register again from the current copy. declaration: The new manifest drops a declaration that limited who may call a command; the person keeps this revision in the Panel. identity: The program's signer, image or title differs from the copy the person kept; the person connects the new copy in the Panel. image_unread: The program's image could not be read before the call ended; register again with more time. installer_expectation_expired: The installer's expected revision is past its time; run the installer again. manifest: The embedded manifest does not decode or breaks its rules; fix it with openabstractions app check. manifest:request:looser: The manifest asks for wider requests than its earlier revision; ask for the same or narrower requests. manifest_owner: The registration store is not open yet; register again once OpenAbstractions has started fully. message_binding: The app's message inbox could not be bound; register again. name: Another app holds the name, or the person blocked it for this app; pick another name. name_pending: The person is asked whether to connect this app; register again after the person allows it. name_unread: The installed integration's name is not read yet; register again shortly. panel: The embedded Panel manifest does not decode or names another app; fix the Panel manifest. persistence: The registration could not be saved; register again. program: Another copy of the program holds this registration; register from that copy or let the person move it. protected_name: The name belongs to an OpenAbstractions integration and the program is not its trusted image; pick another name. removed: The person removed this app; it registers again after the person connects it in the Panel. removing: The registration is being removed; register again after the removal finishes. revision: The expected revision is stale; read the registration again and send its current revision. revision_or_persistence: The registration changed or could not be saved; read it again and repeat the call. script_host: The program is a shared script host such as an interpreter; register the app's own program. shared_gateway: The program is OpenAbstractions' shared gateway, which registers as no app; register the app's own program. signed_source: The program image has no trusted signature or changed after it was read; sign the program and register from its installed copy. source: The caller may not register or change this app; the app registers itself, or an operator program does it. state: The requested state is not one the call accepts or the entry's state does not allow the change; read the registration and send a valid state. unconfirmed: Another registration of the same program waits for the person's answer; register again after the person answers. unsigned_source: An operator program may not register an unsigned program; the unsigned program registers itself.")
struct Page {
 1: required Outcome outcome
 2: required string cursor(length="0..256",pattern="no_control")
 3: required list<registration.Registration> registrations(length="0..64")
 4: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="Dynamically pack complete caller-visible registrations into the actual canonical native reply of at most1MiB, up to the requested limit. Cursor resumes at the first omitted complete registration; no partial record or truncation. If one authorized complete registration cannot fit, return unavailable with reason bound:reply_bytes and no entries instead of an apparently empty successful page. reason is empty on page/stale; other refusals use the existing outcome/reason owner. A stale cursor carries no entries; caller-filtered cursors and bound refusals disclose no hidden names. @2 safe directory projection stays readable.")
enum OwnRegistrationState {
 1: pending
 2: kept
 3: disabled
}(unknown="refuse",reader="act")
struct OwnRegistrationKeep {
 1: required string question(length="1..128",pattern="no_control")
 2: required string requested_revision(length="1..256",pattern="no_control")
 3: required string committed_revision(length="1..256",pattern="no_control")
}(unknown_fields="grant",doc="The exact question and the two revisions of the committed Keep. A prior receipt does not describe a changed registration.")
struct OwnRegistration {
 1: required string name(length="1..64",pattern="no_control")
 2: required string revision(length="1..256",pattern="no_control")
 3: required OwnRegistrationState state
 4: optional OwnRegistrationKeep keep(omit="absent")
 5: optional list<registration.ProviderFacet> providers(omit="zero",length="..16")
}(unknown_fields="grant",max_encoded="1048576",doc="A caller's own registration. Keep is present only for the exact committed Keep revision. A legacy record may have no recoverable receipt. providers are the caller's own provider facets as recorded, with the models and recipes the person hosts with it.")
struct OwnRegistrationPage {
 1: required Outcome outcome
 2: required string cursor(length="..256",pattern="no_control")
 3: required list<OwnRegistration> registrations(length="..64")
 4: required string reason(length="..4096")
}(unknown_fields="grant",max_encoded="1048576",doc="Complete bounded snapshot of registrations belonging to the native caller's exact program. A stale cursor or refusal carries no records. No operator directory or grant is returned.")
struct ActivationResult {
 1: required ActivationOutcome outcome
 2: required string instance(length="0..128",pattern="no_control")
 3: required bool started
 4: required string reason(length="0..4096")
 5: optional string title(length="1..256",omit="absent")
}(unknown_fields="refuse",doc="title is the kept application's display name, present once the request named a kept application. Unknown signature/platform support refuses with typed identity_refused or unavailable. ready requires exact process/account/session/runtime epoch/revision and owned private channel. Lost ownership closes mediation/new dispatch. Remove/disconnect never kills user GUI or independently accepted work; uncertainty never replays it.")
struct OpenRequest {
 1: required ActivateRequest request
 2: optional i64 wait_ms(omit="absent",range="0..600000")
}(unknown_fields="refuse",doc="An Activate request and the caller's own wait for the person's answer to an open question. wait_ms caps the runtime's 40-second default and is not part of the request the receipt and the question bind.")
struct OpenResult {
 1: required ActivationResult result
 2: optional string question(length="1..64",pattern="no_control",omit="absent")
 3: optional string handle(length="1..64",pattern="no_control",omit="absent")
}(unknown_fields="grant",doc="An Activate answer and the open question that outlived the call (architect ruling 2026-11-22). question and handle are present together, only when result is not_ready with reason consent: the open waits for the person's Allow. question is the Asks question id, which stays until the person answers, for at most 24 hours, or until the requester's enrollment ends. handle names this pending open. An Allow given later performs that exact open once as the requester; its result is an Activity row, and DescribeOpen reads the handle's state. Neither grants anything.")
struct DescribeResult {
 1: required Outcome outcome
 2: optional appmodel.ApplicationListing answer(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="answer is present exactly for page. Enforce the final native wrapper at most1MiB: a listed entry the generated writer refuses is left out whole, a list that overflows is cut where it overflows, and each omission is logged with its field path. A fault outside every list is unavailable with reason field:<path>:<why> and no answer. Native forbidden/unknown/unavailable carry no answer. A nested application refusal preserves its canonical meaning; successful mediation asserts no domain effect.")
struct CommandsResult {
 1: required Outcome outcome
 2: optional appmodel.CommandListing answer(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="answer is present exactly for page. Enforce the final native wrapper at most1MiB: a listed entry the generated writer refuses is left out whole, a list that overflows is cut where it overflows, and each omission is logged with its field path. A fault outside every list is unavailable with reason field:<path>:<why> and no answer. Native forbidden/unknown/unavailable carry no answer; nested canonical application refusals retain their meaning.")
struct CallResult {
 1: required Outcome outcome
 2: optional appmodel.Envelope answer(omit="absent")
 3: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="answer is present exactly for applied mediation and holds exactly the tool's expected answer member. Enforce the final native wrapper at most1MiB; oversize is unavailable/bound:reply_bytes with no answer. Native forbidden/unknown/unavailable carry no answer. applied means a mediated reply was received, including an application refusal; it asserts no domain effect.")
struct CallWithDetailResult {
 1: required Outcome outcome
 2: optional appmodel.Envelope answer(omit="absent")
 3: required string reason(length="0..4096")
 4: optional string detail(omit="zero",length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="A Call answer and the application's one sentence beside its cause (architect ruling 2026-11-27, by_person and detail outside the published records). outcome, answer and reason are Call's. detail is present only when the answer's reason is app:<word>: at most 256 bytes of UTF-8 with no control characters, holding no value the caller sent in a declared secret field (FAC-M5, FAC-M11). It is untrusted application text from the application's own fixed wording.")
struct ActivationConfiguration {
 1: required facade.ApplicationDescriptor expected
 2: optional facade.ApplicationActivationRecipe activation(omit="absent")
}(unknown_fields="refuse",doc="Conditional activation-only configuration for an operator-controlled legacy descriptor. The expected full descriptor supplies no authority. Absent activation disables startup. Native operator/manage authority and current exact-image enrollment are independently checked. Signed-manifest entries refuse. No launch, enrollment answer or permission is created.")
struct LocalHostDeclaration {
 1: required string base(length="1..128",pattern="no_control")
 2: required list<registration.Modality> profiles(length="1..16")
 3: optional i64 job(omit="absent",range="1..9223372036854775807")
 4: optional string wire(omit="zero",length="0..64",pattern="no_control")
 5: optional string models_wire(omit="zero",length="0..64",pattern="no_control")
}(unknown_fields="refuse",doc="A kept app's loopback HTTP listener and profiles. job is a handle value in the exact calling process. The receiver can duplicate it with query access alone. Owner, generation and epoch come from the native binding and its kept registration. wire names the protocol the listener speaks. Empty means the protocol of the server kind named after the calling app. models_wire names the protocol its model list and loaded models are read through: one of abstraction.router models_wires, or empty for that kind's, or the wire's own model list. The runtime reads a value outside models_wires as empty; a server read another way is reached through its package's provider. job is a Windows job handle; elsewhere omit it.")
struct DeclareLocalHostResult {
 1: required Outcome outcome
 2: required string reason(length="0..128",pattern="no_control")
}(unknown_fields="refuse",doc="Applied means the runtime verified the listener and retained a declaration for the calling connection and kept epoch.")
struct LocalHost {
 1: required string base(length="1..128",pattern="no_control")
 2: required list<registration.Modality> profiles(length="1..16")
 3: optional string wire(omit="zero",length="0..64",pattern="no_control")
 4: required i64 pid(range="1..9223372036854775807",local="pid")
}(unknown_fields="grant",doc="An app's running server as the runtime verified it: its loopback address, the kinds of work it serves, the protocol it declared and the process that listens. Empty wire means the protocol of the server kind named after the app. Before each connection a reader checks that the listener on base still belongs to pid; OA's provider kit does this check.")
struct LocalHostObservation {
 1: required Outcome outcome
 2: required string cursor(length="..256",pattern="no_control")
 3: optional LocalHost host(omit="absent")
 4: required string reason(length="..128",pattern="no_control")
}(unknown_fields="grant",doc="page is the current state: host is present while the app has a verified server and absent while it has none. stale: the cursor came from an earlier runtime; read again with an empty cursor. unknown: no registered app of that name. forbidden: the caller is not one of the app's programs and lacks application.read on app:<name>. invalid: a malformed argument. unavailable: the runtime cannot read the record now. Only page carries a host.")
typedef string IntegrationLabel(length="1..64",pattern="no_control")
typedef string IntegrationUpgradeCode(length="1..64",pattern="no_control")
struct Integration {
 1: required string name(length="1..64",pattern="no_control")
 2: required string title(length="1..64",pattern="no_control")
 3: optional string signer(omit="zero",length="0..256",pattern="no_control")
 4: optional bool self_registers(omit="zero")
 6: optional string download(omit="zero",length="0..512",pattern="no_control")
 7: optional string core_min(omit="zero",length="0..64",pattern="no_control")
 8: optional string core_below(omit="zero",length="0..64",pattern="no_control")
 9: optional list<IntegrationLabel> labels(omit="zero",length="0..8")
 10: optional string application(omit="zero",length="0..64",pattern="no_control")
 11: optional list<IntegrationUpgradeCode> replaces(omit="zero",length="0..8")
}(unknown_fields="grant",doc="One integration OpenAbstractions knows (ruling 2026-12-13 agent-roster 4). name is the app name its declaration registers. title names the agent to the person. signer is read by no runtime: the runtime proves a helper image by its own release signer. self_registers lets the entry's own helper image, carrying the release signature, register the name; otherwise only the operator path with the person's Keep registers it. application is the app name the entry's package registers; only an image that package placed holds it, and its helper image file is that name, with .exe on Windows. An entry without application names no agent helper. download is the publisher's page. core_min and core_below bound the runtime versions the integration supports. labels is read by no runtime: a person's other words for an agent come from its application manifest. replaces lists the UpgradeCodes of earlier Windows packages the integration's package takes over; when that package is installed for the machine, each account's runtime removes a per-user product of a listed UpgradeCode in the account's own context as an upgrade, after the app connected. An entry protects its name and grants no right, enrollment or Keep.")
struct Integrations {
 1: required list<Integration> integrations(length="0..64")
}(unknown_fields="grant",doc="The signed integration catalogue integrations.json, shipped from installer/integrations/ (ruling 2026-12-13 agent-roster 4). Setup offers and installs its entries; the runtime protects their names. Names are unique. A catalogue grants no right, enrollment or Keep.")
service Applications {
 AgentUpdateResult FindAgentUpdate(1:AgentUpdateRequest request)(remote="local",readonly="true",doc="Existing operator reads an identical retained batch, or discovers the retained intent referenced by named members when source_program, expected_revision and staged_program are empty. Discovery is read-only and discloses only service-captured identities. Unknown intent admits no question, creates no state and authorizes no file adoption. Prepare requires all three fields nonempty.")
 AgentUpdateResult PrepareAgentUpdate(1:AgentUpdateRequest request)(remote="local",idempotent="true",doc="Existing application.manage operator prepares one exact native person-only Update/Not now batch Keep. Existing enrollment stays unchanged while pending. Captures old, staged and installed source identities and revisions in the existing CAS owner. No host trust or capability grant. A batch that meets ASK-R12 is captured as maintenance and admits no person occurrence; otherwise the existing Update/Not now batch Keep applies. review_of is an operator nomination from the person's explicit Update press, bound to a current committed Undo child suppressing exactly this source generation or a declined same-source intent and a subset of its unchanged members. It always asks a fresh actual person-only Update/Not now question, grants nothing, never classifies as maintenance and is mutually exclusive with undo_of. Exact retries reuse their question. Background requests omit review_of and stay silent after Not now.")
 AgentUpdateResult CommitAgentUpdate(1:string intent(length="1..64",pattern="no_control"))(remote="local",idempotent="true",doc="Existing operator finalizes only the retained intent whose exact native occurrence the person answered Update, or whose retained Keep authorizes maintenance. Rechecks source, published images and unchanged registrations before atomic enrollment. Exact helper publication reaches committed. A Commit on a committed intent reaches ready once every member is enrolled, the registrations are current and each member's image pin names its staged image, and it retains ready_unix_ms. Completion notification follows only ready, with Undo while prior bytes are retained. Undo creates a separate child intent; the original terminal commit is never reopened. Changed or uncertain input refuses; caller supplies no synthetic answer or proof. When the installed source has changed since prepare, Commit finishes each member whose registered program already holds exactly its staged image, under the same answer, and releases every other member with its enrollment and image pin unchanged; nothing more is placed from that intent, and Undo offers only the finished members.")
 facade.ApplicationChange SetActivation(1:ActivationConfiguration request)(remote="local",idempotent="true",doc="Compare the expected complete legacy descriptor and replace only activation. An already matching requested result reconciles without another change. Preserve the same kept native identity, enrollment revision, message grants and live presence; pending, removed, replaced or uncertain identity refuses. Partial-write recovery admits only the same conditional request and remains closed until completed. applications@2 Register remains create-only.")
 facade.ApplicationChange ReconcileActivation(1:facade.ApplicationDescriptor expected)(remote="local",idempotent="true",doc="Resume only the existing durable activation Before/After transition for the exact currently observed full legacy descriptor under current native operator/manage authority, unchanged kept image and original person Keep. Reuse the stored canonical SetActivation request and its writer checks. A cleared or replaced marker cannot be recreated by reconciliation. No pending transition returns conflict with reason activation_not_pending and makes no edit; after successful clearing a repeated call can return that conflict, so effect idempotency does not promise identical results. Missing applications retain unknown and stale expected descriptors conflict. No launch, grant, registration or new approval occurs. applications@2 is unchanged.")
 facade.ApplicationChange ConfirmReceiverStart(1:string recipe_digest(length="64..64",pattern="ascii_name"))(remote="local",idempotent="true",doc="Confirm only this actual native calling occurrence of a current runtime-admitted owned receiver child for the exact lowercase SHA256 recipe digest. The handler additionally requires exactly64 lowercase hexadecimal characters. The runtime rechecks its canonical question/attempt, current recipe/enrollment, person consent and pair reservation. applied always carries empty instance and reason; it grants no reusable token, starts nothing and makes no readiness or delivery claim. Repetition for the same live occurrence creates no start or budget charge. A different PID/birth or sealed generation, account/session, image, digest, revoked or uncertain admission refuses. The helper still requires the runtime-owned framed initialization and one start dispatch before vendor preflight. Unsupported ownership and older runtimes fail closed.")
 AgentEnrollmentResult ReadAgentEnrollment(1:string application(length="1..64",pattern="no_control"))(remote="local",readonly="true",doc="Read current enrollment as the native caller. The application's own enrolled program and existing application.manage operator authority retain the program path. Another application requires application.read on app:<name> and receives an empty program. Native directory and person-answer owner supply state; request labels establish no class or authority. SetAgentEnrollment, PrepareAgentUpdate, CommitAgentUpdate and FindAgentUpdate remain operator-only.")
 AgentEnrollmentResult SetAgentEnrollment(1:AgentEnrollmentRequest request)(remote="local",idempotent="true",doc="Existing application.manage operator authority conditionally requests explicit person-only agent Keep or revokes current enrollment. Equal pending intent reuses its actual question. Pending admission is separate from enrollment. Replacement, removal, disable and uncertainty revoke classification. No rights or answerer permissions are granted.")
 Change Register(1:RegisterRequest request)(remote="local",idempotent="true",doc="CAS registration from actual held signed program. Equal current input does not create another registration; stale revision conflicts. Requires existing register_self or manage authority and preserves source precedence. No grants or provider removal cascade.")
 facade.ApplicationChange AskConfirmation(1:string application(length="1..64",pattern="no_control"))(remote="local",idempotent="true",doc="Reuse existing application.self_registered Ask owner, actual native authority and Keep/Remove/expiry semantics. A pending question replays; this call creates no new approval authority. Deprecated in 0.9.1: it answers applied for a registered name and unknown otherwise, raises nothing, and leaves with the service's next version.")
 Change Remove(1:ChangeRequest request)(remote="local",idempotent="true",doc="Conditional removal fences future mediation and legacy conflicts. Requires existing application.manage authority. Does not terminate applications, cascade provider removal or cancel accepted work.")
 facade.ApplicationChange Announce(1:string key(length="1..128",pattern="no_control"),2:facade.ApplicationPresence presence)(remote="local",idempotency_key="key",doc="Reuse existing application.announce and bound native program/account/kernel-session/epoch semantics. Key replays the original result and expiry; a fresh heartbeat uses a fresh key. Claims never authenticate private stdio. Persist native-subject/method/canonical-body binding before dispatch; recheck authority before protected replay. A name the caller's program does not hold answers forbidden with reason app:not_held: no registration names it, another program holds it, or the named instance belongs to another program, account or session; the three answer alike.")
 facade.ApplicationChange Withdraw(1:string application(length="1..64",pattern="no_control"),2:string instance(length="1..128",pattern="no_control"))(remote="local",idempotent="true",doc="Withdraw only bound program/session's current instance under existing announce authority. No process termination or descriptor removal.")
 facade.ApplicationChange Hold(1:string application(length="1..64",pattern="no_control"),2:string instance(length="1..128",pattern="no_control"),3:i64 wait_ms(range="0..30000"))(parked="preflight deadline presence=facade.ApplicationPresence",parked_answer="outcome=applied",remote="local",idempotent="true",doc="Hold the caller's own current instance while this call waits, under the existing application.announce authority and the bound native program, account, kernel session and epoch that renewal requires. While the call waits the instance does not expire. The instance ends, recording no clean exit, when the caller closes the connection carrying this call or when the announcing process exits. The call answers applied when wait_ms ends with the instance current, and its lease runs again from that answer; stale at once when the instance is not current or ends for another reason; forbidden when announce authority is removed while waiting, which ends the instance; unavailable with reason hold_limit when the runtime holds its limit of instances, and then the caller renews with Announce before lease_ms runs out. A later Hold of the same instance takes it over and the earlier call answers applied. Sent parked (IPC-A5), as the generated client sends it on a kept local session, it has no wait end: one Hold keeps the instance for the life of the process with no renewal, and it answers only with one of the outcomes above. When the runtime stops, the connection ends; the caller announces again after the next runtime starts. An earlier applications@3 answers unknown_method; its caller renews with Announce. A caller the runtime does not accept answers forbidden with one reason: caller:another_account, the program runs as another account than OpenAbstractions; caller:another_session, the program runs in another login session than OpenAbstractions, so start it from the desktop session (Windows, macOS); caller:sandboxed, the program runs in a sandbox or container of its own, and OpenAbstractions admits programs that run directly in the person's account (Linux); caller:no_session_fact, this connection carries no session fact; caller:low_integrity, the program runs at low integrity; caller:no_program, the program could not be named; caller:no_account, the account could not be named; caller:no_binding, the connection binds no program.")
 Page Observe(1:Query query)(parked="preflight previous",parked_bounds="query.wait_ms=0..30000,query.limit=1..64",remote="local",readonly="true",doc="Read/wait through the existing caller-filtered directory and permission/lease recheck owner with epoch cursors.")
 OwnRegistrationPage ObserveOwn(1:string cursor(length="..256"), 2:i64 wait_ms(range="0..30000"))(parked="preflight previous",remote="local",readonly="true",doc="Read or wait for the exact native caller's own registration status and Keep receipts. Does not require or create application.read or any grant.")
 ActivationResult Activate(1:string key(length="1..128",pattern="no_control"),2:ActivateRequest request)(remote="local",idempotency_key="key",doc="Starts an app and returns at once; take Open instead when the caller waits for the person's answer to a question the start raises. Persist key/canonical body under native subject and method before dispatch through the existing application atomic state owner. Equal key/body replays; changed body conflicts; expired/uncertain keys return unknown and cannot dispatch afresh. Recheck authority/manifest before protected replay. Authorize declared effect before start/delivery. Select only actual matching owned instance. New start holds private stdio and the same process GUI/backend association. Cancellation ends caller wait; independently accepted work retains its owner.")
 DescribeResult Describe(1:appmodel.ApplicationsQuery query)(remote="local",readonly="true",doc="Lists the apps and running instances the caller may use, filtered by the caller's permissions.")
 OpenResult Open(1:string key(length="1..128",pattern="no_control"),2:OpenRequest request)(remote="local",idempotency_key="key",doc="Take Open instead of Activate when the caller waits for the person's answer. Activate with the caller's own wait for the person's answer, returning an open question that outlives the wait with its open handle (architect ruling 2026-11-22). The receipt, its key and the bound request are Activate's: an equal key and request replay across both methods. An earlier applications@3 answers unknown_method; its caller uses Activate.")
 DescribeResult DescribeOpen(1:appmodel.OpenHandleQuery query)(remote="local",readonly="true",doc="Read one open handle's state for the caller an Open answered with it: an outer page whose listing is page with open, or a listing not_found with reason open_handle for a handle of another caller, an unknown or forgotten one, or one of another application than query.application. It reads no application and raises no question.")
 CommandsResult Commands(1:appmodel.CommandsQuery query)(remote="local",readonly="true",doc="Existing kept-manifest/native-owner admission before app_describe; no authority from claimed metadata.")
 CallResult Call(1:string key(length="1..128",pattern="no_control"),2:appmodel.GatewayCall call)(remote="local",idempotency_key="key",doc="Runs one command of an app; take CallWithDetail instead when the caller shows the app's own reason for a failure. Persist outer key/canonical body before dispatch under native subject and method, bound to inner key/instance/manifest generation. Preserve nested appmodel keys. Equal key/body replays only after current authority/manifest recheck; changed body conflicts; expired/uncertain work returns typed unknown/error and never dispatches anew. Existing FAC-M19/25/29/32 tool-specific decode, subject/effect checks and full live ContextRef. Exactly expected answer member; no request/audit member accepted.")
 CallWithDetailResult CallWithDetail(1:string key(length="1..128",pattern="no_control"),2:appmodel.GatewayCall call)(remote="local",idempotency_key="key",doc="Take CallWithDetail instead of Call when the caller shows the app's own reason for a failure. Call, answered with the application's detail beside an app: reason (architect ruling 2026-11-27). Receipt, key, admission, persistence, replay and every check are Call's: one key names one call whichever of the two methods sends or repeats it. A client that reads unknown_method from an earlier runtime calls Call once and shows the reason alone.")
 SignInStartResult ReadSignInStart()(remote="local",readonly="true",doc="Existing application.manage operator authority reads this account's sign-in start as the reconciler applied it. Reads only; registration confirmation remains the one way to turn it on.")
 SetupResult RequestSetup(1:string use(length="1..16",pattern="no_control",rust.name="setup_use"))(remote="local",idempotent="true",doc="An app asks for OpenAbstractions' setup step for one use (code, image or video). Its confirmed registration must have a kept signature-covered Manifest or agent release document declaring ModelNeed modality chat for code, image for image or video for video. The runtime checks the declaration and requester title in one locked pass; pending, unconfirmed, unregistered or mismatched callers receive forbidden with reason manifest:use:<use> before rights are decided. The declaration grants nothing; existing abstraction.asks/question.ask on account still decides. The runtime answers already_set_up or cannot_run from its own catalogue and chat default; otherwise, while a presenter watches (a ReceiveSetupRequest waiting now or ended within 25 seconds), it keeps one pending request for at most a minute and answers asked, and a call while one is pending, awaiting its started report, or its setup.models question remains pending until the Book expiry answers asked; with no presenter watching it keeps nothing and answers cannot_run. After the person answers Not now to an app's request, the step asks no app's request again for 24 hours or until the person starts Setup from Settings; the app still hears asked and never the person's answer. A caller with no person reachable on this runtime is forbidden. The person answers the step's own question; nothing here downloads, selects or grants. Use video sets up the reviewed video model set LTX-2.5, video with sound (architect ruling 2026-11-11): the runtime answers already_set_up when its router serves video:ltx-2.5 on this machine, and cannot_run with one sentence when this platform has no reviewed engine for it or the memory free for models is below the set's need. The step's question names the requesting app, states the download and the free space it needs, and shows the licence, the Hugging Face sources, the memory need and the preset times behind Show details; Set up gets the pinned engine and every set file through the runtime's download jobs and registers the video provider.")
 SetupRequestRead ReceiveSetupRequest(1:string after(length="0..64",pattern="no_control"))(parked="preflight receive",parked_answer="outcome=page",remote="local",idempotent="true",doc="Existing native application.manage operator authority only. An ordinary receive waits up to 20 seconds for a pending request. A negotiated native parked receive waits for a request or a caller or runtime cutoff. The after argument acknowledges and clears the named request once the presenter launched the step. No presenter lifecycle or person's answer travels here.")
 SetupStepReport ReportSetupStep(1:SetupPresenterReceipt receipt)(remote="local",idempotency_key="receipt.key",idempotency_key_from="caller",doc="Existing native application.manage operator authority, rechecked at runtime receipt CAS. started follows the native step's session claim and admits the runtime's person-only setup.models Asks occurrence, with no responder. A fresh Settings start supersedes the old cooldown. The Panel presents and answers through Asks operator@1; runtime cooldown reads the Book's option and answered time. completed reports a successfully finished step against its current answered setup occurrence. No runtime reader opens Panel-private journals; no receipt conveys approval, grant or installation authority.")
 DeclareLocalHostResult DeclareLocalHost(1:LocalHostDeclaration host)(remote="local",idempotent="false",doc="A registered app reports its own running server. Decided as abstraction.facade/application.announce on the caller's app, which its kept registration names. The runtime proves the listener is the caller, is in the caller's job, or descends from the calling program, and keeps the declaration with the connection: closing it, a registration change or loss of announce withdraws it. Declaring again on the connection replaces it. ObserveLocalHost reads it.")
 LocalHostObservation ObserveLocalHost(1:string application(length="1..64",pattern="no_control"),2:string cursor(length="..256",pattern="no_control"),3:i64 wait_ms(range="0..30000"))(parked="preflight previous",remote="local",readonly="true",observe="cursor",observe_next="cursor",doc="Read the server application declared with DeclareLocalHost, or wait at most wait_ms after cursor until it starts, stops or moves. An empty cursor answers at once. The app's own programs read it: the program its kept registration names, and each provider program that program registered. Any other caller needs abstraction.facade/application.read on app:<application>. Authority is checked again after each wait. A reader gets the address and no right to use the server. Sent parked (IPC-A5) it has no wait end. The declaring app parks it on its own name to learn of a withdrawal it did not cause, then declares again.")
}(wire_name="abstraction.facade/applications@3",idempotency_key_form="timed",doc="Signed owned native application mediation. Entire native request and reply each remain at most1MiB; never dispatch an oversized request. applications@2 remains served and its presence remains visible. @3 state persists separately and is revalidated after restart/program replacement; downgrade cannot strip or promote it. Source/state are provenance, never policy grants. Runtime owns private stdio for its exact activated app host using the existing OA length-framed MCP JSON-RPC carrier; no generic HTTP attach or reusable token.")
struct ModelOfferDownloadPlan {
 1: required Outcome outcome
 2: required string reason(length="0..128",pattern="no_control")
 3: optional registration.ModelOffer offer(omit="absent")
 4: optional i64 total_size(omit="absent",range="1..9223372036854775807")
 5: optional string token(omit="absent",length="48..48",pattern="ascii_name")
}(unknown_fields="refuse",doc="A native Panel read of one current offer. Only page carries the selected offer, its total positive file size and one opaque plan token. It carries no Registry occurrence, file path or other offer. The ordered files already hold their exact source and artifact pins. A later Download click and the same caller and offer must pass reservation separately. The read starts no work.")
struct ModelOfferRow {
 1: required registration.Name provider
 2: required string model(length="1..256",pattern="no_control")
 3: required string engine(length="1..64",pattern="no_control")
 4: required string title(length="1..128",pattern="no_control")
 5: required i64 total_size(range="1..9223372036854775807")
}(unknown_fields="refuse",doc="One Panel Download row. provider, model and engine are the selection ReadModelOffer takes. title is display text and total_size the offer's whole positive file size. A row carries no file, source, plan token or readiness.")
enum ConnectionState {
 1: connected
 2: needs_restart
 3: connecting
 4: couldnt_check
 5: failed
 6: turned_off
 7: not_turned_on
 8: app_missing
 9: waiting_for_you
}(unknown="grant",reader="display",doc="One app's state in this account, as the Apps page draws it, with the call behind its button. connected: the app's own settings start its installed OpenAbstractions helper; whether the app runs is in running. No button. needs_restart: the settings start the helper, the app was running when they were written, and no chat has attached since; the person restarts the app. No button. connecting: the runtime is writing the app's settings, or waits for the person's answer to the app's question. No button. couldnt_check: the helper did not answer the check, and the last known connection stands; Try again calls Connect. failed: the last connection failed, and reason says why; Try again calls Connect. turned_off: the person turned the app off for this install; Turn on calls Connect. not_turned_on: the app is on this computer and not yet on in this account; Turn on calls Connect. app_missing: the integration is installed and the app it connects is not; Get opens the app's download page and calls nothing. waiting_for_you: the app's program changed since the person allowed it, and the new version waits for the person's yes; Turn on calls Connect, which allows the new version and keeps every permission. Turn off on any row that is on calls RemoveForPerson. A reader that does not know a state draws it as something that went wrong, with Try again.")
enum ConnectedBy {
 1: your_install
 2: install
 3: turn_on
}(unknown="grant",reader="display",doc="What made the current connection. your_install: this account ran the install. install: an install by another account or an IT tool. turn_on: the person's Turn on, or Allow on the app's question.")
struct ApplicationConnection {
 1: required string application(length="1..64",pattern="no_control")
 2: required string title(length="0..256",pattern="no_control")
 3: required ConnectionState state
 4: required string revision(length="0..256",pattern="no_control")
 5: optional string reason(omit="zero",length="0..256",pattern="no_control")
 6: optional bool running(omit="zero")
 7: optional i32 chats(omit="zero",range="0..65535")
 8: optional string connected_at(omit="zero",length="0..64",pattern="no_control")
 9: optional string publisher(omit="zero",length="0..256",pattern="no_control")
 10: optional string installed_at(omit="zero",length="0..64",pattern="no_control")
 11: optional ConnectedBy connected_by(omit="absent")
 12: optional string integration_version(omit="zero",length="0..64",pattern="no_control")
 13: optional string app_version(omit="zero",length="0..64",pattern="no_control")
 14: optional string host(omit="zero",length="0..64",pattern="no_control")
}(unknown_fields="grant",doc="One app of this account on the Apps page. title is the app's name from its manifest. revision is the registration revision Connect and RemoveForPerson take, or the revision of a registration that waits for the person's answer, empty for app_missing. reason is the failing call's one sentence, for failed and couldnt_check. running says whether the app runs now. chats counts the open chats attached to the helper; it is absent when none is attached or the count is not known. connected_at is the last successful connection as an RFC 3339 time. publisher is the verified publisher, empty for an unknown one. installed_at is when the current install first appeared, as an RFC 3339 time. connected_by says what made the connection. integration_version is the installed integration's version from its manifest, and app_version the version the app reports, empty when unread. host is the registered name of the app this app's helper serves: its declared agent host, when the runtime holds that host's image at the declared place under the declared signer and the host's registration names the same program. The Panel shows the two apps as one. Every field is display data and carries no authority.")
struct ApplicationConnectionPage {
 1: required Outcome outcome
 2: required string cursor(length="0..256",pattern="no_control")
 3: required list<ApplicationConnection> applications(length="0..64")
 4: required string reason(length="0..4096")
 5: optional string next(omit="zero",length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="Every app of this account, ordered by name, in pages of at most 64. next is the cursor of this snapshot's next page and is empty on its last page; cursor names the snapshot. A next cursor of a snapshot that changed answers the current snapshot's first page. forbidden, invalid and unavailable carry no apps and a reason.")
struct Removal {
 1: required string application(length="1..64",pattern="no_control")
 2: required string title(length="0..256",pattern="no_control")
 3: required string program(length="0..4096",pattern="no_control")
 4: required string revision(length="1..256",pattern="no_control")
 5: required string removed_at(length="0..64",pattern="no_control")
 6: required string publisher(length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="One app the person removed: its name, the title, program and publisher its registration had, when the person removed it as an RFC 3339 time, and the revision Connect takes to bring it back. The removal covers that name and that program under any name. Title, program and publisher are display data and carry no authority; publisher is empty for an unsigned program.")
struct RemovalPage {
 1: required Outcome outcome
 2: required string cursor(length="0..256",pattern="no_control")
 3: required list<Removal> removals(length="0..64")
 4: required string reason(length="0..4096")
}(unknown_fields="refuse",doc="A page of the apps the person removed, ordered by name. Only page carries removals and cursor; an empty cursor on page marks the last page. A foreign or changed cursor answers stale with no removals, and the Panel starts again from an empty cursor. Damaged removal records answer unavailable with reason damaged; the person's Connect of any name then rewrites them empty. Every other outcome carries no removals, an empty cursor and a reason.")
struct QuestionGrantLine {
 1: required string words(length="1..256",pattern="no_control")
 2: required string purpose(length="0..4096")
}(unknown_fields="grant",doc="One request an app's question lists, in the order Allow grants them: the request in the definition table's words and the app's own purpose sentence, empty when it gave none. Both are display data and carry no authority.")
struct QuestionGrants {
 1: required Outcome outcome
 2: required string cursor(length="0..256",pattern="no_control")
 3: required list<QuestionGrantLine> lines(length="0..128")
 4: required string reason(length="0..128",pattern="no_control")
}(max_encoded="1048576",unknown_fields="refuse",doc="One page of the requests an app's question lists, in the order Allow grants them. The runtime packs whole lines into one reply, up to the call's limit, and never cuts a line. Only page carries lines and cursor; an empty cursor on page marks the last page. The cursor binds the question id and the list's digest, and a cursor of another list answers stale. unknown answers a question this account's runtime does not hold, or one that is no application.self_registered question. unavailable answers a list the runtime lacks or whose bytes differ from the digest the question recorded; Allow on that question then grants nothing and asks again.")
struct ModelOfferPage {
 1: required Outcome outcome
 2: required string reason(length="0..128",pattern="no_control")
 3: required string cursor(length="0..256",pattern="no_control")
 4: required list<ModelOfferRow> rows(length="0..256")
}(unknown_fields="refuse",doc="A page of the Panel's Download rows, ordered bytewise by provider, model and engine. Only page carries rows and cursor; an empty cursor on page marks the last page. A foreign, unreadable or changed-reading cursor answers stale with no rows, and the Panel starts again from an empty cursor. Every other outcome carries no rows, an empty cursor and a reason.")
service ApplicationsOperator {
 ModelOfferPage ListModelOffers(1:string cursor(length="0..256",pattern="no_control"))(remote="local",readonly="true",doc="The bound Panel alone reads its Download rows in pages (ruling AP). The rows are the kept registrations' declared offers and the installed packages' offers ReadModelOffer also reads. An empty cursor starts a reading. The cursor binds the caller, the runtime epoch, the offers reading and the last row returned. Family.offered is Router's relation and is not merged in. No readiness, grant, plan or download follows from this read. An older runtime returns unknown_method.")
 ModelOfferDownloadPlan ReadModelOffer(1:registration.Name provider,2:string model(length="1..256",pattern="no_control"),3:string engine(length="1..64",pattern="no_control"))(remote="local",readonly="true",doc="The bound Panel alone reads the exact selected model offer and obtains an opaque plan. A kept registration is the normal source. The first model may use only the separately authenticated installed package offer when no kept registration exists. No readiness, grant or download follows from this read.")
 acceptance.SetAcceptance ReserveOfferDownload(1:string plan(length="48..48",pattern="ascii_name"),2:string key(length="1..1024",pattern="no_control"))(remote="local",idempotency_key="key",idempotency_key_from="caller",doc="The bound Panel reserves exactly the files of its native offer plan. The checked plan supplies all pins and no caller file inputs. One Job set acceptance is the consumption record. The same key recovers accepted work even after the plan expires. A stale or unknown plan without accepted work is invalid with offer_changed. The Panel forms one key per click with this definition's generated key function. An older runtime returns unknown_method.")
 facade.ApplicationChange ExpectConnect(1:ConnectExpectation expectation)(remote="local",idempotent="false",doc="The Panel records Setup's image pin for one app. An equal app, normalized path and pin preserve the current unused expectation and its expiry while it is live. A different path or pin replaces it. A call after consumption or expiry records a new expectation. The registration or Replace consumes the pin. This call grants no requested permissions. An older runtime returns unknown_method.")
 ConnectResult Connect(1:ChangeRequest request)(remote="local",idempotent="true",doc="The bound Panel alone records the person's Connect for a current registration (FAC-C3). The runtime verifies the native registration image and writes eligible requested permissions in one conditional edit. A stale revision conflicts. A Connect already applied at that revision is unchanged. For a name the person removed, with no current registration, Connect with the removal's revision clears the removal and answers applied with an empty revision; the app's next registration then applies, and its requested permissions wait for the person's Connect of that registration. When the removal records are damaged, that Connect rewrites them empty and answers applied. Any other revision answers conflict. An older runtime returns unknown_method.")
 Change RemoveForPerson(1:ChangeRequest request)(remote="local",idempotent="true",doc="The bound Panel alone records the person's Remove of a current registration. The runtime keeps a removal record for the app's name and its program, then removes the entry, and discards the name's ExpectConnect pin. While the record stays, every Register of that name, or of that program under any name, from the app itself or from an operator program, answers forbidden with reason removed, changes nothing and asks nothing. The person's Connect with the removal's revision, or a factory reset, clears it. The answer's revision is the removal's revision. A stale revision answers conflict; a name with no entry answers unknown. An older runtime returns unknown_method.")
 RemovalPage RemovalsForPerson(1:string cursor(length="0..256",pattern="no_control"))(remote="local",readonly="true",doc="The bound Panel alone lists the apps the person removed, in pages of at most 64, so the person can see them and Connect one again. An empty cursor starts a reading. An older runtime returns unknown_method.")
 ApplicationConnectionPage ObserveConnections(1:string cursor(length="0..256",pattern="no_control"),2:i64 wait_ms(range="0..30000"))(remote="local",readonly="true",observe="cursor",observe_next="cursor",doc="The bound Panel alone reads every app of this account with its state, the one read of the Apps page. An empty cursor, wait_ms 0, or a cursor that does not name the current snapshot answers the current snapshot's first page at once; an old cursor is never stale. A page's next cursor answers that snapshot's following page at once while the snapshot is current, and the current snapshot's first page when it changed. The cursor of the current snapshot waits at most wait_ms until any app changes. When the wait ends without a change, the same snapshot comes back with the same cursor. An app the person turned off stays as turned_off while its removal record lasts, and leaves the page when its integration is uninstalled. An older runtime returns unknown_method.")
 QuestionGrants ReadQuestionGrants(1:string question_id(length="1..64",pattern="no_control"),2:string cursor(length="0..256",pattern="no_control"),3:i64 limit(range="1..128"))(remote="local",readonly="true",doc="The bound Panel alone reads every request a pending or answered application.connect question, or a retained application.self_registered one, of this account lists, for the window's Details, in pages until the cursor is empty. An empty cursor starts a reading. The runtime reads the list by the digest the question recorded and checks its bytes. An older runtime returns unknown_method.")
 ApplicationBox ReadBox(1:string application(length="1..40",pattern="no_control"))(remote="local",readonly="true",doc="Read one app's box state (box-by-declaration ruling 2026-11-23). The person's choice wins; without one, the declaration of the adopter OA ships for the app; without either, the app runs outside a box. An application name outside the box grammar (1 to 40 lower-case letters, digits and hyphens, not starting with a hyphen) is invalid. An older runtime returns unknown_method.")
 ApplicationBox SetBox(1:string application(length="1..40",pattern="no_control"),2:bool boxed)(remote="local",idempotent="true",doc="Record the person's choice for one app: true starts it in its box, false outside one, from its next start. Only the person sets it, from the Panel or from openabstractions box app run in their own terminal. Another app, an agent and a box are forbidden. No app boxes or unboxes another. A running app keeps how it started. An older runtime returns unknown_method.")
 PanelReading ReadPanel(1:string application(length="1..64",pattern="no_control"))(remote="local",readonly="true",doc="Read one registered app's kept Panel manifest: its declared settings and Panel sections (ruling 2026-11-27 panel-declarations ruling 0). Admits the person's operator programs alone, as ReadBox does. A declaration grants nothing. An older runtime returns unknown_method.")
 BoxGrants ReadBoxGrants(1:string application(length="1..40",pattern="no_control"))(remote="local",readonly="true",doc="Read one app's boxes and the folders the person gave each (ruling 2026-11-27 panel-declarations item 3). Admits the person's operator programs alone, as ReadBox does. An application name outside the box grammar is invalid. An app with no box answers page with no workspaces. An older runtime returns unknown_method.")
 BoxGrants GrantBoxFolder(1:string application(length="1..40",pattern="no_control"),2:string workspace(length="1..1024",pattern="no_control"),3:string folder(length="1..1024",pattern="no_control"),4:bool read)(remote="local",idempotent="true",doc="Give the box of application in workspace one folder the person picked, as openabstractions box grant does: read gives read and run access, otherwise change access. A running box opens it at once. The protected folders and the application-data boundary of 2026-11-26 apply; a refused folder is invalid with a reason. Admits the person's operator programs alone. An older runtime returns unknown_method.")
}(wire_name="abstraction.applications/operator@1",doc="Operator-only applications service. Admission is the receiving same-account Program proof and the runtime's trusted typed-peer operator check. ExpectConnect, Connect, RemoveForPerson, RemovalsForPerson, ObserveConnections and ReadQuestionGrants admit the OpenAbstractions Panel program alone. ReadBox, SetBox, ReadPanel, ReadBoxGrants and GrantBoxFolder admit the person's operator programs, the Panel and openabstractions. A caller inside a box and every other program are forbidden. Applications and the MCP gateway use abstraction.facade/applications@3, which does not carry these methods.")
