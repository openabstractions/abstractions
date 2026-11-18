namespace * abstraction.storage.loan
include "../abstraction-rights/rights.thrift"
// Model loans (storage CONTRACT.md "Model loans", STO-N1..N6; architect
// rulings 2026-11-23, A). Additive to the storage contract: content.thrift,
// storage.thrift and lend.thrift are unchanged.
// STO-N7 and STO-N8 (architect ruling 2026-11-24, 4a and 4b) add device parts
// and the borrower's resource lease.
encoding json { escape="minimal" indent="2" map_keys="utf8-bytes" numbers="integer-decimal" opaque="verbatim" terminator="newline" duplicate_keys="refuse" depth_limit="64" }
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

const list<string> loan_error_codes = ["caller_unavailable", "identity_required"]
// The largest encoded Loan an engine reads from its oa-loan handle (STO-N4).
const i32 max_loan_bytes = 65536

typedef string Role(length="1..128",pattern="ascii_lower_token")
typedef string Digest(length="71..71",pattern="ascii_lower_token")

// Delivery is how an engine receives one part (STO-D5): bytes as a
// content-reader@1 stream, a read-only mapping of a sealed object, an
// exportable device-memory handle, or a promise of bytes still arriving.
enum Delivery { 1: bytes 2: mapping 3: device 4: promise }(unknown="refuse",reader="act")
// Backing is the object a mapping part's handle names: a sealed
// pagefile-backed section (Windows), a sealed memfd (Linux), or a read-only
// file region. The generated receiver checks it against the handle.
enum Backing { 1: section 2: memfd 3: file }(unknown="refuse",reader="act")
// DeviceHandle is the type of a device part's handle.
enum DeviceHandle { 1: vk_nt 2: vk_fd 3: hip_ipc 4: cuda_vmm 5: d3d12_heap 6: dmabuf 7: metal_shared }(unknown="refuse",reader="act")
// Residence says where the lender holds the model's bytes.
enum Residence { 1: stored 2: memory 3: device }(unknown="grant",reader="display")

struct Part {
 1: required Role role
 2: required Digest digest
 3: required i64 length(range="1..9223372036854775807")
 4: required Delivery delivery
 5: optional Backing backing(omit="absent")
 6: optional DeviceHandle device(omit="absent")
 7: required i64 handle(local="handle",range="0..9223372036854775807")
 8: required i64 offset(range="0..9223372036854775807")
 9: required bool writable
}(unknown_fields="refuse",map="handle offset length backing",map_when="delivery=mapping",map_readonly="writable",map_key="role",device_span="role",doc="One entry of the lent model, by its manifest role (weights, projector, weights.config, template). digest is the part's sha256: digest the lender proved; length is its size in bytes. handle is a per-process operating-system handle in the borrowing engine: a HANDLE value on Windows, a file descriptor elsewhere, never meaningful on another process or machine. A mapping part carries backing and no device; its bytes are offset..offset+length of the object handle names, and writable is false. A device part carries device and no backing. The generated receiver checks every mapping part against its handle before an engine reads a byte (STO-N4).")

struct Loan {
 1: required string id(length="1..64",pattern="ascii_name")
 2: required Digest model
 3: required list<Part> parts(length="1..128")
 4: required i64 lease(local="handle",range="0..9223372036854775807")
 5: required Residence residence
 6: required bool proven
}(document="true",unknown_fields="refuse",receive="65536",doc="One loan of one model to one engine. id names the loan and is what Return takes. model is the storage manifest id the loan names; parts are its entries by role. lease is the engine's end of the lease (provider kit KIT-MB4): the engine closing it, by release or exit, ends the loan. residence says where the lender holds the bytes; proven is true when every lent byte matched its digest. The engine receives the encoded Loan through an inherited read handle named oa-loan:<N> (STO-N4).")

enum BorrowOutcome { 1: lent 2: unknown_model 3: no_acceptable_delivery 4: busy 5: not_permitted 6: invalid 7: unavailable 8: forbidden }(unknown="refuse",reader="act")
struct BorrowResult {
 1: required BorrowOutcome outcome
 2: optional Loan loan(omit="absent")
 3: required string detail(length="..512",pattern="no_control")
 4: optional rights.RefusalDetail refusal(omit="absent")
}(unknown_fields="refuse",doc="loan is present exactly for lent. Its handles are values in the borrowing process, duplicated there by the lender; the borrower passes them to the engine it launches through supervision's handle list. detail is display-grade text naming the refused case, never a path; it is empty for lent. refusal carries the Rights decision for the exact borrowing permission when one was refused.")

enum ReturnOutcome { 1: returned 2: unknown 3: not_permitted 4: invalid 5: unavailable 6: forbidden }(unknown="refuse",reader="act")
struct ReturnResult {
 1: required ReturnOutcome outcome
 2: required string detail(length="..512",pattern="no_control")
}(unknown_fields="refuse",doc="returned means the loan has left the ledger and its lease is closed on the lender's side. unknown is a loan no ledger row names, including one already returned or ended by the engine's exit. detail is display-grade and empty for returned.")

enum LoansOutcome { 1: page 2: not_permitted 3: invalid 4: unavailable 5: forbidden }(unknown="refuse",reader="act")
struct LoanPage {
 1: required LoansOutcome outcome
 2: required list<Loan> loans(length="..64")
 3: required string continuation(length="..256",pattern="ascii_name")
 4: required bool complete
}(unknown_fields="refuse",doc="One page of the caller's loans in force, oldest first, with their handles as they were lent. complete means the ledger is exhausted; otherwise continuation is nonempty. Refusals carry no loans, an empty continuation and complete false.")

service Borrowing {
 BorrowResult Borrow(1:Digest model,2:string launch(length="1..128",pattern="no_control"),3:list<Delivery> accepts(length="1..4"),4:list<DeviceHandle> devices(length="..7"),5:string resource_lease(length="..128",pattern="no_control"))(idempotent="false",doc="Lend the model named by its storage manifest id to an engine the caller is about to launch, named by launch in the caller's own words. accepts lists the deliveries the engine takes, in order of preference; devices lists the device handle types it imports, for a device delivery. The lender fills or reuses one holding of the model and answers a Loan whose parts each use the first accepted delivery the lender can make, or no_acceptable_delivery. Gated by abstraction.storage/borrow on resource model:<manifest id>, granted by default only to registered engine-provider programs. A model the lender's stores do not hold is unknown_model; busy is a holding being filled for another borrower past the caller's deadline.")
 ReturnResult Return(1:string loan(length="1..64",pattern="ascii_name"))(idempotent="true",doc="End a loan before its engine releases it: the lender closes its end of the lease and drops the ledger row. A loan also ends when the engine closes its lease end, by release or by exit. Only the borrowing program may return its loan.")
 LoanPage Loans(1:string continuation(length="..256",pattern="ascii_name"),2:i64 limit(range="1..64"))(readonly="true",doc="The caller's loans in force. limit is 1..64. Continuations are at most 256 bytes and name a retained page position; an unknown one is invalid.")
}(wire_name="abstraction.storage/loan@1",error_codes="loan_error_codes",doc="Model loans served by the residency provider (oa:residency). The provider listens on the shared identity-bound transport and admits programs of its own account that hold abstraction.storage/borrow; a call whose peer identity could not be obtained fails with caller_unavailable, insufficient program proof with identity_required. No application receives a handle.")
