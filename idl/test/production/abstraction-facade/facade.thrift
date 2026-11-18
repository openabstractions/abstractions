namespace * abstraction.facade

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
 5: depth_exceeded(stage="grammar")
 6: duplicate_key(stage="grammar")
 7: duplicate_field(stage="structure")
 8: unknown_field(stage="structure")
 9: missing_field(stage="structure")
 10: bad_enum(stage="structure")
 11: bad_value(stage="structure")
 12: trailing_bytes(stage="document")
}

enum Scope { 1: any 2: local 3: remote }(unknown="refuse")
enum ResolutionStatus {
 1: resolved
 2: unavailable
 3: forbidden
 4: incompatible
 5: unmet_requirements
 6: not_ready
 7: invalid_request
}(unknown="refuse")
struct ResolveRequest {
 1: required string capability
 2: required list<string> contracts
 3: required list<string> guarantees
 4: required Scope scope
}(unknown_fields="refuse",doc="Capability and acceptable contract identities, required guarantees and permitted placement. Contains no caller identity or provider preference. Contract list must be nonempty; guarantees may be empty.")
struct ServiceReference {
 1: required string provider
 2: required string capability
 3: required string contract
 4: required list<string> guarantees
 5: required Scope scope
 6: required string transport
 7: required string endpoint
}(unknown_fields="refuse",doc="[ServiceReference](https://openabstractions.github.io/reference.html#concept-facade.service-reference): A candidate service binding, not acceptance or authority. Provider identifies a logical provider, not a PID. Scope is the concrete execution placement, local or remote; transport and endpoint describe the application connection. Both placements can bind a local OA endpoint whose service enforces that placement. Contract is an exact versioned service identity; endpoint is opaque to application code.")
struct ResolveResult {
 1: required ResolutionStatus status
 2: optional ServiceReference reference(omit="absent")
}(document="true",unknown_fields="refuse",doc="Reference is present exactly when resolved. Failure status describes the first unsatisfied resolution stage without exposing disallowed provider metadata. Service authentication and acceptance remain necessary after resolution.")
service Resolver {
 ResolveResult Resolve(1:ResolveRequest request)(readonly="true",doc="Find an authorized ready candidate satisfying an exact acceptable contract and all required guarantees. Does not submit work, activate an embedded provider, or transfer ownership.")
 ResolveResult ResolveOnMachine(1:ResolveRequest request, 2:string binding_name(length="..64",pattern="no_control"))(remote="local",readonly="true",doc="Resolve on the exact current paired machine binding. Empty binding_name follows Resolve. A named binding with local scope is invalid. Named resolution never falls back to another machine or the local runtime; the returned local mediator retains the exact pairing generation and contract authority through calls.")
}(wire_name="abstraction.facade/resolver@1",doc="Common provider resolution vocabulary. Authorization comes from the receiving boundary, never from request fields. See RESOLUTION.md for selection and refusal semantics.")

// Platform evidence and resolver evidence are independent observations.
enum BootstrapState {
 1: unknown
 2: installed
 3: starting
 4: running
 5: unavailable
}(unknown="refuse")
struct BootstrapObservation {
 1: required BootstrapState state
 2: optional string detail(omit="absent")
}(unknown_fields="refuse",doc="Read-only platform registration or supervisor evidence. Unknown means observation is unavailable; unavailable requires actual evidence that the selected registration is absent. Installed and starting require registration or supervisor evidence. Running describes a supervisor process and does not establish capability readiness. A missing endpoint alone establishes none of these states. Detail is diagnostic text, never authority or a recovery instruction.")
struct CapabilityObservation {
 1: required ResolveRequest request
 2: optional ResolveResult result(omit="absent")
}(unknown_fields="refuse",doc="One authorized resolver observation. An absent result means unobserved because the query was not completed; it does not imply unavailable. Existing resolution statuses and disclosure rules apply unchanged. A resolved reference remains a candidate binding, not proof of successful provider calls.")
struct RuntimeObservation {
 1: required BootstrapObservation bootstrap
 2: required list<CapabilityObservation> capabilities
}(unknown_fields="refuse",doc="Client-composed point-in-time diagnostics, with no new service or activation method. Platform evidence is explicit and may be unknown. Capability queries use one caller deadline and authority; observations are sequential and not an atomic snapshot. Transport or cancellation errors are reported separately by the language observation API; unanswered entries retain absent results.")

// What the receiving boundary bound for the caller of this connection. The
// proof and ceiling words are the abstraction.identity Proof names; this record
// echoes the caller's own identity to it and confers no authority.
enum CallerOutcome {
 1: observed
 2: forbidden
 3: unavailable
 4: invalid
}(unknown="refuse",reader="act")
struct CallerAttribute {
 1: required string attribute
 2: required string proof
 3: required string ceiling
}(unknown_fields="refuse",doc="One native Peer attribute: user, process, path, package or code, in that order. proof is the abstraction.identity Proof name the receiving boundary established for this connection's caller. ceiling is the best Proof name the receiving platform's transport can reach for that attribute. Both are asserted by the receiving runtime and are display words, never authority.")
struct CallerObservation {
 1: required CallerOutcome outcome
 2: required string mechanism
 3: required string account
 4: required string program
 5: required i64 pid
 6: required list<CallerAttribute> attributes
 7: required string platform
 8: required string transport
 9: required bool bindable
 10: required string stronger
}(unknown_fields="refuse",doc="The receiving runtime's assertion of how it bound the caller. mechanism names the establishing facility as the logging service stamp does, identity/<os>. account is the Windows SID or the decimal POSIX uid, and program the executable path, each at the proof its attribute reports. pid is -1 where unestablished. platform, transport, bindable and stronger restate the receiving platform's identity ceiling: whether a binding pins the caller's process, and which transport would prove more (empty when none). Only observed carries identity; forbidden, unavailable and invalid carry empty strings, pid -1, no attributes, and bindable false.")
service Caller {
 CallerObservation Observe()(readonly="true",doc="Return what the receiving boundary bound for this connection's caller. It is the same [Program](https://openabstractions.github.io/reference.html#concept-identity.listener-program-need) evidence every runtime-hosted local service requires. unavailable means the binding could not be rechecked; forbidden is reserved for a boundary policy that withholds the echo; invalid for a request this provider cannot interpret. Observe grants, checks and changes nothing.")
}(wire_name="abstraction.facade/caller@1",doc="The runtime resolver endpoint's echo of its bound caller, for diagnostics such as the Panel. Local transport only: a remote service states its own authentication and never inherits these proofs.")

// Every generated endpoint answers abstraction.facade/endpoint@1 beside its own
// services: the Go and C++ generators emit it for every dispatcher, so any
// generated service can be probed with this one call (FAC-B1 to FAC-B3
// in CONTRACT.md).
enum DescriptionOutcome {
 1: described
 2: forbidden
 3: unavailable
 4: invalid
}(unknown="refuse",reader="act")
enum ServiceReadiness {
 1: ready
 2: not_ready
 3: unknown
}(unknown="refuse",reader="act")
struct ServiceState {
 1: required string contract
 2: required ServiceReadiness readiness
 3: required string why
 4: required list<string> guarantees
 5: required map<string,string> capabilities
}(unknown_fields="refuse",doc="[ServiceState](https://openabstractions.github.io/reference.html#concept-facade.endpoint-service-state): one service an endpoint hosts. contract is its wire name. readiness is ready unless the handler's readiness hook reports otherwise; why names the reason when it is not ready and is empty when ready. guarantees are those the provider states for the service. capabilities is an open map of display facts, such as profiles: chat,embed. None of it is authority.")
struct Description {
 1: required DescriptionOutcome outcome
 2: required string program
 3: required string version
 4: required list<ServiceState> services
}(unknown_fields="refuse",doc="[Description](https://openabstractions.github.io/reference.html#concept-facade.endpoint-description): described lists every service the endpoint hosts, in the endpoint's order. program and version are the display name and version the provider gives itself, possibly empty, and never authority: the caller binds the server by its own connection proof. forbidden is reserved for a boundary policy that withholds the description, unavailable for an endpoint that cannot describe itself now, and invalid for a request it cannot interpret. Refusals carry empty strings and no services.")
service Endpoint {
 Description Describe()(remote="see", readonly="true", doc="Describe the services this endpoint hosts and each one's readiness. Grants, checks and changes nothing.")
}(wire_name="abstraction.facade/endpoint@1",doc="The base-protocol description every generated endpoint serves beside its own contracts. A registry probes readiness with it over a connection that requires the declared program as the server. An endpoint built before this service answers unknown_service.")

// abstraction.facade/registry@1: the declarations a person, a product or the
// installation placed in the runtime, the one registry of the programs it
// knows (FAC-R1 to FAC-R8 in CONTRACT.md).
// The transports a declaration names: oa-native@1 is the shared framed IPC
// every generated dispatcher serves at a local endpoint name, oa-remote@1
// another runtime over mutual TLS at tls://<host>:<port>, and http@1 a
// foreign HTTP model server whose own wire is named by host.kind.
enum DeclarationTransport {
 1: native(wire="oa-native@1")
 2: remote(wire="oa-remote@1")
 3: http(wire="http@1")
}(unknown="refuse",reader="act")
// The role a declaration plays: provider serves OA contracts on an OA
// endpoint the runtime launches or attaches to, host is a foreign HTTP model server
// the router reaches at a base URL, and remote is another runtime over mutual
// TLS. A declaration without a role reads remote for oa-remote@1, host for
// http@1 and provider otherwise.
enum DeclarationRole {
 1: provider
 2: host
 3: remote
}(unknown="refuse",reader="act")
// The resource kinds a declaration's resources name, as <kind>:<name>. Each
// capability reads its own acceptance rule for them: storage accepts
// store:<name> under abstraction.storage/inventory.provide; the resource
// table accepts card:<n> under abstraction.resource/hold; host:<name> and
// profile:<name> are recorded for listing.
const list<string> declaration_resource_kinds = ["store", "host", "profile", "card"]
// Rights actions the registry enforces, on resource account.
const list<string> registry_actions = ["abstraction.facade/provider.manage"] (catalogue = "closed", closed_by = "FAC-R5")
enum Activation {
 1: on_demand
 2: attach
 3: remote
}(unknown="refuse",reader="act",doc="[Activation](https://openabstractions.github.io/reference.html#concept-facade.declaration-activation): A provider declaration's activation mode: supervised on-demand launch, attachment to an existing provider or connection to a configured remote runtime.")
struct RemoteTrust {
 1: required string server_name
 2: required string roots
 3: required string certificate
 4: required string key
 5: optional string credential(omit="zero")
}(unknown_fields="refuse",doc="[RemoteTrust](https://openabstractions.github.io/reference.html#concept-facade.registry-remote-trust): The explicit mutual-TLS trust of a remote runtime. server_name is the name its certificate must carry. roots, certificate and key are absolute paths of PEM files on this machine: the roots trusted for that server, and this runtime's client certificate and private key, which the remote maps to its own caller. credential, when present, names the abstraction.credentials record the remote holds and applies to requests delegated to it. The paths are configuration; no key material travels in registry@1.")
struct DeclarationCeiling {
 1: optional i64 tokens_per_day(omit="zero")
 2: optional i64 micros_per_day(omit="zero")
 3: optional i64 requests_per_day(omit="zero")
 4: optional i64 images_per_day(omit="zero")
 5: optional i64 audio_seconds_per_day(omit="zero")
 6: optional i64 characters_per_day(omit="zero")
}(unknown_fields="refuse",doc="The daily limits of the credential a host declaration names, per UTC day, in the units abstraction.inference/operator@1 CeilingLimit uses: tokens, spend in currency millionths, requests, images, audio seconds and characters. Zero or absent means no limit in that unit.")
struct DeclarationHost {
 1: required string base
 2: required string kind
 3: required bool hosted
 4: optional string credential(omit="zero")
 5: optional DeclarationCeiling ceiling(omit="absent")
}(unknown_fields="refuse",doc="The foreign HTTP model server a declaration of role host names, the fields abstraction.inference/operator@1 HostEntry carries. base is its https or loopback http API root, with no user information, query or fragment. kind is the wire it speaks: an inference local_host_kinds member for a local engine, and a router wire kind or <owner>/<name>@<n> for a hosted one. hosted false is an engine on this machine, which carries no credential and no ceiling; hosted true is a provider endpoint off it, whose credential names the abstraction.credentials record the service applies and whose ceiling limits that credential. The profiles the host serves are its profile:<name> resources.")
struct DeclarationExtension {
 1: required string profile
 2: required string key
}(unknown_fields="refuse",doc="One required inference extension key a provider or remote runtime asserts it can examine for a declared profile. This operator-managed inventory lets the selecting runtime refuse unknown required keys before activating a provider; the selected service still validates values and model-specific support before accepting work.")
struct Declaration {
 1: required string name
 2: required string program
 3: required list<string> arguments
 4: required string endpoint
 5: required DeclarationTransport transport
 6: required list<string> contracts
 7: optional list<string> guarantees(omit="zero")
 8: optional list<string> resources(omit="zero")
 9: required Activation activation
 10: optional RemoteTrust remote(omit="absent")
 11: optional list<string> models(omit="zero")
 12: optional DeclarationRole role(omit="zero")
 13: optional DeclarationHost host(omit="absent")
}(unknown_fields="refuse",doc="One program the runtime knows. name is 1..64 bytes of a-z 0-9 _ - and unique. role names what it is, and each role validates its own fields (FAC-R6). A provider declares program, the absolute executable path the runtime launches and requires of the process serving endpoint, arguments of 0..64 strings of 1..4096 bytes with {endpoint} replaced by endpoint, endpoint a local endpoint name of 1..64 bytes of a-z 0-9 _ . -, transport oa-native@1, activation on_demand or attach, and contracts of 1..16 distinct wire names of generated services it serves. A remote declares transport oa-remote@1, activation remote, endpoint tls://<host>:<port>, the trust record in remote, and no program or arguments. A host declares transport http@1, activation attach, the engine in host, and no program, arguments, endpoint, contracts, guarantees, models or remote. guarantees holds 0..16 distinct names a provider's candidates advertise. resources holds 0..64 distinct <kind>:<name> of declaration_resource_kinds, name 1..64 bytes of a-z 0-9 _ . -; profile:<name> is what a host or a remote serves. models is the 0..64 distinct model names a native inference provider is trusted to serve, each 1..256 UTF-8 bytes without controls; an entry <profile>:<model> whose profile the declaration serves (a listed profile whose contract it declares, or chat for a chat-only declaration listing none) serves model for that profile alone, any other entry serves every served profile, and a model named chat:x is written chat:chat:x (abstraction.router ROUTE-D9). on_demand launches program as a supervised child when a resolution first needs it; attach reads a provider something else started. Extension inventory lives in registry@2 and is omitted from this strict registry@1 projection.")
struct DeclarationWithExtensions {
 1: required Declaration declaration
 2: optional list<DeclarationExtension> supported_extensions(omit="zero")
}(unknown_fields="refuse",doc="One atomic registry@2 edit. The extension inventory is validated against the declaration's served inference modalities and stored with that declaration generation. An empty inventory asserts no required extension support.")
enum DeclarationReadiness {
 1: ready
 2: idle
 3: starting
 4: restarting
 5: refused
 6: unreachable
 7: not_ready
 8: disabled
}(unknown="refuse",reader="act")
struct HostReading {
 1: required bool up
 2: required string why
}(unknown_fields="refuse",doc="The router's latest reading of a host declaration: whether its last survey reached the engine, and why it did not.")
// Whether OpenAbstractions shipped the provider a declaration names (A-SEC6).
enum ProductStanding {
 1: product
 2: third_party
}(unknown="refuse",reader="act",doc="product: the declared program is one OpenAbstractions shipped and the declared name is one that program ships, per the product's component table. third_party: anything else.")
struct DeclarationState {
 1: required Declaration declaration
 2: required string declared_by
 3: required i64 declared_unix_ms
 4: required DeclarationReadiness readiness
 5: required string why
 6: required i64 restarts
 7: required list<ServiceState> described
 8: optional list<string> accepted(omit="zero")
 9: optional DeclarationRole role(omit="zero")
 10: optional HostReading host(omit="absent")
}(unknown_fields="refuse",doc="A declaration and the runtime's latest reading of it. role repeats the declaration's role, which the runtime resolves for a declaration that names none. declared_by is the operator program that declared it, the word installation for a declaration file the installation placed beside the runtime executable, or the product's own word for a host a product record declared. ready means endpoint@1 Describe, over a connection requiring program as the server, listed every declared contract ready; for a host it means the router's last survey reached it. idle is an on_demand provider nothing has needed yet; starting a launched child not yet ready; restarting a child that exited and waits out its backoff; refused a process at endpoint running another program (why program:<detail>); unreachable a provider whose Describe failed (why describe:<code or detail>), or a host the router did not reach (why host:<detail>); not_ready a provider whose Describe lists a declared contract not ready or absent (why contract:<wire name>:<reason>); disabled a declaration of the installation or a product an operator withdrew (why operator). described is the last Description's services, and host the router's reading of a host. accepted holds the resources a capability accepted at the last reading, such as store:<name> described by an inventory source and permitted by inventory.provide. restarts counts launches after the first.")
enum DeclarationListOutcome {
 1: page
 2: invalid
 3: forbidden
 4: unavailable
}(unknown="refuse",reader="act")
struct DeclarationList {
 1: required DeclarationListOutcome outcome
 2: required string revision
 3: required list<DeclarationState> declarations
}(unknown_fields="refuse",doc="page carries every declaration in name order, at most 64, and the declarations' revision Declare and Withdraw take. invalid is reserved for a request the runtime cannot interpret. Refusals carry an empty revision and no declarations.")
enum DeclarationEditOutcome {
 1: applied
 2: conflict
 3: unknown
 4: invalid
 5: forbidden
 6: unavailable
}(unknown="refuse",reader="act")
struct DeclarationChange {
 1: required DeclarationEditOutcome outcome
 2: required string revision
 3: required string reason
}(unknown_fields="refuse",doc="applied carries the new revision; the runtime supervises, withdraws or stops the provider at once. reason is empty, or rules:<detail> when an acceptance rule could not be written. conflict means expected_revision is not current (reason revision), or Declare named an existing name or endpoint (reason name or endpoint), and carries the current revision. unknown means Withdraw named no declaration. invalid carries the field in reason, and program:self when the calling program declares itself. Other outcomes carry an empty revision.")
struct DeclarationObservation {
 1: required DeclarationListOutcome outcome
 2: required string cursor
 3: required list<DeclarationState> declarations
}(unknown_fields="refuse",doc="page carries every declaration and cursor, a digest of the declarations and their readings. It answers once cursor differs from the cursor given, or when wait_ms ends. invalid means wait_ms is outside 0..30000. Refusals carry an empty cursor and no declarations.")
service Registry {
 DeclarationList Declarations()(readonly="true",doc="Read every declaration and its reading. Gated by abstraction.facade/provider.manage on resource account.")
 DeclarationChange Declare(1:string expected_revision,2:Declaration declaration)(idempotent="true",doc="Conditionally add one native or HTTP declaration, kept in the runtime state. Gated by provider.manage. A remote declaration refuses as invalid, remote:registry@2, before writes, grants or TLS; use registry@2 with an explicit pin. A program cannot declare itself (invalid, program:self). A store:<name> resource writes the permit rule abstraction.storage/inventory.provide on store:<name> for program; an existing rule on a target is left as it is. A declaration grants nothing else.")
 DeclarationChange Withdraw(1:string expected_revision,2:string name)(idempotent="true",doc="Conditionally remove one declaration: the runtime withdraws its candidates and hosts and ends a launched child. Gated by provider.manage. A declaration the installation or a product declared is disabled by name instead of removed, so a reinstall or a later probe does not resurrect it. A later Declare re-enables the name only for the person; for other callers it reports disabled. Rules are left as they are.")
 DeclarationChange TurnOnDeclaration(1:string name(length="1..64",pattern="no_control"),2:string revision(length="1..128",pattern="no_control"))(remote="local",idempotent="true",doc="The person's native Panel, under provider.manage, clears an off-list name with no registration record. A current revision is required. Applied carries the current revision, including when the name was already on. A registration record uses registry@3 SetEnabled instead. Program verification and approval still gate the engine.")
 DeclarationObservation Observe(1:string cursor,2:i64 wait_ms)(readonly="true",doc="Wait up to wait_ms milliseconds for the declarations or their readings to differ from cursor, then read them. An empty cursor answers at once. Gated by provider.manage.")
}(wire_name="abstraction.facade/registry@1",doc="The runtime's one registry of the programs it knows, for operator tools: providers it launches or attaches to, foreign HTTP model servers the router reaches, and other runtimes over mutual TLS. Applications never read it; they resolve. Each call is a rights decision for the bound operator subject; same-account identity alone grants nothing. A decision point that cannot answer reads unavailable. The registry is local: a remote runtime's services come from its own endpoint@1 Describe, and no registry is read across machines.")
struct DeclarationStateV2 {
 1: required DeclarationState state
 2: optional list<DeclarationExtension> supported_extensions(omit="zero")
}(unknown_fields="refuse",doc="The registry@1 state and the extension inventory from the same declaration snapshot.")
struct DeclarationListV2 {
 1: required DeclarationListOutcome outcome
 2: required string revision
 3: required list<DeclarationStateV2> declarations
}(unknown_fields="refuse",doc="The registry@2 declarations and their edit revision. Refusals carry an empty revision and no declarations.")
struct DeclarationObservationV2 {
 1: required DeclarationListOutcome outcome
 2: required string cursor
 3: required list<DeclarationStateV2> declarations
}(unknown_fields="refuse",doc="The registry@2 declarations and readings from one snapshot. The cursor includes extension inventory. Remote server pins are omitted from this published projection.")
struct PinnedDeclaration {
 1: required Declaration declaration
 2: optional list<DeclarationExtension> supported_extensions(omit="zero",length="..64")
 3: optional string remote_server_key_sha256(omit="zero",length="64..64")
}(unknown_fields="refuse",doc="One atomic registry@2 edit: base declaration, extension inventory and explicit remote server leaf SPKI SHA-256 pin. A remote edit requires remote_server_key_sha256 as 64 lowercase hexadecimal digits; native and HTTP edits must omit it. The inventory is validated against served inference modalities. All fields are stored in the same declaration generation; the pin is configuration, not authentication evidence.")
struct PinnedDeclarationState {
 1: required DeclarationState state
 2: optional list<DeclarationExtension> supported_extensions(omit="zero",length="..64")
 3: optional string remote_server_key_sha256(omit="zero",length="64..64")
}(unknown_fields="refuse",doc="The registry@1 state, extension inventory and remote server leaf SPKI pin from the same declaration snapshot. Old CA-only records have no pin and remain inert; native and HTTP records omit it.")
struct PinnedDeclarationList {
 1: required DeclarationListOutcome outcome
 2: required string revision(length="..128",pattern="no_control")
 3: required list<PinnedDeclarationState> declarations(length="..64")
}(unknown_fields="refuse",doc="Complete registry@2 configuration and readings at one edit revision. Pins configure remote servers; they are not caller or process authentication evidence. Refusals carry empty revision and declarations.")
struct PinnedDeclarationObservation {
 1: required DeclarationListOutcome outcome
 2: required string cursor(length="..128",pattern="no_control")
 3: required list<PinnedDeclarationState> declarations(length="..64")
}(unknown_fields="refuse",doc="Complete registry@2 configuration and readings from one snapshot, including extension inventory and remote pin changes. Refusals carry empty cursor and declarations.")
struct ProviderStanding {
 1: required string name(length="0..64",pattern="no_control")
 2: required string program(length="0..4096",pattern="no_control")
 3: required ProductStanding standing
}(unknown_fields="grant",doc="The runtime's one reading of whether OpenAbstractions shipped the provider a declaration names (A-SEC6). name and program are the declaration's; a reader applies standing only to the declaration with that name and program. Only product grants a product title or a shipped engine's rank; declared_by and the declaration's source grant no standing.")
struct ProviderStandingList {
 1: required DeclarationListOutcome outcome
 2: required string revision(length="..128",pattern="no_control")
 3: required list<ProviderStanding> standings(length="..64")
}(unknown_fields="grant",doc="page carries the standing of every declaration in name order, at the edit revision Declarations reads. A declaration a reader finds here under another program, or not at all, reads as third_party. Refusals carry an empty revision and no standings.")
service RegistryV2 {
 DeclarationListV2 Declarations()(readonly="true",doc="Read all declarations, readings and extension inventories under provider.manage.")
 DeclarationChange Declare(1:string expected_revision,2:DeclarationWithExtensions declaration)(idempotent="true",doc="Conditionally add native or HTTP declarations and extension inventory under provider.manage. Pinless remote edits refuse before writes, rules or TLS; use DeclarePinned with explicit server configuration.")
 DeclarationChange Withdraw(1:string expected_revision,2:string name)(idempotent="true",doc="Conditionally withdraw a declaration under provider.manage, with the registry@1 semantics.")
 DeclarationObservationV2 Observe(1:string cursor,2:i64 wait_ms)(readonly="true",doc="Wait for declarations, readings or extension inventories to change, under provider.manage.")
 PinnedDeclarationList DeclarationsPinned()(remote="local",readonly="true",doc="Read complete configuration, extension inventories, remote server pins and readings under provider.manage.")
 DeclarationChange DeclarePinned(1:string expected_revision(length="1..128",pattern="no_control"),2:PinnedDeclaration declaration)(remote="local",idempotent="true",doc="Conditionally add complete configuration as one generation under provider.manage. Remote edits require the explicit server SPKI pin; native and HTTP edits omit it. No fallback to pinless methods.")
 DeclarationChange ReplacePinned(1:string expected_revision(length="1..128",pattern="no_control"),2:PinnedDeclaration declaration)(remote="local",idempotent="true",doc="Conditionally replace an enabled operator record of the same name under provider.manage. Installed/product and disabled records refuse; stale revisions and precommit rejection retain the prior declaration. One new generation invalidates old readiness. Postcommit rule errors remain Applied; write uncertainty requires reread, never blind rollback.")
 PinnedDeclarationObservation ObservePinned(1:string cursor(length="..128",pattern="no_control"),2:i64 wait_ms)(remote="local",readonly="true",doc="Wait for complete configuration and readings, including remote server pin changes, under provider.manage.")
 ProviderStandingList Standings()(remote="local",readonly="true",doc="Read the runtime's product standing of every declaration under provider.manage (A-SEC6). It carries no declaration fields beyond name and program, so a published registry@1 or registry@2 reading keeps its shape. An earlier registry@2 answers unknown_method, and its reader treats every declaration as third_party.")
}(wire_name="abstraction.facade/registry@2",doc="The local operator registry with extension inventory and explicit remote server pins. It shares the authenticated endpoint, rights decision, revisions and withdrawal authority with registry@1. A registry@1 reading omits successor metadata and remains readable by published decoders. A registry@1 Declare refuses remote declarations; native and HTTP Declare create an empty inventory.")

const list<string> default_runtime_contracts = [
 "abstraction.logging/sink@1",
 "abstraction.config/reader@1",
 "abstraction.job/acceptance@1",
 "abstraction.job/operations@1",
 "abstraction.config/editor@1"
]

enum ApplicationOutcome {
 1: applied
 2: page
 3: unknown
 4: stale
 5: conflict
 6: invalid
 7: forbidden
 8: unavailable
}(unknown="refuse",reader="act")
enum ApplicationActivationOutcome {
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
struct ApplicationInterface {
 1: required string name
 2: required string protocol
 3: required string contract
}(unknown_fields="refuse",doc="An application's claimed interface metadata. name identifies it within one instance; protocol and contract describe claimed support. No connection address or executable authority is conveyed. Invocation requires an independently authorized OA mediation binding.")
struct ApplicationActivationRecipe {
 1: required list<string> arguments
 2: required ApplicationInterface readiness
 3: required i64 readiness_timeout_ms
}(unknown_fields="refuse",doc="Operator-trusted recipe for one bounded start of descriptor.program in the owning user's current runtime session. arguments contains at most 64 literal arguments of 1..4096 bytes. readiness identifies the interface a descriptor-program-and-session-bound announcement must supply. readiness_timeout_ms is one 100..30000 budget across executable inspection, launch and readiness. The recipe grants no document-open, focus, installation, termination or restart authority.")
// A descriptor is bounded to 8192 JSON-encoded bytes in addition to its field limits.
struct ApplicationDescriptor {
 1: required string name
 2: required string program
 3: required string title
 4: required string start_guidance
 5: optional ApplicationActivationRecipe activation(omit="absent")
}(unknown_fields="refuse",doc="Operator-approved installed application. name is a stable 1..64-byte identifier; program is its normalized absolute native program identity. title and start_guidance are attributed display text, bounded to 256 and 4096 bytes. Guidance is inert. activation is a separately typed operator-trusted recipe; absence disables activation. Registration grants no invocation or execution authority. This descriptor survives an application's exit.")
struct ApplicationContext {
 1: required string name
 2: required string title
 3: required string revision
}(unknown_fields="refuse",doc="A bounded application-owned context identifier, display title and revision claim. It is scoped to the service-assigned instance epoch; a reused context name after restart is a different object. A revision claim supplies no authorization or atomic mutation guarantee.")
struct ApplicationPresence {
 1: required string application
 2: required string instance
 3: required list<ApplicationInterface> interfaces
 4: required list<ApplicationContext> contexts
 5: required i64 lease_ms
}(unknown_fields="refuse",doc="Announce or renew the bound program's own instance in the runtime's verified local session. Empty instance requests a new opaque handle; a nonempty handle renews exactly its owner and session in the current runtime epoch. At most 16 distinct interfaces and 32 distinct contexts, each identifier 1..64 bytes. The complete JSON-encoded presence is at most 2048 bytes. lease_ms is 1000..60000. Expiration establishes absence of fresh evidence, not a clean exit.")
struct ApplicationInstance {
 1: required string instance
 2: required list<ApplicationInterface> interfaces
 3: required list<ApplicationContext> contexts
 4: required i64 expires_unix_ms
}(unknown_fields="refuse",doc="A current caller-visible instance and its attributed metadata. Handle ownership is enforced by OA. Possession of the handle grants no rights.")
struct ApplicationEntry {
 1: required ApplicationDescriptor descriptor
 2: required list<ApplicationInstance> instances
 3: required Scope scope
 4: optional bool self_registered(omit="zero")
}(unknown_fields="refuse",doc="One installed application's descriptor with its currently leased instances. scope records directory provenance; this local service supplies local and never imports remote announcements. An empty instance list makes no claim about whether an unregistered process is running. self_registered is present and true while the entry was registered by its own program under the account-wide registration default and the person has not answered Keep to the runtime's question about it (AskConfirmation). Only such entries carry the field. Deprecated in 0.9.1: a registration is registered, and the field reads false.")
struct ApplicationChange {
 1: required ApplicationOutcome outcome
 2: required string instance
 3: required string reason
}(unknown_fields="refuse",doc="applied confirms the change; an announcement returns its opaque instance. stale means the instance expired or belongs to an earlier runtime epoch. Refusals carry no instance and never launch an app.")
struct ApplicationPage {
 1: required ApplicationOutcome outcome
 2: required string cursor
 3: required list<ApplicationEntry> applications
}(unknown_fields="refuse",doc="A complete bounded permission-filtered snapshot: at most 64 descriptors and 128 total live instances. Cursor is bound to caller, visible state and runtime epoch. Observe rechecks permissions before every answer. A cursor from another runtime epoch returns stale with a fresh full snapshot; no incremental continuity is claimed. Outcomes other than page or stale carry no cursor or entries.")
struct ApplicationActivationResult {
 1: required ApplicationActivationOutcome outcome
 2: required string instance
 3: required bool started
 4: required string reason
}(unknown_fields="refuse",doc="ready identifies a descriptor-program-and-session-bound presence whose claimed interface matches the recipe; it is not a protocol probe or process-lineage proof. started says the platform launcher accepted the recipe during this shared attempt; the returned instance may be a fresh announcement from an already-running matching program. false means an existing matching instance was reused before launch. Cancellation returns unavailable to that waiter and leaves the bounded attempt and user application alive. Failure outcomes carry no instance.")
struct ApplicationStart {
 1: required string application
 2: required string program
 3: required string title
 4: required i64 started_unix_ms
 5: required bool launched
}(unknown_fields="refuse",doc="One time an application became present in this runtime: the first announced instance of a registered application in a local session where none of its instances was live. application, program and title are the descriptor's at that time. launched is true when this runtime's own activation attempt for the application in that session was waiting for it; false means the application announced itself. It records a fresh announcement, not process lineage, and a runtime restart makes every running application announce again.")
struct ApplicationStartPage {
 1: required ApplicationOutcome outcome
 2: required list<ApplicationStart> starts
 3: required string cursor
 4: required bool complete
 5: required i64 complete_since_unix_ms
}(unknown_fields="refuse",doc="page carries at most the requested 1..64 starts, newest first. complete means the log was exhausted; otherwise cursor continues it. complete_since_unix_ms is zero while every retained start is listed; otherwise starts at or before it may have been evicted. stale means the cursor's log changed or belongs to another runtime: restart from an empty cursor. Other outcomes carry no starts or cursor.")
service Applications {
 ApplicationChange Register(1:ApplicationDescriptor descriptor)(doc="Add an installed descriptor. Requires application.manage on account for another program's descriptor, or application.register_self on account for the caller's own program, which the account-wide registration default permits; such an entry is self_registered until confirmed. A title that reads as OpenAbstractions is invalid with reason title. Existing names conflict; a program's second self-registration while one is unconfirmed conflicts with reason unconfirmed. Does not launch or grant use. From 0.9.1 the entry is registered at once, and a name Setup's catalogue lists registers itself only from a program proving that app's publisher; another program reads forbidden with reason program.")
 ApplicationChange AskConfirmation(1:string application)(doc="Ask the person again, through the runtime's own asks question application.self_registered, whether to keep a self-registered entry. Requires application.manage on account. The person's Keep clears self_registered; Remove removes every unconfirmed entry of its program and blocks that program from registering itself; closing or expiry leaves it unconfirmed. A pending question is replayed. A confirmed or operator-registered entry applies without asking; an unknown name is unknown. An earlier applications@2 service returns unknown_method. Deprecated in 0.9.1: it answers applied for a registered name and unknown otherwise, raises nothing, and leaves with the service's next version.")
 ApplicationChange Remove(1:string application)(doc="Remove an installed descriptor and its presence. Requires application.manage on account. Does not terminate user applications.")
 ApplicationChange Announce(1:ApplicationPresence presence)(doc="Publish or renew presence. Requires application.announce on app:<name>, a bound native program and kernel session matching this runtime, and current owner/session/epoch for renewal. Claims never alter descriptors or grants. A caller the runtime does not accept answers forbidden with one reason: caller:another_account, the program runs as another account than OpenAbstractions; caller:another_session, the program runs in another login session than OpenAbstractions, so start it from the desktop session (Windows, macOS); caller:sandboxed, the program runs in a sandbox or container of its own, and OpenAbstractions admits programs that run directly in the person's account (Linux); caller:no_session_fact, this connection carries no session fact; caller:low_integrity, the program runs at low integrity; caller:no_program, the program could not be named; caller:no_account, the account could not be named; caller:no_binding, the connection binds no program. A name the caller's program does not hold answers forbidden with reason app:not_held: no registration names it, another program holds it, or the named instance belongs to another program, account or session; the three answer alike.")
 ApplicationChange Withdraw(1:string application,2:string instance)(idempotent="true",doc="Withdraw only the bound program and session's own current instance. Requires application.announce on app:<name>. Does not terminate the application or remove its installed descriptor.")
 ApplicationPage Observe(1:string cursor,2:i64 wait_ms)(parked="preflight previous route",parked_bounds="cursor=..128",readonly="true",doc="Read or wait for a caller-filtered complete snapshot. Requires application.read on each returned app:<name>; hidden entries and changes remain undisclosed. Empty cursor answers immediately. wait_ms is 0..30000; permissions and lease expiry are rechecked while waiting. No activation occurs.")
 ApplicationActivationResult Activate(1:string application)(doc="Reuse a matching descriptor-program-bound presence or share one bounded authorized start attempt in this local runtime session. Requires application.activate on app:<name>. Only the operator-registered typed recipe executes; guidance and announcements remain inert. Caller cancellation stops its wait and never terminates or restarts the application.")
 ApplicationStartPage ListStarts(1:string cursor,2:i64 limit)(readonly="true",doc="Read the runtime's start log newest first, for this runtime's operator programs only: any other caller, another account and a remote peer get forbidden. Each start is kept seven days, at most 256. limit is 1..64; cursor is empty or a previous page's, at most 256 bytes. An earlier applications@2 service returns unknown_method.")
}(wire_name="abstraction.facade/applications@2",doc="[Applications](https://openabstractions.github.io/reference.html#concept-facade.applications-rpc): Experimental application-presence service owned by the runtime. Persistent operator descriptors and transient application announcements have distinct authority and lifetime. This is a local directory; MCP/UI metadata are claims, and invocation remains behind OA capability mediation. Native callers retain their actual account/program identity. Unsupported platform identity refuses access.")
