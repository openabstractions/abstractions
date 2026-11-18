namespace * abstraction.facade.registration
include "facade.thrift"
include "appmodel.thrift"
include "../abstraction-download/request.thrift"
include "../abstraction-rights/rights.thrift"
include "../abstraction-config/config.thrift"

// abstraction.facade/registry@3, the program directory the runtime serves:
// providers, hosts and agent applications register, replace, remove and
// observe their records here. New programs use registry@3; registry@1 and
// registry@2 are older projections of the same records.
// Higher Facade module only; published facade.thrift/go-core stays unchanged.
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
 4: bad_timestamp(stage="grammar")
 5: wrong_type(stage="grammar")
 6: depth_exceeded(stage="grammar")
 7: duplicate_key(stage="structure")
 8: duplicate_field(stage="structure")
 9: unknown_field(stage="structure")
 10: missing_field(stage="structure")
 11: bad_enum(stage="structure")
 12: bad_value(stage="structure")
 13: encoded_size(stage="structure")
 14: trailing_bytes(stage="document")
}

typedef string timestamp(write="rfc3339-micros",read="rfc3339-wide")
typedef string Name(length="1..64",pattern="no_control")
typedef string Revision(length="0..256",pattern="no_control")
typedef string OfferWord(length="1..64",pattern="no_control")
typedef string ModelName(length="1..256",pattern="no_control")
typedef string Modality(length="1..128",pattern="no_control")
typedef string ServiceName(length="1..128",pattern="no_control")
typedef string ResourceName(length="1..256",pattern="no_control")
typedef string Argument(length="1..4096",pattern="no_control")
typedef string Reason(length="0..256",pattern="no_control")
typedef string CheckKind(length="1..128",pattern="no_control")
typedef string DisplayKey(length="1..64",pattern="no_control")
typedef string DisplayValue(length="0..256")

enum Source {
 1: installation
 2: operator
 3: self_registration
 4: product_record
 5: built_in
}(unknown="refuse",reader="act")
enum State {
 1: pending_approval
 2: enabled
 3: disabled
}(unknown="refuse",reader="act")
enum Verification {
 1: verified
 2: missing
 3: changed
 4: unverified
}(unknown="refuse",reader="act",doc="Runtime probe observation separate from lifecycle intent. Verified means present and matching recorded identity/publisher; missing means absent; changed means a different image/signer; unverified means no platform evidence.")
enum Placement {
 1: local
 2: hosted
 3: any
}(unknown="refuse",reader="act",doc="Same wire values and meanings as the existing Manifest router.Placement. Local shared owner avoids a router/facade include cycle.")
enum Activation {
 1: on_demand
 2: attach
}(unknown="refuse",reader="act")
enum IdentityEvidence {
 1: none
 2: program
 3: remote
}(unknown="refuse",reader="act",doc="Observed identity category, not a new proof ladder. HTTP model servers without native program proof report none; program and remote require independently established subject/key evidence.")
enum FacetKind {
 1: provider
 2: host
 3: remote
 4: application
}(unknown="refuse",reader="act",doc="The host wire spelling remains unchanged; prose calls it a model server.")
enum ProducerCheckState {
 1: current
 2: repaired
 3: stale
 4: refused
 5: unverified
}(unknown="refuse",reader="act")
struct ProducerCheck {
 1: required CheckKind kind
 2: required string copy(length="0..256",pattern="no_control")
 3: required ProducerCheckState state
 4: required Reason reason
 5: required timestamp checked
}(unknown_fields="refuse",doc="Producer assertion validated by the runtime. Kind is the governed open build-time vocabulary <owner>/<name>, not a display string or an authority claim. copy identifies one copy within the kind. reason follows D87 domain:word:detail as open display text. checked is the producer's claimed check time. Custom/unknown copies are unverified; readiness remains independent. No runtime kind-registration method is introduced.")
struct ServiceState {
 1: required ServiceName service
 2: required facade.ServiceReadiness readiness
 3: required Reason reason
 4: required list<ServiceName> guarantees(length="0..64")
 5: required map<DisplayKey,DisplayValue> capabilities(length="0..32")
 6: required string definition_hash(length="71..71",pattern="no_control")
}(unknown_fields="grant",doc="endpoint@2 service observation. definition_hash is sha256: plus64 lowercase hex over this service version's canonical wire form (CONV-V2), verified by the definition-hash owner. reason retains readiness errors and is empty when ready. capabilities remain display-only. Program-level producer checks belong to Description and are independent of service readiness.")
enum DescriptionOutcome {
 1: described
 2: forbidden
 3: unavailable
 4: invalid
 5: unsupported
}(unknown="refuse",reader="act")
struct Description {
 1: required DescriptionOutcome outcome
 2: required string program(length="0..256")
 3: required string version(length="0..256")
 4: required list<ServiceState> services(length="0..64")
 5: optional rights.RefusalDetail refusal(omit="absent")
 6: required Reason reason
 7: optional list<ProducerCheck> checks(omit="zero",length="0..64")
}(max_encoded="1048576",unknown_fields="grant",doc="Complete endpoint@2 description with each advertised service's definition hash and one program-level producer-check list. Checks are independent of service readiness; absence means unobserved, never verified. Forbidden/unavailable authority refusals carry the single Rights-owned RefusalDetail; other outcomes omit it. Unsupported carries the existing bounded reason with D87 unsupported:not_implemented words; no closed staged-reason vocabulary is frozen. Non-described replies disclose no program/version/services/checks. Endpoint@1 and its closed Description/ServiceState remain unchanged. The compact value ceiling excluding insignificant JSON whitespace is IPC-F1; an oversized whole reply is unavailable/bound:reply_bytes without truncation.")
service EndpointV2 {
 Description Describe()(remote="see",readonly="true",doc="Read readiness, definition hashes and optional producer-check observations. Starts, verifies, repairs and grants nothing. Unavailable producer checks stay unverified; a supervised exit may establish refusal but never successful verification.")
}(wire_name="abstraction.facade/endpoint@2",doc="Typed successor description. The complete shape is drafted; automatic dispatcher/runtime support remains pending implementation and review.")

// Registry owns the declared engine assertion; Router owns its live projection
// with independently supplied source provenance. These are intentionally unequal.
struct EngineFact {
 1: required Name id
 2: required string name(length="1..256")
 3: optional string version(omit="zero",length="0..256")
}(unknown_fields="refuse",doc="Provider assertion about its selected engine. Runtime supplies registration provenance when projecting to router.Engine. No general format acceptance, executable path, readiness or grant is asserted.")
struct RecipeObject {
 1: required string role(length="1..64",pattern="no_control")
 2: required string digest(length="0..135",pattern="no_control")
 3: required string store(length="0..256",pattern="no_control")
 4: required string object(length="0..1024",pattern="no_control")
}(unknown_fields="refuse",doc="Exactly one identity alternative: canonical algorithm:lowercase-hex digest, or both nonempty store and opaque object. Reject bare/uppercase digest and partial pairs before lookup, as Target's exactly-one precedent. Every listed object is required. Digest association requires hashed storage evidence; a filename/family alone proves no association.")
struct ModelRecipe {
 1: required ModelName model
 2: required Name engine
 3: required list<Modality> modalities(length="1..16")
 4: required list<RecipeObject> objects(length="1..16")
}(unknown_fields="refuse",doc="Exact configured model/engine association. Engine references a declared EngineFact and model/modalities stay within this facet's explicit allowlist. All companions must be identified before router projection. No optional companion or capability inference.")
struct OfferFile {
 1: required string role(length="1..64",pattern="no_control")
 2: required string name(length="1..256",pattern="no_control")
 3: required request.Artifact artifact
 4: required list<request.Source> sources(length="1..16")
 5: optional string path(omit="zero",length="1..512",pattern="no_control")
}(unknown_fields="refuse",doc="One file of a model offer. role is the model part's role, name is for display, and artifact fixes the digest and positive size. sources are the exact ordered sources of its Download request. path is where the provider reads the file, slash-separated and relative to its model root; a path that is absolute or has an empty, . or .. segment is invalid. It is launch data and grants nothing.")
struct OfferResources {
 1: optional i64 base(omit="absent",range="0..9223372036854775807")
 2: optional i64 peak(omit="absent",range="0..9223372036854775807")
 3: optional i64 kv_bytes_per_token(omit="absent",range="0..1099511627776")
 4: optional i32 conversation_slots(omit="absent",range="1..256")
}(unknown_fields="grant",doc="What a launch of an offered model needs, as launch data that grants nothing. base is the bytes a launch needs beyond its files and the cache term. peak is the measured need of a launch at this offer's settings; a reader that states a need takes it where present. Otherwise a launch needs the size of its files, plus kv_bytes_per_token times its context times conversation_slots, plus base. kv_bytes_per_token is the bytes of cache one token of one conversation holds, main and draft model together. conversation_slots is the most conversations one launch keeps resident, each with its full context. An absent number adds zero, and an absent conversation_slots reads as one.")
struct OfferTiming {
 1: required OfferWord size
 2: required i32 frames(range="1..100000")
 3: required i64 seconds(range="1..86400")
}(unknown_fields="grant",doc="A measured run of an offered model that makes pictures or video, on the package's own engine: the output size, spelled as an offer's sizes spell it, the frames made and the seconds the run took. It is display data and grants nothing.")
struct OfferOption {
 1: required string name(length="1..64",pattern="no_control")
 2: required list<OfferWord> values(length="1..32")
}(unknown_fields="grant",doc="One choice a person may make for an offered model: its name and the values it takes. It is launch data the engine reads and grants nothing.")
struct ModelOffer {
 1: required string model(length="1..256",pattern="no_control")
 2: required string title(length="1..128",pattern="no_control")
 3: required string engine(length="1..64",pattern="no_control")
 4: required list<Modality> modalities(length="1..16")
 5: required string license(length="1..256",pattern="no_control")
 6: optional string terms(omit="zero",length="1..4096",pattern="no_control")
 7: required list<OfferFile> files(length="1..64")
 8: optional string license_url(omit="zero",length="1..2048",pattern="no_control")
 9: optional string source_page(omit="zero",length="1..2048",pattern="no_control")
 10: optional list<OfferWord> sizes(omit="zero",length="..32")
 11: optional OfferResources resources(omit="absent")
 12: optional list<OfferOption> options(omit="zero",length="..16")
 13: optional i64 max_context(omit="absent",range="1..1073741824")
 14: optional string base_model(omit="zero",length="1..256",pattern="no_control")
 15: optional list<OfferTiming> timings(omit="zero",length="..16")
}(unknown_fields="grant",doc="A model offered by a declared engine. model uses the name its recipe uses when installed, title is display text, engine is the id of one of the provider's EngineFact entries, and modalities name its uses. license is an SPDX identifier or the terms' name. terms is the name of terms the person accepts before the files are fetched. Every file is required. license_url is a display link to the page of the licence text, which nothing accepts or enforces, and source_page the model's publisher page, both display data. sizes are the output sizes the model makes, each WIDTHxHEIGHT as an image request spells its size. resources are what a launch of the model leases, and options the choices a person may make for it, both launch data. max_context is the most tokens one conversation may hold, at most the trained length; absent, the runtime's context for the use is the only one. base_model is the model of another offer in the same models.json that this offer is a variant of, such as another quantisation or a fine-tune; an unknown name is ignored with one log line, and an offer without base_model is ranked as a model of its own. timings are measured runs of a picture or video model on the package's own engine; absent, no time is stated for the model. An offer conveys no readiness or download authority, and none of its fields grants anything.")
struct ModelOffers {
 1: required list<ModelOffer> offers(length="0..256")
}(unknown_fields="grant",doc="Complete model offers decoded from models.json in an admitted provider package. The runtime reads this file from a package root that only an administrator can change; a provider in any other folder states its offers with DeclareOffers. Where both name the same model on the same engine, the provider's declared offer wins. It does not assert readiness or download authority.")
struct ScopedModel {
 1: required Modality modality
 2: required ModelName model
}(unknown_fields="refuse",doc="A typed modality/model pair. Colons in model names are literal and need no escaping; old profile:model packing exists only in published compatibility projections.")
struct RequiredExtension {
 1: required Modality modality
 2: required string key(length="1..128",pattern="no_control")
}(unknown_fields="refuse")
struct ProviderFacet {
 1: required Name name
 2: required list<Argument> arguments(length="0..64")
 3: required string endpoint(length="1..64",pattern="no_control")
 4: required list<ServiceName> services(length="1..16")
 5: required list<ServiceName> guarantees(length="0..64")
 6: required Activation activation
 7: required list<ResourceName> resources(length="0..64")
 8: required list<ScopedModel> models(length="0..64")
 9: required list<RequiredExtension> required_extensions(length="0..64")
 10: required list<EngineFact> engines(length="0..64")
 11: required list<ModelRecipe> recipes(length="0..64")
 12: optional list<config.ConfigKey> config_keys(omit="zero",length="0..64")
}(max_encoded="262144",unknown_fields="refuse",doc="Native oa-native@1 provider facet. Literal arguments retain {endpoint} substitution only. Modalities/models/extensions are validated as one registration epoch. Its producer owns argument interpretation and recipe selection; runtime projects typed facts without importing provider code. Activation uses the existing registry on_demand/attach modes; remote facets use their separate record. config_keys declares unique exact configuration catalogue keys read by this provider. At Keep, the native owner captures that list with held-image FileKey and program evidence and writes only its exact key.read rules; Remove retires those rules. A declaration alone grants nothing, and a read must recheck the actual native peer against the kept image.")
struct ServerFacet {
 1: required Name name
 2: required string base(length="1..4096",pattern="no_control")
 3: required string kind(length="1..128",pattern="no_control")
 4: required bool hosted
 5: required list<Modality> modalities(length="1..16")
 6: required string credential(length="0..64",pattern="no_control")
 7: optional facade.DeclarationCeiling ceiling(omit="absent")
}(unknown_fields="refuse",doc="Foreign HTTP model server. Native program proof is absent and identity_evidence is none. Existing URL, credential-host and ceiling owners validate configuration. Local servers carry no credential or ceiling. The host facet wire spelling is retained.")
struct RemoteFacet {
 1: required Name name
 2: required string endpoint(length="1..4096",pattern="no_control")
 3: required string server_name(length="1..253",pattern="no_control")
 4: required string server_key_sha256(length="64..64",pattern="no_control")
 5: required string credential(length="0..64",pattern="no_control")
 6: required list<Modality> modalities(length="1..16")
}(unknown_fields="refuse",doc="Paired remote facet. Pin is64 lowercase hex SPKI SHA256; endpoint/server name use existing C-69 validators. Runtime pairing owns its client machine key. No PEM roots, certificate or key paths travel here. Remote subject key is remote:<spki>; no caller/process authority is inferred from configuration.")

typedef string HostArgument(length="1..4096",pattern="no_control")
typedef string NetworkHost(length="1..253",pattern="no_control")
typedef string FeatureName(length="1..128",pattern="no_control")
typedef string InstanceName(length="1..128",pattern="no_control")
struct HostRecipe {
 1: required list<HostArgument> arguments(length="0..64")
 2: required i32 readiness_deadline_ms
}(unknown_fields="refuse",doc="Start the held manifest-owning image with at most64 literal arguments of1..4096 bytes and a 100..30000 ms readiness deadline. Runtime holds private stdio using the existing OA length-framed carrier with MCP JSON-RPC bodies. No payload becomes argv. Caller cancellation ends its wait; accepted work retains its owner.")
struct ActivationVerb {
 1: required string name(length="1..64",pattern="no_control")
 2: required appmodel.CommandClass class
 3: required json input_schema(length="2..65536")
}(unknown_fields="refuse",doc="A unique application-local name: lowercase letter followed by lowercase letters, digits or underscore; names in appmodel.binding_tools are reserved and refuse manifest validation. class reuses appmodel effect classes. input_schema is a JSON Schema object of at most65536 encoded bytes, validated by the existing schema owner before handler dispatch; it imports no kind.verb constraint. The existing tools/call name is this verb and arguments preserve the original validated payload bytes. Initial activation needs no ContextRef; HostActivationResult is the dedicated host delivery answer.")
struct RequestedPermission {
 1: required string action(length="1..128",pattern="no_control")
 2: required json resource(length="1..16384")
 3: required string purpose(length="0..4096")
}(unknown_fields="refuse",doc="The app's requested permissions. Registration grants nothing. The person's Connect writes eligible requests as the app's own rules (FAC-C3). The registered action selects its resource schema and actual input preparation owner. Unknown actions, unsupported input and unavailable validation refuse registration. Sensitive requests require nonempty purpose.")
struct NetworkRequirement {
 1: required list<NetworkHost> hosts(length="0..64")
}(unknown_fields="refuse",doc="At most64 unique lowercase hostnames, each1..253 bytes, validated by the existing credentials host-name grammar. No URL, port or wildcard. Use still requires existing reach and credential policy.")
struct ModelNeed {
 1: required string modality(length="1..128",pattern="no_control")
 2: required list<FeatureName> required_features(length="0..64")
 3: required i64 minimum_context
 4: required Placement placement
 5: required i64 reserve
}(unknown_fields="refuse",doc="Modality and feature requirements use the existing router and inference catalogues. minimum_context is a nonnegative TOTAL window compared with Offer.context; reserve is nonnegative and separate from Offer.input. Unknown/none cannot meet a positive minimum. Features require advertised/verified capability evidence; unknown support leaves this need unmet. No model-name inference or authority grant.")
struct Needs {
 1: required list<request.Request> files(length="0..64")
 2: required list<ModelNeed> models(length="0..16")
}(unknown_fields="refuse",doc="At most64 file and16 model needs. Files reuse the provider-path-free download admission request and require a canonical known digest; size0 remains unknown. Provider owns its sink. Unsupported sources or unavailable owners leave the need unmet; no implicit download or credential permission.")
struct Chooser {
 1: required string name(length="1..64",pattern="no_control")
 2: required string modality(length="1..128",pattern="no_control")
}(unknown_fields="refuse",doc="One application-owned selection-policy name and its modality. name uses the existing selection grammar [a-z0-9][a-z0-9_-]{0,63}; modality is a known inference modality. At most16 unique names per manifest. This is chooser metadata; it creates no policy, grant or invocation capability. Selection state remains scoped to the actual receiving account and native program.")
struct Choosers {
 1: required list<Chooser> entries(length="0..16")
}(unknown_fields="refuse",doc="The explicitly declared chooser list. Empty means no chooser. An absent Manifest.choosers preserves the existing legacy convention until its separately reviewed migration.")
enum SettingKind {
 1: boolean
 2: integer
 3: bytes
 4: duration
 5: text
 6: choice
}(unknown="grant",reader="validate",doc="The config ValueKind words an app's own setting may use. Registration refuses another word.")
struct SettingDeclaration {
 1: required config.ConfigKey key
 2: required SettingKind kind
 3: required config.ConfigReason description
 4: optional i64 minimum(omit="absent")
 5: optional i64 maximum(omit="absent")
 6: optional list<config.ConfigKey> choices(omit="zero",length="0..16")
 7: optional bool lockable(omit="zero")
 8: optional bool default_boolean(omit="zero")
 9: optional i64 default_number(omit="absent")
 10: optional config.ConfigText default_text(omit="absent")
}(unknown_fields="grant",doc="One configuration key the app owns (ruling 2026-11-27 panel-declarations item 1). key is <manifest name>.<setting> with setting [a-z][a-z0-9_]{0,31}, at most 64 bytes, and never a config catalogue key or under a catalogue key's prefix. description is the Panel's label, 1..512 bytes. minimum and maximum bound integer, bytes and duration (milliseconds) values; both or neither, minimum at most maximum. choices lists 1..16 unique words for choice and is empty otherwise. lockable lets a trusted machine setting lock it. The default is default_boolean for boolean (absent is false), default_number for integer, bytes and duration, and default_text for text and choice, where it is one of choices; a number or text default is required for its kinds, a default member of another kind refuses, and a default outside its bounds or choices refuses. config serves it as a KeyDescriptor in the app's group with live apply, user as its lowest location and that default.")
enum PanelSectionKind {
 1: status
 2: commands
 3: settings
 4: folders
 5: pane
 6: agent
}(unknown="grant",reader="validate",doc="What one declared Panel section shows (rulings 2026-11-27 adopters-detached section 5 and panel-declarations, ruling 2026-11-28 adopters-declared-only 2.1). status: the named App Model context's entities as label and value rows. commands: buttons for the instance's commands the Panel can fill. settings: the app's own declared settings keys. folders: the app's box folders and the person's folder picker. pane: tier 2, PANEL-EXTENSION-MODULES. agent: the core's Assistant identity group, the state ReadAgentEnrollment answers and the link to the person's enrollment page; at most one per manifest. Registration refuses an unknown word; a Panel hides a section of a kind it cannot render, with one log line.")
enum PanelInputSource {
 1: entity
 2: folder
}(unknown="grant",reader="validate",doc="Where the Panel takes one command input's value (ruling 2026-11-28 adopters-declared-only 2.2). entity: one button per entity of the section's context whose kind is in the command's targets, at most 16; the value is the entity id. folder: one button that opens the Panel's native folder picker; the value is the picked path, and Cancel changes nothing. The value is data the person chose and grants nothing.")
struct PanelInput {
 1: required string command(length="3..128",pattern="no_control")
 2: required string member(length="1..64",pattern="no_control")
 3: required PanelInputSource source
}(unknown_fields="grant",doc="One input member a commands section fills for one command. command is a <kind>.<verb> the manifest's offers declare, of a class other than propose, at most once per section. member matches [a-z][a-z0-9_]{0,63}, and the command's live input_schema must hold it as a required string. entity requires the section's context. The call keeps its class, rights, Asks and by_person rules.")
struct PanelPane {
 1: required string bundle(length="1..256",pattern="no_control")
 2: required string sha256(length="64..64",pattern="no_control")
 3: required string api(length="1..32",pattern="no_control")
}(unknown_fields="grant",doc="A pane section's bundle: a clean relative path beside the manifest, its lowercase hex SHA-256 and the host API it declares (pane-host@1). Registration checks the spelling and opens no file. A Panel without pane support hides the section with one log line.")
typedef string PanelCommandName (length="3..128",pattern="no_control")
struct PanelSection {
 1: required string id(length="1..64",pattern="no_control")
 2: required string title(length="1..80",pattern="no_control")
 3: required PanelSectionKind kind
 4: optional string context(omit="zero",length="0..64",pattern="no_control")
 5: optional list<config.ConfigKey> keys(omit="zero",length="0..16")
 6: optional bool setup(omit="zero")
 7: optional PanelPane pane(omit="absent")
 8: optional list<PanelInput> inputs(omit="zero",length="0..4")
 9: optional list<PanelCommandName> commands(omit="zero",length="0..16")
 10: optional string description(omit="zero",length="1..200",pattern="no_control")
}(unknown_fields="grant",doc="One Panel section an app declares. id and context match [a-z][a-z0-9_]{0,63}; ids are unique in the manifest. title is untrusted app text shown escaped. status requires context; commands takes context optionally as the call's context, and inputs and commands optionally. commands lists offered <kind>.<verb> names, each once, none of class propose, in display order, and includes every inputs command; absent shows every fillable command. settings requires 1..16 keys, each declared in the manifest's settings. pane requires pane. agent takes none of context, keys, pane and inputs. A member its kind does not use refuses registration. setup also shows the section in Setup's card for the app. description is one plain sentence shown under the section's title, only on the declaring app's own page; it is untrusted app text, shown escaped. A declaration grants nothing; reads and calls keep their own rights.")
struct PanelDeclaration {
 1: required list<PanelSection> sections(length="0..16")
}(unknown_fields="grant",doc="The Panel sections an app's signed manifest declares, at most 16, rendered generically on the app's page.")
struct TestedVersions {
 1: required string lowest(length="1..64",pattern="no_control")
 2: required string highest(length="1..64",pattern="no_control")
}(unknown_fields="grant",doc="The host program releases an integration was tested on (ruling 2026-12-12 adapters-out-of-runtime 3.3). Each bound is a version of dotted decimal numbers, optionally followed by - and a suffix; versions compare number by number, a missing number is zero, and a suffixed version sorts before its bare number. Both bounds are inclusive and lowest is at most highest. Registration refuses another spelling.")
typedef string ProgramFileName(length="1..255")
typedef string OtherName(length="1..64",pattern="no_control")
struct AgentHost {
 1: required string program(length="1..256",pattern="no_control")
 2: required string signer(length="1..256",pattern="no_control")
 3: optional string uninstall_key(omit="zero",length="0..128",pattern="no_control")
 4: optional TestedVersions tested(omit="absent")
 5: optional string package_family(omit="zero",length="1..128",pattern="no_control")
 6: optional string bundle_id(omit="zero",length="1..255",pattern="no_control")
 7: optional list<ProgramFileName> programs(omit="zero",length="0..8")
 8: optional list<OtherName> other_names(omit="zero",length="0..8")
}(unknown_fields="grant",doc="An adopter's host pin. package_family names a Windows MSIX host by its package family name, found with the package matcher; program is then the executable's path inside the package and signer the package's signer. bundle_id names a macOS app bundle; program is then the executable's path inside the bundle and signer its publisher subject. A manifest sets at most one of the two; uninstall_key applies only to a host named by path (ruling 2026-12-13 agent-roster amendment 1). program is a clean relative path under the account's local application data. signer is the host's signer: authenticode-dn-sha256: followed by 64 lowercase hex digits, or its publisher subject as abstraction-identity writes it, publisher:<publisher>/<product>. On macOS that is publisher:<team>/<signing identifier>. A signer this system cannot check leaves the host absent and the rest of the manifest stands. uninstall_key names the vendor's per-user uninstall entry. programs are the file names of the host's other programs, each signed by signer, such as a command-line program beside a desktop app. A program with one of these names and a valid signature of signer joins this app at its place, as the host program does. A name is a file name, with no folder. tested is the range of host versions the integration was tested on; the integration publishes the version it reads as property host_version of entity host in its connection context. Outside tested, or with that version empty or absent, the integration's features that read host internals show off_untested and the runtime calls no wake. other_names are other names people use for this app when they ask to message it, such as a product's longer name. The names count only while OpenAbstractions honours this agent_host. A name only routes a message, and the person still allows each direction. A word reaches, in this order: an honoured app's own registration title or program names; then an honoured app's other names; then the registration title of any other app. Another app's title never takes a name an honoured app lists here. Reading the list grants nothing. Reading a declaration grants nothing.")
struct BoxWidening {
 1: required string kind(length="1..64",pattern="no_control")
 2: required string reason(length="1..512",pattern="no_control")
}(unknown_fields="grant",doc="An adopter box's ancestor-attributes or write-attributes widening and the reason for it. Reading a declaration grants nothing.")
struct ProgramDownload {
 1: required string url(length="9..2048",pattern="no_control")
 2: required string sha256(length="64..64",pattern="no_control")
 3: required i64 size(range="1..9223372036854775807")
 4: optional string member(omit="zero",length="1..256",pattern="no_control")
}(unknown_fields="grant",doc="Where OpenAbstractions fetches a declared program the person has not got yet. url is an https address. sha256 is the lowercase hex SHA-256 of the file at url and size its bytes. member is the program's clean relative path inside that file when the file is a zip or gzip tar archive; absent, the file is the program itself. The program's signer stays the authority: a placed program runs only when it carries the declared signer. Reading a declaration grants nothing.")
struct BoxDeclaration {
 1: required list<BoxWidening> widenings(length="0..8")
 2: optional AgentHost host(omit="absent")
 3: optional ProgramDownload host_download(omit="absent")
}(unknown_fields="grant",doc="An adopter's box declaration. Widening kinds are unique. A box the person chose receives no adopter widening. host is the program a box runs, read, held and verified as agent_host is; its signer may differ from agent_host's. A box without host has no program and answers unavailable with no_box_program (ruling 2026-12-04 A5-HOSTS). host_download is where the runtime fetches host when the person turns the box on and the program is absent or differs from the declared digest; it requires host.")
struct AgentWake {
 1: required bool limits_host_tools
 2: optional bool states_turn_start(omit="zero")
 3: optional bool stops_turn(omit="zero")
}(unknown_fields="grant",doc="An integration's wake declaration (ruling 2026-12-12 adapters-out-of-runtime 3.4). The runtime wakes a closed chat of the app by calling the app's wake activation verb with the chat's context and the message's pointer; the integration starts or queues the host turn, and the woken turn is reply-only on OA's tools. limits_host_tools declares that the woken turn also runs with the host's own tools limited to reading and replying until the person allows more. Wake is on, with the woken turn's host tools limited, when limits_host_tools is true and the image carries current OA release signer proof, and off otherwise. The person's application.message_full_tools rule for a sending agent turns wake on for that sender with the host's tools unlimited. The integration applies agent_host.tested to the installed host version and answers unsupported with reason untested when it cannot keep the limit. Only the runtime calls the wake verb. An app without wake has no wake: messages to its closed chats wait, and the send answers receiver_closed. states_turn_start declares that the helper reports the start of every turn of the app's chats through TurnWake and PersonTurn. It needs no release proof. The runtime then offers the app's chats the path that answers another app's action approval; a turn whose start the runtime does not hold answers nothing. Absent is false. stops_turn declares that the integration ends its chat's running turn through the program's own stop when the runtime writes an interrupt record for an urgent message. A declaration grants nothing.")
struct PanelManifest {
 1: required string name(length="1..64",pattern="no_control")
 2: optional list<SettingDeclaration> settings(omit="zero",length="0..16")
 3: optional PanelDeclaration panel(omit="absent")
 4: optional AgentHost agent_host(omit="absent")
 5: optional BoxDeclaration box(omit="absent",rust.name="box_declaration")
 6: optional AgentWake wake(omit="absent")
}(max_encoded="65536",unknown_fields="grant",doc="The Panel manifest: a second signed document beside the application manifest (ruling 2026-11-27 panel-declarations ruling 0), the RCDATA resource OA_PANEL_MANIFEST on Windows and Contents/Resources/OA_PANEL_MANIFEST.json on macOS, read from the same held verified image, and on Linux the file <program>.OA_PANEL_MANIFEST.json beside the program, held with it and counted for a signed program when its own <program>.OA_PANEL_MANIFEST.json.p7s carries the program's certificate. name equals the application manifest's name. settings declares the app's own configuration keys; panel declares its Panel sections. agent_host and box are adopter declarations from ruling 2026-11-28 items 2.3 and 2.4. wake declares that the runtime may wake the app's closed chats through its wake activation verb (ruling 2026-12-12 adapters-out-of-runtime 3.4); it requires an agent section. agent_host is the program the person runs, which enrollment registers; box.host is the program a box runs. ReadPanel omits these declarations without current held OA release signer proof. An agent_host declaration also requires an agent section. Keep covers both documents, and a change to either is a manifest change. An image without it declares none of these members. A member a runtime does not know is ignored with one log line and grants nothing.")
// Rename allowance, P4, 2026-11-04: 262144 +16 model needs +16 chooser
// entries (profile -> modality) +1 host deadline spelling =262177.
struct Manifest {
 1: required string version(length="1..32",pattern="no_control")
 2: required string name(length="1..64",pattern="no_control")
 3: required string title(length="1..256")
 4: required string description(length="0..4096")
 5: required appmodel.CommandDeclaration offers
 6: required HostRecipe host
 7: required bool script_host
 8: required list<RequestedPermission> requests(length="0..128")
 9: required NetworkRequirement network
 10: required Needs needs
 11: required string purpose(length="0..4096")
 12: required list<ActivationVerb> verbs(length="0..128")
 13: optional Choosers choosers(omit="absent")
}(document="true",max_encoded="262177",unknown_fields="refuse",doc="choosers absent preserves legacy chooser conventions; present empty declares no chooser. Present entries replace those conventions for the actual program. Both the actual embedded raw document and its generated canonical encoding are at most262177 bytes, semantically checked before persistence, start or effect. version is applications@3. Decode structure, check declaration version, ordered name/duplicate/class, first129th name:<name>, then actual owning signature/shared-host server. At most128 requests and128 verbs; independent member maxima are subordinate to the whole-document cap. Imported legacy version/digest values retain their existing semantic owner validators. Whole invalid lists refuse. The codec ceiling is262177 compact value bytes, excluding insignificant JSON whitespace outside strings independent of nesting. Readers count during pre-scan before member decoding without re-encoding; writers count while encoding and refuse encoded_size. Raw document and physical canonical-document limits remain separately enforced. Independent member caps remain in force. The runtime extracts this resource from the actual held signed executable; publisher text and script_host never grant authority.")

struct ApplicationFacet {
 1: required Name name
 2: required Manifest manifest
}(unknown_fields="refuse",doc="Application facet over the shared signed Manifest. Receiver independently extracts/proves the actual image's signature-covered manifest. Submitted bytes never supply publisher, approval, native identity or grants.")
// Rename allowance, P4, 2026-11-04: 262144 +64 application manifests *33
// bytes +2 (hosts -> servers) =264258; every content-field bound is unchanged.
struct RegistrationSpec {
 1: required string program(length="0..4096",pattern="no_control")
 2: required list<ProviderFacet> providers(length="0..64")
 3: required list<ServerFacet> servers(length="0..64")
 4: required list<RemoteFacet> remotes(length="0..64")
 5: required list<ApplicationFacet> applications(length="0..64")
}(max_encoded="264258",unknown_fields="refuse",doc="One input channel, at most64 total facets with unique names per kind, at most64 recipes across provider facets, and at least one facet. Native facets require program locator; HTTP-only facets have no program. Remote and native identity kinds cannot be mixed. Entire compact encoded spec and raw input are each at most264258 bytes; reject whole before persistence if either bound is exceeded. Compact count excludes insignificant JSON whitespace outside strings; the raw input bound retains formatting bytes. Imported closed Manifest records retain their owning shape and semantic validators. No source/state/publisher/check fields are input authority.")
struct Publisher {
 1: required string key(length="1..256",pattern="no_control")
 2: required string subject(length="0..1024")
 3: required string issuer(length="0..1024")
 4: required timestamp checked
}(unknown_fields="refuse",doc="Optional observed projection of Identity Code's existing PublisherKey/PublisherDN/IssuerDN evidence (P-06). Only independently verified native evidence creates it. Unsigned/unproven publisher is absent. This is not a second publisher matcher; Rights remains its owner. Changed signer refuses eligibility with publisher:changed.")
struct ApplicationReading {
 1: required Name name
 2: required string manifest_digest(length="1..135",pattern="no_control")
 3: required list<facade.ApplicationInstance> instances(length="0..128")
 4: required list<InstanceName> owned_instances(length="0..128")
}(unknown_fields="refuse",doc="Runtime-held presence/image reading for one application facet; original legacy instance record is unchanged. Actual final reply cap governs its imported legacy values. Presence is not process ownership or command authority.")
struct FacetReference {
 1: required FacetKind kind
 2: required Name name
}(unknown_fields="refuse",doc="The exact kind and registered name of one facet. Names are unique per kind, so both are required outside a kind-specific service. Data only, never authority; existing receiving kind/name validators and conditional revision govern lookup. No packed kind:name spelling.")
struct Registration {
 1: required string key(length="1..4096",pattern="no_control")
 2: required RegistrationSpec spec
 3: required Revision revision
 4: required string epoch(length="1..256",pattern="no_control")
 5: required Source source
 6: required string product_name(length="0..256")
 7: required State state
 8: required IdentityEvidence identity_evidence
 9: required Reason reason
 10: optional Publisher publisher(omit="absent")
 11: optional FacetReference shadowed_by(omit="absent")
 12: required list<ApplicationReading> applications(length="0..64")
 13: required list<ServiceState> described(length="0..64")
 14: required timestamp accepted
 15: required Verification verification
 16: required Reason verification_reason
 17: required timestamp verified
 18: optional list<ProducerCheck> checks(omit="zero",length="0..64")
}(max_encoded="1048576",unknown_fields="refuse",doc="One program record, store, revision and epoch shared by registry@3/applications@3. Native key is Identity's rights Subject.program key; remote is remote:<spki>; HTTP without program evidence is keyed by registered name and identity_evidence none. Source/state/identity_evidence/publisher are receiving-service observations, never request assertions. Missing requires Identity image-file check at probe. Each read/projection enforces caller scope before packing complete records within IPC-F1; no partial record or truncation. checks is the same-epoch receiving-authority projection of one Description.checks list, preserving kind/copy provenance. Absence means unobserved and grants nothing; readiness remains independent. Producer check times and receiver acceptance time remain distinct (CONV-T1).")
enum CleanupState {
 1: done
 2: pending
 3: failed
}(unknown="refuse",reader="act")
struct Cleanup {
 1: required string owner(length="1..128",pattern="no_control")
 2: required CleanupState state
 3: required Reason reason
}(unknown_fields="refuse",doc="Per-owner observed cleanup. An unimplemented step is pending/unsupported, never done. Each existing owner retains its authority, resource/data and audit semantics.")
struct RemovalReceipt {
 1: required string id(length="1..128",pattern="no_control")
 2: required FacetReference facet
 3: required Revision revision
 4: required list<Cleanup> cleanup(length="0..64")
 5: required timestamp accepted
}(unknown_fields="refuse",doc="Eligibility stops at removal commit. Receipt remains observable through Observe while cleanup progresses. Last-facet removal removes the program record. Disable is a separate lifecycle edit; no user process or independently accepted work is killed by a display receipt. Grace/Undo remains with D26.")
enum Outcome {
 1: applied
 2: page
 3: not_found
 4: conflict
 5: invalid
 6: forbidden
 7: unavailable
 8: unsupported
 9: gap
}(unknown="refuse",reader="act")
struct Change {
 1: required Outcome outcome
 2: required Revision revision
 3: required Reason reason
 4: optional RemovalReceipt removal(omit="absent")
 5: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="Applied is a committed conditional edit, not completed cleanup. Unsupported has the bounded D87 reason unsupported:not_implemented and no effect. Authority refusal carries original Rights RefusalDetail; no success/refusal metadata is guessed. Lost edit answer requires current revision/identity reconciliation, never blind replay against a new revision.")
struct Page {
 1: required Outcome outcome
 2: required Revision revision
 3: required string cursor(length="0..256",pattern="no_control")
 4: required list<Registration> registrations(length="0..64")
 5: required list<RemovalReceipt> removals(length="0..64")
 6: required Reason reason
 7: optional rights.RefusalDetail refusal(omit="absent")
}(max_encoded="1048576",unknown_fields="refuse",doc="Pack complete authorized entries/receipts into the actual generated IPC-F1 reply limit including its envelope, never truncate. The record-value ceiling alone does not prove the whole generated reply fits. One oversized visible record returns unavailable/bound:reply_bytes and empty lists. Cursor binds receiving subject, epoch and committed revision; expired/foreign cursor yields gap without hidden names. Unsupported carries D87 reason unsupported:not_implemented. Observe includes cleanup and typed endpoint@2 producer checks from the same observed epoch. Older descriptions leave checks absent/unobserved.")
struct ProviderOffers {
 1: required Name provider
 2: required list<ModelOffer> offers(length="0..256")
}(unknown_fields="refuse",doc="The complete model offers for one provider's current kept registration.")
struct OffersPage {
 1: required Outcome outcome
 2: required list<ProviderOffers> providers(length="0..64")
 3: required string next(length="0..256",pattern="no_control")
}(max_encoded="1048576",unknown_fields="refuse",doc="A page of complete provider offer lists. Only page carries providers and next. next is empty at the end and otherwise carries a continuation bound to the reading and caller. A foreign, expired or changed-reading cursor answers gap, and the reader starts again from an empty cursor. Every other outcome carries no providers and an empty next.")
service RegistryV3 {
 Page Registrations(1:string cursor(length="0..256",pattern="no_control"),2:i64 limit(range="1..64"))(remote="local",readonly="true",doc="Read the operator directory under provider.manage, with one revision and exact caller-bound continuation. Starts and repairs nothing.")
 Change Register(1:RegistrationSpec registration)(remote="local",idempotent="true",doc="Create only; an existing registration returns conflict with reason registration and its current revision, also for a retry with the same body. The caller then reads that registration, or changes it through Replace with that revision. No constant expected-revision argument is transmitted. Revalidate operator/native image/publisher/manifest and entire spec before one atomic epoch/revision commit. Source is derived from actual installation/operator/self context. A registration grants no ungoverned rights. Unsupported facets return unsupported before effects.")
 Change Replace(1:string expected_revision(length="1..256",pattern="no_control"),2:RegistrationSpec registration)(remote="local",idempotent="true",doc="Replace only at current nonempty revision. Existing owner rechecks program/install/publisher/authority and invalidates old-epoch readiness/checks together. Source precedence and disable/shadow rules remain enforced. Producer refreshes after its pin/config change through this same method.")
 Change Remove(1:string expected_revision(length="1..256",pattern="no_control"),2:FacetReference facet)(remote="local",idempotent="true",doc="Conditionally remove the exact typed facet under provider.manage. Stop eligibility at commit and return its cleanup receipt. Last facet removes the program record. Installation/product_record sources conflict with source:<word>; disable them through SetEnabled. Existing resource owners perform audited cleanup; unbuilt steps remain pending/unsupported. Facet data grants no authority.")
 Change SetEnabled(1:string expected_revision(length="1..256",pattern="no_control"),2:FacetReference facet,3:bool enabled)(remote="local",idempotent="true",doc="Directory-owned conditional lifecycle edit for the exact facet's program under provider.manage. False narrows access; true on pending_approval refuses forbidden with person_only RefusalDetail, because person Keep owns approval. Spec/Replace never carries lifecycle intent. Applications@3 adds no duplicate method. Eligibility requires enabled and verification verified or unverified; changed/missing refuse through identity RefusalDetail denied/ask available until current image evidence and any required fresh Keep agree.")
 Page Observe(1:string cursor(length="0..256",pattern="no_control"),2:i64 wait_ms(range="0..30000"))(remote="local",readonly="true",doc="Observe current registrations, producer checks and removal receipts under provider.manage. No presence lease is renewed. Empty cursor answers now; otherwise wait boundedly for a changed observation. Refusal discloses no rows.")
 Change DeclareOffers(1:Name provider,2:list<ModelOffer> offers(length="0..256"))(remote="local",idempotent="true",doc="Replace the whole offer list for the current registration. A provider whose package root is in a folder its person's programs can write states its offers here; a package root that only an administrator can change is read from its models.json, and a declared offer of the same model on the same engine wins over that file. The caller must hold that provider's registration, proved as for Replace. An empty list clears the offers. Removal of the registration removes its offers.")
 OffersPage ListOffers(1:string cursor(length="0..256",pattern="no_control"))(list="cursor",remote="local",readonly="true",doc="Read the current kept providers' model offers for the router. An empty cursor starts a reading. Return whole provider lists within the reply limit. A caller without the registry's authority is forbidden; one provider list over the reply limit is unavailable.")
}(wire_name="abstraction.facade/registry@3",doc="The program directory the runtime serves. New programs use registry@3. Published registry@1/@2 projections and closed records retain exact shape and behavior.")
