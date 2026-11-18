namespace * abstraction.model.api
include "../abstraction-download/request.thrift"
include "../abstraction-storage/content.thrift"

// Shared model concepts; native binding supplements are explicit below.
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
struct Ref {
 1: required string registry
 2: required string repo
 3: required string revision
 4: required string quant
 5: required string file
 6: optional string credential(omit="zero")
}(document="true",unknown_fields="refuse",doc="Native model reference: hf uses repository, revision, optional quant or explicit file; ollama uses repository and tag revision. Empty revision means provider default. Custom registry schemes retain the opaque locator in repo. Parsing and provider validation remain native. credential, when present, names a credential registered with abstraction.credentials/holder@1 in the caller's account. The resolver applies it through abstraction.credentials/applier@1 with consumer abstraction.model/resolver@1 to its registry metadata requests, and every source of the resolved request carries the same name.")
// resolver_operations and registry_operations are published leftovers that
// name native Go methods: Registry is the native resolver's method returning
// its registry scheme, and no wire call is named Registry. They travel on no
// wire and nothing reads them.
const list<string> resolver_operations = ["Registry", "Resolve"]
const list<string> registry_operations = ["Add", "SetLocal", "Resolve"]
// Registry mutation and explicit local/store adapters remain native provider APIs.
enum LookupOutcome {
 1: resolved
 2: invalid
 3: unavailable
 4: unsupported_mapping
 5: forbidden
}(unknown="refuse")
struct LookupResult {
 1: required LookupOutcome outcome
 2: optional request.Request request (omit="absent")
}(unknown_fields="refuse",doc="Request is present exactly when outcome is resolved. Unavailable reports an unsuccessful lookup without declaring it transient or permanent; a model the registry does not have reads unavailable. Unsupported_mapping preserves the refusal to discard native source metadata, secret values, private locations or destination authority; a Ref credential the applier refuses also reads unsupported_mapping, and an applier that cannot answer reads unavailable. No job is submitted by lookup.")
service ModelResolver {
 LookupResult Resolve(1: Ref ref (rust.name = "reference"))(readonly="true",result_present="request",result_when="outcome",result_is="resolved")
}(wire_name="abstraction.model/resolver@1",doc="Same-account identity-bound model lookup through explicitly configured registry providers. A resolved request contains a nonempty verified-format digest and a complete HTTP(S) mapping, anonymous or naming the [Ref](https://openabstractions.github.io/reference.html#concept-model.ref)'s credential. Providers refuse mappings needing capabilities absent from the portable download request. Local adapters and registry configuration remain explicit provider-side APIs.")

// abstraction.model/manifest@1: a registry reference resolves to a storage
// manifest with a model descriptor (research/content-references/PROPOSAL.md 5.1).
enum ManifestOutcome {
 1: resolved
 2: not_found
 3: invalid
 4: unavailable
 5: unsupported_mapping
 6: forbidden
}(unknown="refuse",reader="act")
struct ManifestResult {
 1: required ManifestOutcome outcome
 2: optional content.Manifest manifest (omit="absent")
 3: required string resolved_revision
}(unknown_fields="refuse",doc="manifest present exactly for resolved. The manifest is content-addressed: a registry answers with digests, and an entry the registry cannot name by digest makes the lookup unsupported_mapping. resolved_revision is the registry's immutable revision the reference resolved to, and empty for every other outcome.")
service ModelManifest {
 ManifestResult Resolve(1: Ref ref (rust.name = "reference"))(readonly="true",result_present="manifest",result_when="outcome",result_is="resolved",doc="A registry reference resolves to one manifest of kind abstraction.model/descriptor@1 with entries by role and a descriptor with family, quant, format, architecture, size_label, finetune, base, source and role. Portable download requests per entry come from resolver@1. No bytes move. role marks a [component](https://openabstractions.github.io/reference.html#concept-model-identity.component) (MODEL-C3): weights for the servable artifact, or the closed vocabulary a storage inventory source's own classifier answers (projector, vae) for a part of one. A component's base then names the [family](https://openabstractions.github.io/reference.html#concept-model.family-identity) it belongs to when its own name derives one, in place of base's other meaning of the model a weights file was fine-tuned from.")
}(wire_name="abstraction.model/manifest@1",doc="Same-account identity-bound registry resolution to a storage manifest. The model service owns no bytes and walks no directories; stores and holders belong to the storage inventory.")

// abstraction.model/catalog@1: the release-curated model catalogue and its fit
// rule for this machine (research/first-run/DECISION.md §3 and §4; MODEL-K1,
// MODEL-K2, MODEL-K12). Prose says catalogue; identifiers say catalog
// (research/vocabulary/DECISION.md V-22).
enum CatalogUse {
 1: chat
 2: code
 3: vision
 4: embed
 5: image
 6: video
}(unknown="refuse",reader="act",doc="What a person or application wants a model for. Each use has its own ranked list and context length.")
enum Fit {
 1: fits
 2: slow
 3: no
}(unknown="grant",reader="display",doc="How an entry fits this machine by the fit rule: fits when its need is within the free pool, slow when it fits and its speed reference for this machine's class is under five tokens a second, no otherwise.")
enum Availability {
 1: download
 2: served
}(unknown="refuse",reader="act",doc="download: no runtime serves the entry and its file must be fetched. served: this runtime or a paired one already serves the entry's family for the use, with nothing to download; machine names which.")
enum FitOutcome {
 1: fitted
 2: invalid
 3: unavailable
 4: forbidden
}(unknown="refuse",reader="act")
// Catalogue representations (MODEL-K13): one
// catalogue file, named by its decoded digest, held in more than one form.
typedef string UnitEncoding(length="1..32",pattern="ascii_lower_token")
enum RepresentationKind {
 1: plain
 2: oa_archive(wire="oa-archive")
}(unknown="grant",reader="validate",doc="How a representation holds the entry's file. plain: the file itself, whose bytes digest is the entry's digest. oa-archive: an OA model archive (provider kit INF-MP6) holding the file as one entry. A reader passes over a representation whose kind it does not know.")
struct Representation {
 1: required RepresentationKind kind
 2: required string digest(length="1..135",pattern="ascii_lower_token")
 3: required i64 size
 4: optional string entry(omit="zero",length="0..256",pattern="no_control")
 5: optional list<UnitEncoding> encodings(omit="zero",length="0..8")
}(unknown_fields="grant",doc="One representation of a catalogue entry's file. digest (sha256:<hex>) and size are the representation's own bytes; a plain representation's digest is the entry's digest. For oa-archive, entry is the zip entry name inside the archive that holds the file, never a path, and encodings the unit encodings it uses beside stored. The entry's digest stays the decoded file's: fit, router aliases and rights see one model file.")
struct FitEntry {
 1: required string title(length="1..64")
 2: required string family(length="1..128")
 3: required Fit fit
 4: required Availability availability
 5: required string machine(length="0..128")
 6: required i64 download_bytes
 7: required i64 need_bytes
 8: required i64 context
 9: required string license(length="0..128")
 10: required Ref source
 11: required string digest(length="0..71")
 12: optional list<Representation> representations(omit="zero",length="0..4")
}(unknown_fields="grant",doc="One ranked catalogue entry for the asked use. title is the catalogue's display name. family is the model family a runtime's router names. need_bytes is size plus the KV cache at context plus the recorded startup residual plus 1 GiB (MODEL-K2's fit rule). The residual is a curated upper bound for the pinned engine and catalogue context/profile, excluding weights, the main/draft KV term and the separate 1 GiB margin; a missing private catalogue fact contributes zero and preserves the prior estimate. context is the use's context length in tokens (MODEL-K12). machine is empty for this machine and names the paired runtime that serves the entry otherwise; it is empty for download. download_bytes is 0 when served. license is an SPDX license expression. source and digest (sha256:<hex>) name the one file to fetch (MODEL-K4); a source is never a path. representations, when present, lists the forms the catalogue vouches for of that one file (MODEL-K13); absent, the file is plain.")
enum PoolEvidence {
 1: measured
 2: estimated
}(unknown="grant",reader="display",doc="How pool_bytes was found. measured: the instrument read card:0's own capacity and measures every holder's use of it. estimated: pool_bytes is the capacity rule's figure less live leases, and holders' use the instrument cannot see is not subtracted; it is an upper bound.")
struct FitResult {
 1: required FitOutcome outcome
 2: required string catalog_version(length="0..32")
 3: required i64 pool_bytes
 4: required list<FitEntry> entries(length="0..64")
 6: optional i64 pick (omit="absent")
 7: optional i64 smallest (omit="absent")
 8: optional PoolEvidence pool_evidence(omit="absent")
}(unknown_fields="grant",doc="fitted carries the catalogue version and every entry of the use in rank order, strongest first. pick is the index of the first entry in rank order that this machine serves or that fits here, and smallest the index of the entry this machine could run with the least need; an entry a paired runtime serves is neither. Each is absent when there is none. pool_bytes is what a new card:0 lease could take now without a yield: the lease book's free amount (RES-L2), net of measured use and the unoccupied part of every live lease. A card carved from memory, or one the instrument cannot read, takes the machine's memory pool. Every other outcome carries an empty version, a zero pool and no entries. invalid is a use the catalogue does not list; unavailable is a pool or offer read that could not answer; forbidden is a receiving boundary or policy refusal.")
struct RecipeFit {
 1: required string recipe(length="1..128",pattern="no_control")
 2: required string title(length="1..64")
 3: required Fit fit
 4: required Availability availability
 5: required i64 need_bytes(range="0..9223372036854775807")
 6: required i64 download_bytes(range="0..9223372036854775807")
 7: required bool complete
 8: optional i64 estimate_seconds(omit="absent",range="1..9223372036854775807")
}(unknown_fields="grant",doc="One ranked whole-task recipe for the asked use: a model set and engine that run the task together. recipe is the name a runtime's router offers for it, and title its display name. fit and availability follow MODEL-K2 with need_bytes the recipe's measured peak. complete is true when the storage inventory records every member file of the recipe in some store of this machine or its download archive; it names no file, store or path. download_bytes is 0 when complete and the members' total size otherwise. estimate_seconds is present only when the asked width, height and frames equal a preset the recipe's owner measured on its reviewed engine, and is that measured time; any other shape omits it.")
struct RecipeFitResult {
 1: required FitOutcome outcome
 2: required string catalog_version(length="0..32")
 3: required i64 pool_bytes
 4: required list<RecipeFit> recipes(length="0..64")
 5: optional i64 pick(omit="absent")
 6: optional PoolEvidence pool_evidence(omit="absent")
}(unknown_fields="grant",doc="fitted carries the catalogue version and every recipe the catalogue lists for the use, in catalogue rank order. pick is the index of the first recipe that is complete and fits, else the first that is complete and slow, else the first that fits; absent when there is none. Other outcomes carry an empty version, a zero pool and no recipes, as FitResult does.")

service ModelCatalog {
 FitResult Fit(1: CatalogUse use (rust.name = "model_use"))(remote="local",readonly="true",doc="Rank the catalogue's entries for use against this machine and the families runtimes already serve. Reads abstraction.resource/table@1 and abstraction.router/router@1 Offer, which include paired runtimes. Reads no weight file, sends no request to a registry, submits no job and changes nothing.")
 RecipeFitResult FitRecipes(1: CatalogUse use (rust.name = "model_use"),2: i64 width(range="0..16384"),3: i64 height(range="0..16384"),4: i64 frames(range="0..1000000"))(remote="local",readonly="true",doc="Rank the catalogue's whole-task recipes for use against this machine, as Fit ranks single-file entries. width, height and frames describe the task and select a measured preset; zero asks for no estimate. Reads abstraction.resource/table@1, abstraction.router/router@1 Offer and abstraction.storage/inventory@1 Find. Reads no weight file, submits no job and changes nothing.")
}(wire_name="abstraction.model/catalog@1",doc="The release-curated model catalogue, compiled into the runtime, and its fit rule. Same-account, and gated like router@1 Offer by abstraction.router/inventory.read on abstraction.router/inventory, since a served entry discloses what runtimes offer. Choosing an entry, downloading it and selecting it are separate public operations.")
