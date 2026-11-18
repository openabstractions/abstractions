namespace * abstraction.router

// Framed service subset: inventory, host residency, and routing decisions.
// Who holds the machine's accelerator memory is abstraction.resource/table@1,
// which the router reads and this interface does not carry. The legacy HTTP
// window is not part of it either.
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
 11: bad_enum(stage="structure")
 12: bad_value(stage="structure")
 13: trailing_bytes(stage="document")
}
typedef string timestamp(write="rfc3339-micros",read="rfc3339-wide")
typedef string ModalityIdentifier(length="1..256")
typedef string LanguageTag(length="1..35")
typedef string CardResource(length="1..64")
typedef string HostKindProfile(length="1..64")
typedef string HostKindPath(length="1..128",pattern="no_control")
typedef string SpeechFormat(length="1..16")

// Absent HostAllowance permits all servable hosts. Present with [] permits none.
struct HostAllowance {
 1: required list<string> hosts
}(unknown_fields="refuse")
struct PickRequest {
 1: required string model
 2: required bool fresh
 3: optional HostAllowance allowed(omit="absent")
 4: optional string profile(omit="zero")
}(document="true",unknown_fields="refuse",doc="profile is what the chosen host must serve the model for, a profiles member or <owner>/<name>@<n>; empty is chat.")
// Profiles a host serves, the seed of an open catalogue shared with
// abstraction.inference host_profiles; a later profile is <owner>/<name>@<n>.
// chat and embed are the profiles with a context window; Offer answers
// context_source none for every other profile.
const list<string> profiles = ["chat","embed","transcription","speech","image","live","video"]
// Diagnostic descriptions observed by the server, including proof decorations.
// Neither is a stable principal/path identifier, filesystem path, or authorization
// proof. They are never accepted as request claims.
struct Caller {
 1: required string user_description
 2: required string path_description
}(unknown_fields="grant",doc="[Caller](https://openabstractions.github.io/reference.html#concept-router.caller-description). Diagnostic user and path descriptions observed by the server. They are display information, not stable identifiers, filesystem paths or authorization proof, and are never accepted as request claims.")
struct Observation {
 1: required Caller caller
 2: required i64 took_ms
 3: required i64 cache_age_ms
}(unknown_fields="grant")
enum ReasoningEffort {
 1: none
 2: low
 3: medium
 4: high
 5: max
 6: on
}(unknown="grant",reader="display",doc="abstraction.inference/chat@3 ChatReasoningEffort's words, as a model advertises them.")
struct ReasoningSupport {
 1: required list<ReasoningEffort> efforts(length="0..8")
 2: optional bool budget(omit="zero")
 3: optional ReasoningEffort default_effort(omit="absent")
}(unknown_fields="grant",doc="The reasoning controls a model takes. efforts are the levels the model has as its own; a level the host reads as another one is left out; budget is true when it also takes a reasoning token budget; default_effort is what it reasons at when the caller names none.")
struct Voice {
 1: required string id(length="1..256")
 2: optional string name(omit="zero",length="0..128")
 3: optional list<LanguageTag> languages(omit="zero",length="0..16")
}(unknown_fields="grant",doc="One voice a speech alias speaks. id is what abstraction.inference/speech@1 SpeechRequest voice takes for this alias. name is its display name, empty when the provider states none. languages are the BCP 47 tags it speaks, in the provider's order; empty when unstated. Display data; it grants nothing.")
struct ModelCapabilities {
 1: optional list<ModalityIdentifier> input(omit="zero",length="0..16")
 2: optional list<ModalityIdentifier> output(omit="zero",length="0..16")
 3: optional bool tools(omit="absent")
 4: optional bool structured_output(omit="absent")
 5: optional ReasoningSupport reasoning(omit="absent")
 6: optional list<string> extensions(omit="zero",length="0..64")
 7: optional list<Voice> voices(omit="zero",length="0..256")
 8: optional bool tools_strict(omit="absent")
 9: optional bool tools_required(omit="absent")
 10: optional bool tools_parallel(omit="absent")
}(unknown_fields="grant",doc="What one alias on its host takes and gives: input and output modalities (text, image, audio, video), tool calls, structured output, its reasoning controls, the chat@3 extension names it supports and, for a speech alias, the voices it speaks. tools_strict is true when it holds a tool's arguments to that tool's schema for a strict tool, tools_required when it honours a required or named tool choice, and tools_parallel when it takes parallel tool calls; abstraction.inference/chat@3 passes each of these to a model that states it and refuses it otherwise. Sources in order: the catalogue entry for the model, then the engine's own facts (a loaded vision projector, the chat template's tool section), then the hosted provider's model listing. A fact no source states is absent, never guessed. Display data; it grants nothing.")
struct Alias {
 1: required string host
 2: required string name
 3: required bool resident
 4: required bool servable
 5: optional bool hosted(omit="zero")
 6: optional list<string> profiles(omit="zero")
 7: optional list<string> held_in(omit="zero")
 8: optional i64 context_length(omit="zero")
 9: optional i64 effective_context_length(omit="zero")
 10: optional ModelCapabilities capabilities(omit="absent")
 11: optional i64 output_length(omit="zero",range="0..9223372036854775807")
}(unknown_fields="grant",doc="[Alias](https://openabstractions.github.io/reference.html#concept-router.alias): capabilities are this alias's own on its host, never merged with the same family on another host. hosted is true for a name read from a hosted server's model listing; such a name is never resident. profiles are what the host's own model metadata says this name serves; empty when the host reports none, and then its HostState profiles apply. held_in names the storage inventory stores holding an object this alias's own name or digest matches, in store order; empty when no store's object matches this name. host is empty exactly for a name no host serves, which a store holds and which is never resident or servable. context_length is the model's maximum supported context window in tokens, read from host metadata without loading it; zero when the host reports none. effective_context_length is a positive per-request context limit the host currently reports: the loaded value when the model is resident, otherwise its configured value when the host reports one; zero when unknown. A nonpositive or contradictory effective value is omitted. output_length is the output token limit the host's model listing or the engine package's profile key output states for this alias, the listing first; zero when neither states one.")
struct Component {
 1: required string store
 2: required string role
 3: optional string name(omit="zero")
}(unknown_fields="grant",doc="One [role-bearing object](https://openabstractions.github.io/reference.html#concept-model-identity.component) a store holds, folded into a [family](https://openabstractions.github.io/reference.html#concept-model.family-identity)'s detail rather than listed as a family of its own (abstraction.model/descriptor@1 MODEL-C3): store is the holder, role is projector, vae, or another value a storage inventory source's descriptor names, and name is the store's own name for the object when it named one.")
enum EngineCause {
 1: bound
 2: source_only
 3: incompatible
 4: unknown
 5: other
}(unknown="grant",reader="validate")
struct Engine {
 1: required string id(length="0..64")
 2: required string name(length="0..256")
 3: optional string version(omit="zero",length="0..256")
 4: required string source(length="0..256")
 5: optional string binding(omit="zero",length="0..32")
 6: optional string binding_reason(omit="zero",length="0..256")
}(unknown_fields="grant",doc="The provider's selected program loading weights, identified within its host and registration generation. Version is omitted when unreported. Source is display provenance, never an executable path or authority claim. binding is the engine's binding kind by its wire word and binding_reason its recorded reason, projected from the provider's endpoint description (engine.<id>.binding and engine.<id>.binding_reason) and shown in the engine's Technical details; both are omitted when the provider declared none.")
struct ModelEngine {
 1: required string host(length="0..4096")
 2: required string model(length="0..256")
 3: required string engine(length="0..64")
 4: required list<ModalityIdentifier> profiles(length="0..64")
 5: required string source(length="0..256")
 6: optional string role(omit="zero",length="0..64")
}(unknown_fields="grant",doc="An explicit configured content-object-to-engine association from the accepted provider registration or recipe. It asserts neither general format acceptance nor readiness, and is separate from the client/service binding and actual inference-route record.")
struct ModelObject {
 1: required string domain(length="0..4096")
 2: required string store(length="0..256")
 3: required string name(length="0..4096")
 4: optional string object(omit="zero",length="0..1024")
 5: optional string digest(omit="zero",length="0..135")
 6: optional string format(omit="zero",length="0..128")
 7: optional string architecture(omit="zero",length="0..256")
 8: optional string role(omit="zero",length="0..64")
 9: required list<ModelEngine> engines(length="0..64")
 10: required EngineCause cause
 11: required string why(length="0..4096")
}(unknown_fields="grant",doc="One storage content object projected with its source's model facts. Domain is empty locally; object is an opaque source ID and digest requires inventory evidence. A collection manifest is never one object. Missing identity or descriptor facts remain unknown. Existing Component retains the logical role/base-family relation. Why is plain display text, never parsed. Clients never display digest as page text.")
struct Family {
 1: required string family
 2: required list<Alias> names
 3: optional list<string> held_in(omit="zero")
 4: optional string family_source(omit="zero")
 5: optional list<Component> components(omit="zero")
 6: optional string title(omit="zero",length="0..128")
 7: optional list<ModelObject> objects(omit="zero",length="0..65536")
 8: optional list<ModelEngine> offered(omit="zero",length="0..65536")
}(unknown_fields="grant",doc="[Family](https://openabstractions.github.io/reference.html#concept-router.family-catalogue): names lists one alias per server and name; a name two servers serve appears twice, once per server. held_in names the storage inventory stores holding an object of this family, in store order, whether or not a host serves it; empty when no store reports one. A family whose names are all unservable is on this machine and answered by nothing. family_source is descriptor when the storage inventory published an abstraction.model/descriptor@1 naming this family, and alias when no descriptor names it and a program's own name for the model is the family; empty when the service reports neither. components lists a projector, VAE or other role-bearing object a store holds and this family's descriptor named as its base, or, when no descriptor could derive a base for it, an object that is this family's only content — held_in and family_source cover the family it was folded into or the family it stands in for either way; components exists to say the family answers for a part, not a whole model, when that is what it is. title is the model catalogue's display name for the family, empty when none is known; it is shown to people and never asked for. offered carries engine associations from kept registry model offers for models this machine lacks, each with source offer.")
struct ModelsSnapshot {
 1: required Observation observation
 2: required list<Family> models
}(unknown_fields="grant")
// A typed cause for a host whose model listing could not be observed. Only
// transport_unavailable establishes only that this listing route was
// unavailable for the observation; callers must not infer a cause from
// HostState.why or claim that every host is offline.
enum AvailabilityCause {
 1: transport_unavailable
 2: credential
 3: rights
 4: configuration
 5: malformed
 6: unknown
 7: other
}(unknown="grant",reader="validate")
struct ResidentModel {
 1: required string model(length="1..256")
 2: optional list<CardResource> cards(omit="zero",length="0..64")
 3: optional i64 bytes(omit="zero")
 4: optional timestamp last_used(omit="zero")
 5: optional timestamp unload_at(omit="zero")
 6: optional string loaded_by(omit="zero",length="0..16")
 7: optional string load_reason(omit="zero",length="0..256")
 8: optional bool unloadable(omit="zero")
}(unknown_fields="grant",doc="One model a host holds loaded now, as its host reports it. model is a name in the host's resident list. cards are the abstraction.resource/table@1 resources the model occupies, card:<n>, one per card. bytes is the memory the host reports the model holds. last_used is when a request last used it. unload_at is when the host unloads it if nothing uses it: last_used plus the holder's idle time for OA's model host, and the host's own expiry for any other host; it is omitted for a pinned model. loaded_by is oa when OA loaded the model and lent it to the engine, and engine when the engine read the model file itself; load_reason is then the one-line reason the loan was not made. unloadable is true when residents@1 Unload can free this model: OA's model host, or a wire with an unload. Each host adapter fills what its host reports and omits the rest. Display data; abstraction.resource/table@1 stays the authority for holds and accounting.")
struct HostState {
 1: required string host
 2: required string base
 3: required bool up
 4: required string why
 5: required i64 installed
 6: required list<string> resident
 7: required bool servable
 8: optional bool hosted(omit="zero")
 9: optional string wire(omit="zero")
 10: optional string credential(omit="zero")
 11: optional string declared_by(omit="zero")
 12: optional list<string> profiles(omit="zero")
 13: optional string domain(omit="zero")
 14: optional AvailabilityCause availability_cause(omit="absent")
 15: optional list<Engine> engines(omit="zero",length="0..64")
 16: optional list<ResidentModel> residents(omit="zero",length="0..256")
}(unknown_fields="grant",doc="residents details each resident model its host reports facts for: its cards, size, last use and unload time. domain names the remote runtime a host belongs to: an oa-remote@1 host lists itself, and each host that runtime reports, named <remote>/<host>, with domain <remote>. The remote runtime's names, states and credential names are its own; its credentials stay on it. profiles are what the host serves: those its registration declares, or its wire's default (every seeded profile for a host on this machine and openai-compatible, chat for another wire). declared_by names what registered the host: operator for a person's settings, the product's name for a host that product's own record declared, or default for a built-in address; it is omitted when unknown. A hosted server is a provider endpoint reached over the network by its wire kind, one of wire_kinds or <owner>/<name>@<n>. credential names the abstraction.credentials entry the service applies to its listing and requests; the snapshot carries the name and never a header value. A listing the applier refuses reads up false with why credential:<outcome>:<name>. A host on this machine omits all three.")
struct HostProbe {
 1: optional string os(omit="zero",length="0..16")
 2: optional string path(omit="zero",length="0..260",pattern="no_control")
 3: optional string json_pointer(omit="zero",length="0..96",pattern="no_control")
 4: optional string env(omit="zero",length="0..64",pattern="no_control")
 5: optional string port_pointer(omit="zero",length="0..96",pattern="no_control")
 6: optional string host_pointer(omit="zero",length="0..96",pattern="no_control")
 7: optional string when_pointer(omit="zero",length="0..96",pattern="no_control")
 8: optional string when_equals(omit="zero",length="0..96",pattern="no_control")
 9: optional string requires(omit="zero",length="0..260",pattern="no_control")
}(unknown_fields="grant",doc="One place on this machine where a local server's own records say where it listens. The router reads it when it surveys hosts and never connects, runs a command or polls to find an address. os limits the probe to one GOOS value; empty applies everywhere. path is a file, with {home} for the account's home folder and {appdata} for its roaming application data folder; json_pointer names the address in that file as host:port or a URL. env names an environment variable of the person's session whose value is the address as host, host:port or a URL. port_pointer and host_pointer name a port and a listening interface in path; the address joins them with default_base's scheme, and an absent or unspecified interface reads as loopback. when_pointer and when_equals make the probe apply only when the value at when_pointer in path equals when_equals, a JSON literal. requires is a path that must exist. Every condition of one probe must hold. A probe with neither an address source nor a condition-only match yields nothing; a probe whose conditions hold but which names no address yields default_base.")
struct HostKind {
 1: required string kind(length="1..64",pattern="no_control")
 2: required string title(length="1..128",pattern="no_control")
 3: required string wire(length="1..64",pattern="no_control")
 4: optional string default_base(omit="zero",length="0..128",pattern="no_control")
 5: optional map<HostKindProfile,HostKindPath> paths(omit="zero",length="0..8")
 6: optional list<SpeechFormat> speech_formats(omit="zero",length="0..16")
 7: optional list<HostProbe> probes(omit="zero",length="0..6")
 8: optional string models_wire(omit="zero",length="0..64",pattern="no_control")
}(unknown_fields="grant",doc="One kind of local server the router can reach. kind is its stable name and title its display name. wire is the protocol the router asks it for work over, one of wire_kinds or <owner>/<name>@<n>. models_wire is the protocol the router reads its model list, loaded models and context windows through and asks it to load a model through: one of models_wires, or empty for the inference wire's own model list with no loaded state; a server read another way is reached through its package's provider. default_base is the address its vendor documents. paths maps a profile to the request path that profile is served at below the base. speech_formats are the audio formats its speech path produces. probes are where its own records say where it listens, in order; the first that yields an address wins.")
struct HostKinds {
 1: required list<HostKind> kinds(length="0..16")
}(unknown_fields="grant",doc="The catalogue document host-kinds.json: the local server kinds the router reaches by data. Core ships one from its installer; engine packages and integrations add kinds through their declarations. A kind routes requests to a server and grants nothing.")
// Protocols a host's model list, loaded models and loads are read through,
// beside its inference wire. Each is a protocol more than one program
// implements or OpenAbstractions serves to apps itself: ollama-api is
// /api/tags, /api/ps and a load through /api/generate with an empty prompt.
// A server whose model list follows one product's own API is reached through
// the provider of the package that connects that product, which serves
// models@1. No value is added for one product.
const list<string> models_wires = ["ollama-api"]
// caller and user retain diagnostic descriptions including proof decorations;
// they are not stable identifiers or authorization proof.
struct Ask {
 1: required timestamp at
 2: required string caller
 3: required string user
 4: required string model
 5: required string family
 6: required string verdict
 7: required string host
}(unknown_fields="grant")
struct HostsSnapshot {
 1: required Observation observation
 2: required list<HostState> hosts
 3: required list<string> doubled
 4: required list<Ask> asked
}(unknown_fields="grant")
// Verdict strings remain open to future values; current provider vocabulary follows.
// hosted names a permitted hosted server, ranked after resident and would-load
// hosts on this machine. Decision.endpoint is empty for every verdict in
// router@1, because the service performs every call and no endpoint or key
// reaches the caller. no-host
// means no servable host serves the requested profile, or the hosts holding
// the model serve it only for other profiles.
const list<string> verdicts = ["resident","would-load","hosted","unservable","not-here","unparseable","unauthorised","no-host"]
// Wire kinds a hosted server speaks. The seed is open: a provider serving another
// wire names it <owner>/<name>@<n>, and a hosted server entry naming a wire no
// provider in the receiving runtime serves is listed up false with why
// unsupported_wire:<kind>. Registration is the runtime's host management call.
// oa-remote@1 is another runtime reached over the mutual-TLS remote transport:
// its router@1 Models and Hosts are read there and chat@1 is delegated there.
// The values are the wire kinds earlier runtimes knew. A package adds a kind
// through host kinds, and no value is added here.
const list<string> wire_kinds = ["openai-compatible","anthropic-messages","deepgram-prerecorded","elevenlabs-stream","stability-v2beta","fal-queue","replicate-predictions","openai-realtime","oa-remote@1"]
// The consumer contract name the router service gives abstraction.credentials
// applier@1 when it applies a hosted server's credential to a listing request.
const list<string> credential_consumers = ["abstraction.router/router@1"]
struct Decision {
 1: required string asked
 2: required string family
 3: required string verdict
 4: required string host
 5: required string model
 6: required string endpoint
 7: required list<string> installed_on
 8: optional HostAllowance authorised(omit="absent")
 9: required list<string> withheld
 10: required i64 loads
 11: required string why
}(unknown_fields="grant")
struct PickResult {
 1: required Observation observation
 2: required Decision decision
}(unknown_fields="grant")
enum Placement {
 1: local
 2: hosted
 3: any
}(unknown="refuse",reader="act")
struct OfferRequest {
 1: required string profile
 2: required Placement placement
 3: required i64 reserve
 4: required bool fresh
}(unknown_fields="refuse",doc="profile is a profiles member or <owner>/<name>@<n>; empty is chat. placement local counts servers on this machine, hosted counts hosted servers and remote runtimes, any counts both. reserve is the output budget in tokens the caller plans to keep for the answer; 0 keeps none. fresh surveys the servers first.")
enum ContextSource {
 1: effective
 2: maximum
 3: default
 4: unknown
 5: none
}(unknown="grant",reader="validate")
struct Offer {
 1: required string family
 2: required list<string> names
 3: required list<string> servers
 4: required i64 context
 5: required ContextSource context_source
 6: required i64 input
 7: optional list<string> unknown(omit="zero")
 8: optional string title(omit="zero",length="0..128")
 9: optional i64 output(omit="zero",range="0..9223372036854775807")
 10: optional ReasoningSupport reasoning(omit="absent")
}(unknown_fields="grant",doc="names are the counted aliases in UTF-8 byte order; the first is the name to ask for. servers are the servers counted, in preference order. context is the smallest bound across the counted aliases, 0 when context_source is unknown or none. context_source says where the smallest bound came from: effective for a server-reported request limit, maximum for a model maximum, default for the profile's catalogue default when no server reported a length, unknown when a counted server fixes its window at load and reported none, none for a profile without a context window. input is context minus the request's reserve, 0 when nothing remains or context is 0. unknown names the aliases whose server reported no usable request limit, as <server>/<name>. title is the family's display name as in Family. output is the smallest output_length across the counted aliases that state one, 0 when none does. reasoning is the reasoning controls every counted alias takes: the levels all of them have, budget when all take one, and their shared default. Display data; it grants nothing.")
// Offered carries current model offers. Invalid is unsupported request
// semantics; unavailable is an uncertain offer or policy decision. Forbidden
// is a receiving boundary refusal; not_permitted is the subject's policy.
enum OfferOutcome {
 1: offered
 2: invalid
 3: unavailable
 4: forbidden
 5: not_permitted
}(unknown="refuse",reader="act")
struct OfferSnapshot {
 1: required Observation observation
 2: required list<Offer> offers
 3: required OfferOutcome outcome
}(unknown_fields="grant",doc="Exactly offered carries observation and offers. Every refusal carries an empty observation and no offers; it makes no model availability claim.")
struct OfferObservation {
 1: required Observation observation
 2: required list<Offer> offers(length="0..4096")
 3: required OfferOutcome outcome
 4: required string cursor(length="0..256")
}(unknown_fields="grant",doc="One long-poll Offer reading. Exactly offered carries observation, offers and cursor, a digest of the offers; it answers once that digest differs from the cursor given, or when wait_ms ends. Every refusal carries an empty observation, no offers and an empty cursor; it makes no model availability claim.")
// Codes Router handlers send on the reply error channel, beside the
// dispatcher's own. A provider may pass through a code of its own.
const list<string> router_error_codes = ["internal", "invalid_request", "caller_refused", "unknown_operation", "unavailable", "forbidden"]

enum ModalityOutcome {
 1: page
 2: gap
 3: invalid
 4: forbidden
 5: unavailable
 6: not_permitted
}(unknown="refuse",reader="act")
struct ModalityPage {
 1: required ModalityOutcome outcome
 2: required list<ModalityIdentifier> modalities(length="0..64")
 3: required string next(length="0..256")
 4: required bool complete
}(unknown_fields="grant",doc="page carries at most 64 distinct modality IDs, each at most 256 UTF-8 bytes, in UTF-8 byte order. next is an opaque cursor of at most 256 bytes, empty exactly when complete. The catalogue contains the seed modalities and valid current registered host declarations, independently of model availability. Other outcomes carry no modalities, an empty next and complete false. gap requires restarting with an empty cursor.")

enum HostsObservationOutcome {
 1: changed
 2: unchanged
 3: gap
 4: forbidden
 5: unavailable
 6: invalid
}(unknown="refuse",reader="act")
struct HostsObservation {
 1: required HostsObservationOutcome outcome
 2: required string next(length="0..256",pattern="no_control")
}(unknown_fields="grant",doc="Signal-only invalidation of Hosts (ROUTE-D17). Changed and unchanged carry the next cursor; an empty after answers changed at once with the current cursor. Gap carries the supplied cursor; restart with an empty after. Forbidden, unavailable and invalid carry an empty next. It carries no hosts: the caller reads Hosts again.")

service Router {
 ModalityPage Modalities(1:string cursor(length="0..256"),2:i64 limit)(list="cursor",list_end="complete",remote="see", readonly="true", doc="Read the modality catalogue under inventory.read without surveying hosts. limit is 1..64; cursor is at most 256 UTF-8 bytes. Empty cursor starts a listing. Continuations bind caller, runtime instance and catalogue; changed or foreign cursors give gap. Every page uses one current catalogue snapshot. Invalid bounds give invalid; policy refusal gives not_permitted and decision outage gives unavailable, with no partial disclosure.")
 ModelsSnapshot Models(1:bool fresh)(remote="see", readonly="true", doc="Read model families and aliases. Fresh requests survey the existing hosts.")
 HostsSnapshot Hosts(1:bool fresh)(remote="see", readonly="true", doc="Read host residency, duplicate families and routing audit. Who holds the card is abstraction.resource/table@1, outside this subset.")
 PickResult Pick(1:PickRequest request)(remote="see", readonly="true", doc="Choose a permitted host without loading any model. Missing allowance permits all hosts; an explicit empty allowance permits none. Attribution comes from the bound caller.")
 OfferSnapshot Offer(1:OfferRequest request)(remote="see", readonly="true", doc="List the families a caller may ask for a profile, one name each and the conservative context, after the request's placement and answer reserve. Gated by abstraction.router/inventory.read.")
 OfferObservation ObserveOffer(1:OfferRequest request, 2:string cursor(length="0..256"), 3:i64 wait_ms)(remote="see", readonly="true", doc="Wait up to wait_ms milliseconds for the request's Offer answer to differ from cursor, then answer it with its cursor. An empty cursor answers at once; fresh surveys the servers before the first reading only. The router's own survey clock and registration changes renew what a wait reads. wait_ms outside 0..30000 gives invalid. Gated as Offer is (ROUTE-A2); rules in ROUTE-D11.")
 HostsObservation ObserveHosts(1:string after(length="0..256",pattern="no_control"), 2:i64 wait_ms(range="0..30000"))(remote="see", readonly="true", observe="after",observe_gap="gap",observe_on="changed,unchanged", doc="Wait up to wait_ms milliseconds for anything Hosts would answer differently: the router's survey results and registration and pairing changes, the inputs ObserveOffer follows, and each routing decision, which Hosts answers in its asked audit (ROUTE-D17). It never starts a survey; Hosts(fresh) asks for one. Gated as Hosts is, rechecked after every read and wake. Runtime restart or a foreign caller cursor gives gap. An earlier router@1 answers unknown_method.")
}(wire_name="abstraction.router/router@1",error_codes="router_error_codes",doc="Read existing model hosts and choose where a caller may ask. Decisions do not enforce access to hosts outside the router.")

// What a person or agent asked of a loaded model, and what happened.
enum ResidentOutcome {
 1: loaded
 2: loading
 3: unloaded
 4: unloading
 5: not_loaded
 6: insufficient
 7: kept
 8: unsupported
 9: unknown
 10: invalid
 11: forbidden
 12: unavailable
}(unknown="grant",reader="display")

struct ResidentChange {
 1: required ResidentOutcome outcome
 2: required string host(length="0..256")
 3: required string model(length="0..256")
 4: optional i64 freed(omit="zero",range="0..9223372036854775807")
 5: optional string reason(omit="zero",length="..200",pattern="no_control")
}(unknown_fields="grant",doc="The answer to Load or Unload. loaded and unloaded mean done. loading and unloading mean the change goes on after the caller's time ended, and Hosts shows its end. not_loaded answers Unload for a model the host does not hold. insufficient means the memory a load needs is held by programs that are never asked (RES-L3), and reason names the program holding most of it. kept means the person keeps the memory of the app the change would ask (RES-L3's switch). unsupported means the host's wire has no load or unload. freed is the bytes the resource's total fell by on unloaded. reason is display-grade text, never a path.")

service Residents {
 ResidentChange Load(1:string host(length="1..256",pattern="no_control"),2:string model(length="1..256",pattern="no_control"))(remote="call",idempotent="true",doc="Load model on host as a request for it would, and keep it loaded until its memory is needed (MODELHOST-H8). Holders of the memory it needs are asked to yield at the end of their running calls. The call waits for the load to finish within the caller's time; past it the load goes on and the answer is loading. A model already loaded answers loaded. A host named <remote>/<host> is asked on that runtime. Gated by abstraction.router/resident.load on resource abstraction.router/residents@1.")
 ResidentChange Unload(1:string host(length="1..256",pattern="no_control"),2:string model(length="1..256",pattern="no_control"))(remote="call",idempotent="true",doc="Free the memory model holds on host. OA's model host waits until no call uses the model, saves each conversation, then stops it; calls that arrive meanwhile wait and load it again afterwards. A stock server is sent its wire's unload after the router's own calls to that model end. The call waits within the caller's time; past it the stop goes on and the answer is unloading. A host named <remote>/<host> is asked on that runtime. Gated by abstraction.router/resident.unload on resource abstraction.router/residents@1.")
}(wire_name="abstraction.router/residents@1",error_codes="router_error_codes",doc="Load and free the models hosts hold, for the Panel's Models page and any caller its rights allow. Every call asks the configured rights decision with no cached permit; with none every call is forbidden.")
