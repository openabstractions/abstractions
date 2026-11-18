# abstraction-idl

Define records and service interfaces once; generate language APIs, clients,
codecs and API reference. The notation is a profile of Apache Thrift's IDL. See
[LANGUAGE.md](LANGUAGE.md) for supported constructs and [LINEAGE.md](LINEAGE.md)
for their origins.

Go, C++, Python, Rust and JavaScript generate typed request-response and one-way
clients with injected transports. Go and C++ also generate dispatchers. `gen --backends` prints what each
backend generates:

<!-- gen --backends: begin; regenerate with GOWORK=off go -C idl/gen run . --backends -->
| Backend | Records | Services | Clients | Dispatchers | `--no-ipc` | Includes and `--named-codecs` | `binary` |
|---|---|---|---|---|---|---|---|
| go | yes | yes | yes | yes | yes | yes | yes |
| python | yes | yes | yes | yes | yes | yes | yes |
| cpp | yes | yes | yes | yes | yes | yes | yes |
| javascript | yes | yes | yes | no | yes | yes | yes |
| rust | yes | yes | yes | no | yes | yes | yes |
| docs | documented | documented | no | no | documented | documented | documented |
| jsonschema | documented | no | no | no | documented | documented | documented |
| c | yes | no | no | no | no | yes | no |
<!-- gen --backends: end -->

`c` writes one C99 header, `c/<namespace path>/rec.h`, holding the records,
their JSON codec and the [DEF-A14](LANGUAGE.md) receiver; a target names it
explicitly and its services come from the other backends. Every name carries
the namespace with its dots as underscores (`abstraction_storage_loan_`,
macros upper-case). Definitions compile in the one translation unit that
defines `<PREFIX>IMPLEMENTATION` before the include. A decoded record is one
arena that `<prefix><record>_free` releases, and a call answers 0,
`<PREFIX>ENOMEM` or a word code numbered in the refusal block's order with the
receiver's words after it. The header refuses what it does not carry, naming
it: timestamps, `json`, `binary`, maps, preserved members, vocabulary
derivation, protocol envelopes, includes and `escape = "ascii"`.

Callable interfaces are profile-specific; a generated protocol does not supply an OS server
or provider. Shared transport owns framing, connections, deadlines, cancellation
and peer verification. A transport failure preserves uncertainty; generation
supplies no automatic retry or provider switching.

Standalone outputs use the target language's standard library. Configured Rust
service profiles can select `--shared-rust-transport`: they use the pure
`abstraction-frame` crate from identity's `rust-frame/` package. Native IPC is a
separate implementation of that trait. Records-only and direct-interface output
remain independent of that crate. Included definitions may introduce explicit
language package dependencies; keep their generated packages coordinated.

## Direct interfaces

Use `--no-ipc` for language interfaces and ordinary records/codecs without
transport clients, dispatchers or service message envelopes:

```sh
GOWORK=off go -C gen run . example.thrift output --no-ipc go cpp python rust javascript docs
```

Replace the example paths with your definition and output directory. Go, C++,
Python and Rust expose their direct interfaces; JavaScript emits overridable
asynchronous interface classes. Unsupported
schema features fail explicitly. Legacy `protocol` declarations do not become
service interfaces through this flag.

## Install

The generator is a standalone Go module. From a source checkout:

    git clone https://github.com/openabstractions/abstractions.git   # idl/ lives here
    cd abstractions/idl/gen
    GOWORK=off go run . --help
    GOWORK=off go run . <definition.thrift> <outdir> [language ...]

Languages: `go` `python` `cpp` `javascript` `rust`, and `docs`, which emits the
reference page rather than an encoder. Omit the list for all of them. There is
release availability is determined by the selected public revision and its module
metadata. These commands run a reviewed checkout. `GOWORK=off` isolates the
generator module from a surrounding development workspace; in PowerShell use
`$env:GOWORK="off"` before the Go command. Its tests need the same setting:
`GOWORK=off go test ./...` from `idl/gen`. Python-backed tests also need a real
interpreter in `PYTHON`; [test/production/README.md](test/production/README.md)
gives the Windows Store alias case and the optional Node and C++ toolchains.

Useful options include `--paths` for output locations, `-only=` for exact
surface selection, `--named-codecs` for composable record codecs, and
`--go-import=alias=package-path` for included Go definitions.
`--go-alias-package=import-path` emits compatibility exports forwarding to a
canonical generated Go package. `--paths` does not validate backend support.

## One example that runs

    GOWORK=off go -C gen run . ../testdata/job.thrift /tmp/out
    powershell -File test/run.ps1 -Scratch /tmp/idl
    powershell -File test/repeated/run.ps1 -Scratch /tmp/repeated

`test/run.ps1` generates from `testdata/job.thrift`, builds a driver in every
language present on the machine, and checks four things:

- the same two records **encode** to the same bytes in every language;
- each language **decodes its own output and re-encodes it identically**, which
  is where an opaque payload proves it survived the reader;
- every input in `test/corpus` produces the same verdict in every language, with
  the same refusal word at the same byte offset — including the inputs that
  break two rules at once, which is what holds the declared order of the words;
- changing one line of the definition — `escape = "minimal"` to
  `escape = "ascii"` — moves every backend together.

Transport interoperability is checked separately in the maintainer source.

`test/repeated/run.ps1` is the third, and it exists because `testdata/job.thrift` is
not a sample of one — it is the specimen. It runs the same comparison over
`test/repeated/repeated.thrift`, a definition carrying the two shapes the job
record does not have: a repeated record and a string map. See
[test/repeated/README.md](test/repeated/README.md).

A toolchain that is missing is reported `UNPROVEN`, never skipped.

## Taking only part of a definition

    GOWORK=off go -C gen run . ../testdata/job.thrift /tmp/out -only=Request,Response,Verdict,Store go

emits the envelope and nothing else — about half the Go the whole definition
produces. A surface is one declaration: a struct, an enum, a constant, the
vocabulary, the protocol. The encoding, the refusal words and the typedefs bind
everything and cannot be withheld. Every run reports what it carried.

The list is the artefact's whole contents rather than a set of roots, so a
selection that does not close is refused and the refusal names what to add. Two
edges are not obvious: the document needs its vocabulary, and an envelope struct
needs its protocol. `idl/LANGUAGE.md` says why.

Maintainers regenerate committed bindings from their definitions and compare
the bytes. The generator and tests here run independently of that workflow.

## The page

    GOWORK=off go -C gen run . ../testdata/job.thrift /tmp/idl-docs docs

writes `/tmp/idl-docs/schema.html`: every struct, field, id, type, omission rule, enum
member, constant, vocabulary term, refusal word, encoding setting and protocol
operation the definition declares, and nothing else. It is a whole page rather
than a fragment because a spliced file has two authors and drifts on the seam;
the hand-written prose it cannot express — what a lease *means*, which pattern
each name descends from, an example that runs — stays on `openabstractions.github.io/reference.html`,
which links to it.

Every rule tag the page cites (`[DEF-A8]`) must be declared in `LANGUAGE.md`,
`abstraction-job/CONTRACT.md`, `abstraction-job/SPEC.md` or `abstraction-download/CONTRACT.md`, found by walking up
from the definition. For contract-aware documentation checks, clone the named
layer repositories beside the `abstractions` checkout; the test definition and
record fixtures themselves are included in `idl/testdata/`. A citation to a rule that does not exist fails the build,
and so does a declared name the page leaves out.

## The refusal corpus

`test/corpus/<word>.<case>.json` is refused with `<word>`; `accept.<case>.json`
is accepted. The words are declared in the definition's `refusal` block, in the
order two of them are chosen between, and a backend that says a word the
definition does not declare — or cannot say one it does — fails the build.
Adding a case is adding a file: the drivers read the directory and the
expectation is the filename, so a sixth implementation is checked against the
same corpus without touching any of the first five.

## Language packages and client ownership

Generated bindings ship their language's package metadata: `go.mod`, CMake
targets, `pyproject.toml`, `Cargo.toml` or `package.json`. Package exports,
native-value conversion and language memory/lifetime marshalling remain binding
work. Repetitive accessors belong to generation.

New shared client behavior belongs in the definition, generator or existing
shared native owner, following the architecture (`../ARCHITECTURE.md`).
Extend that owner and receive its language bindings together for resolution,
validation, deadlines, cancellation and other recurring semantics. Services own
shared state and authority; native facilities retain their shared implementation.

Current clients still carry handwritten wrappers and resolver accessors in
several languages. The 27 October audit (`../research/client-architecture/2026-10-27/report.md`)
records this consolidation debt. Generated records and wire clients alone do
not establish a usable client or shared behavior. Generated and handwritten
files also coexist under `py/`; use the declared generation owner and actual
execution path to identify the boundary.

`scripts/check.sh`'s "generated" section checks Python package metadata and
matching Python accessors for capabilities resolved by the Go facade. Those
presence checks and generated-byte equality retain their scoped meaning;
handwritten semantic wrappers require their owning-boundary review.

## What may break

- **A generated reader refuses a terminal record written before
  `terminal@1` existed.** The definition now declares every name in
  `abstraction-job/CONTRACT.md`'s table (`terminal@1` over the state word, `recall@1` over
  `lease.recall`, `step@1` over `progress.step`, `ranges@1` over
  `checkpoint.verified`), and a derived list must equal its predicate, so a
  `complete` record that does not declare `terminal@1` — which is every
  terminal record a `go/v0.1.0` store wrote — is `content_mismatch` to a
  generated peer while the shipped layer reads it and re-derives on write.
  Eight of the twenty-nine records under `abstraction-download/testdata/records`, measured
  2026-09-09; before that day five were refused for the opposite reason. The envelope is unaffected.

  ~~The definition has no term for `step@1`, `terminal@1` or `recall@1`~~
  2026-09-09: a term's predicate is now a path, a member of an opaque value, or
  membership in listed words ([DEF-A8]), and all three are declared.

  ~~The definition and the shipped job layer disagree about which content names
  may be marked critical, and the disagreement is open.~~ 2026-09-08: closed.
  The definition marked `intent@1` and `delegation@1` never-critical where
  `abstraction-job/CONTRACT.md` says both are critical whenever present, and it was the
  definition that was inverted. `never_critical` left the profile with it.
- **Refusal offsets agree today and are not part of the contract.** The word is.
  Five independent implementations happen to report the same byte because they
  were generated from one algorithm; a sixth, written by hand from
  `LANGUAGE.md`, would not be wrong to differ.
- The profile supports the declared scalar/container/record types, including
  `binary` with canonical base64 encoding in all five backends. Invalid alphabet,
  padding and tail bits are refused. `double`, `set<T>` and `union` remain outside
  the profile. Included-type support varies by backend; consult LANGUAGE.md and
  the generator's explicit refusal rather than assuming every imported schema
  works in every language.
- `test/run.ps1` and `test/wire.ps1` are Windows-only. The generator is not.

Service declarations generate callable interfaces, injected-transport clients,
dispatchers and API reference from the same definition. The Go/C++/Python/Rust/JavaScript client
bindings support one-way and typed request-response methods with an explicit
stable `wire_name`; replies contain typed results or stable error codes. No socket
or storage implementation is generated.
See [the service language rule](LANGUAGE.md#def-s1-service-interfaces-and-protocol)
for framing, errors, opaque arguments and transport lifetime requirements.

### Staged Rust qualification

The IDL generator module runs its Rust corpus and compile tests on Windows,
Linux, and macOS with `rustc` and Cargo. The Windows leg also runs
`TestConfigCatalogueRustIdioms` through `cargo clippy` with warnings denied.
Staged preflight requires that Clippy component on Windows. The test reports
its Windows assignment on Linux and macOS.
