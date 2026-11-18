# OA's llama.cpp build

OA builds llama-server from llama.cpp release b10825 with one patch, and signs
it in the release build (architect rulings 2026-11-22, D: engines OA modifies
are built from source and signed with OA's certificate). ModelHost's chat
engine package (`llama.cpp-vulkan`, version `b10825-oa.1`) is this build:
commit `9e0e220594af405a62835dc3a27495729fd8506b`, tree
`ffc0e3ec249e6c8311eb3ada8703fe824e0af103`.

## What the patch does

The engine takes its model as `oa-loan:<N>` (storage CONTRACT.md STO-N4,
provider kit KIT-MB7). `N` is a handle the engine inherits from modelhost.
It carries one encoded storage `Loan`. OA's generated C receiver of
`loan.thrift` reads the document, closes the handle, checks each part
against its handle and maps it read-only. The loader then reads the
`weights` part from that memory. The engine holds no model path and no
model file handle.

- `src/llama-oa-loan.cpp` and `.h`: `llama_oa_loan_named` and
  `llama_oa_loan_part`. A loan is received once per process and stays
  mapped until the process exits; the engine's exit ends its lease
  (KIT-MB4). A second use of the same `oa-loan:<N>`, such as `--fit`'s
  trial load, reads the received loan again. A refused loan is an error
  naming the receiver's refusal word.
- `src/llama-oa-receiver.c`: the definitions of the generated receiver and
  of its handle primitives (`oa_model_bytes.h`, idl/EXCEPTIONS.md class E2),
  compiled once as C.
- `src/llama-mmap.h` and `.cpp`: `llama_file` gains a read-only memory
  region in place of a file, and `llama_mmap` of such a file is the region
  itself. Reads past the region's end are refused.
- `src/llama-model-loader.cpp`: an `oa-loan:` model reads its metadata with
  `gguf_init_from_buffer` from the `weights` region and loads its tensors
  from it. A loaned model is one GGUF; a split model is refused.
- `ggml/src/ggml-vulkan/ggml-vulkan.cpp`: the device enables
  `VK_KHR_external_memory_win32` when it offers it, and the backend registry
  answers `ggml_backend_vk_buffer_import_win32`: a buffer over exportable
  device memory another process allocated, imported from its opaque NT
  handle (provider kit KIT-MB8). The buffer frees its import; the handle
  stays the loan's.
- `src/llama-model.cpp`, `src/llama-model-loader.cpp` and `.h`: when the
  loan carries `device` parts of `weights` (storage STO-N7), each part is
  imported as a buffer of the device's default buffer type, and every tensor
  that lies wholly inside a part, at an offset the buffer type's alignment
  admits and with its allocation size inside the part, points at its offset
  there. Those tensors are not uploaded. Every other tensor, and every tensor
  of a part that does not import, loads from the mapping. Weights are only
  read by shaders, so the imported buffers need no device address.
- `ggml/src/gguf.cpp`: a tensor with a zero dimension is checked before
  any product of its dimensions. Upstream skipped the element-count guard
  when that product wrapped to zero and accepted a 2^40 × 2^40 tensor of
  zero bytes (found by the loan fuzzing of the 2026-11-24 security review).
- `tools/server/server-context.cpp`: a slot save also writes the slot's
  draft context (the `draft-mtp` head's own KV) to `<file>.draft` with the
  same sequence-state format, and a restore loads it. A slot with a draft
  context whose `<file>.draft` is missing or unreadable fails the whole
  restore, and both sequences are cleared: a restore never leaves the
  target's prefix beside an empty draft sequence. A save without a draft
  context removes an older `<file>.draft`. Upstream b10825 saves only the
  target; this is offered upstream as a PR through the owner.
- `vendor/cpp-httplib/httplib.h` and `.cpp`: on Windows the accept loop
  blocks in `accept()` as it does on other systems. Upstream polls the
  listening socket with a 1 ms timeout. The 15.6 ms timer tick rounds it up
  to about 64 wake-ups a second while the server is idle. `stop()` closes
  the listening socket, and the blocked `accept()` returns `WSAEINTR`.
  `upstream-llamacpp-idle.md` under `research/release-0.9.0` is the
  upstream PR text.
- `src/CMakeLists.txt`: `LLAMA_OA_INCLUDE` names the folder holding the
  generated `abstraction/storage/loan/rec.h`, its canonical Rights record
  header and `oa_model_bytes.h`. An
  empty value builds no loan support; OA's build always sets it.

`--fit` still sizes the device's weights as if they were uploaded: its
trial load allocates nothing and imports nothing, so imported bytes are
counted as needed rather than as present (KIT-MB8 asks for present; open).

A vision projector (`--mmproj`) still reads a path in 0.9.0: modelhost
borrows no loan for a model with a projector and launches it on its files.

## Inputs

[`native-inputs.json`](native-inputs.json) pins:

- the source archive GitHub serves for tag `b10825`
  (`llama.cpp-b10825.tar.gz`, 37,332,575 bytes, SHA-256
  `f2b086348632c7a1d44c3a219f1d328f3a98173c16ae74bc7919fbd71524733e`),
  downloaded with the owner's yes of 2026-11-24 into
  `.forks/cache/llama-b10825-src/`;
- the upstream commit and its tree. Every one of the archive's 3,540 files
  equals the commit's blob, and the extracted tree with the archive's
  executable bits is the commit's tree;
- `oa-native.patch` by SHA-256 and the tree it yields;
- the two OA headers taken from this checkout: the generated receiver and
  the handle primitives;
- the build: the Vulkan SDK 1.4.357.0 the upstream release used, MSVC
  14.51, the CMake options, the targets and the 17 output files.

The build fetches nothing. OpenSSL, BoringSSL, the web UI and its prebuilt
download, LLVM OpenMP and LLGuidance are off. The upstream release built its
CPU backends with clang and LLVM OpenMP; OA's build uses MSVC for every
library and ggml's own thread pool. MSVC builds nine CPU variants (upstream:
sixteen with clang). Vulkan offload is the same backend at the same commit.

## Build

```
py -3.12 -I adopters/llamacpp/build_native.py materialize --archive ARCHIVE --work WORK --git GIT
py -3.12 -I adopters/llamacpp/build_native.py build --work WORK --vcvars VCVARS64 --cmake CMAKE --vulkan-sdk SDK
py -3.12 -I adopters/llamacpp/build_native.py bundle --work WORK
py -3.12 -I adopters/llamacpp/build_native.py repin --work WORK --runtime VC_REDIST_CRT_FOLDER
```

- `materialize` checks the archive's size and SHA-256, extracts it into a
  new folder (refusing links, devices, `.git`, absolute and escaping names),
  proves the tree is the commit's, applies the patch with `git apply`
  (system and global Git configuration off) and proves the patched tree. It
  copies the two OA headers into `WORK/oa-include` and writes
  `materialize-receipt.json`. It runs nothing from the source.
- `build` writes `WORK/build-native.bat`: `vcvars64.bat` by its absolute
  path, then CMake with Ninja and the pinned options and targets.
- `bundle` packs the 17 outputs and llama.cpp's licence text (`llama.cpp.txt`)
  into the build ZIP `llama-b10825-oa.1-build-win-vulkan-x64.zip` (sorted,
  stored, 1980 times) and writes its receipt. In the release build each PE is
  signed with OA's certificate before this phase.
- `repin` writes the build receipt into ModelHost's chat engine package
  (`go/host/packages/llama.cpp-vulkan/oa-engine.json`): version, archive,
  files, and the installer bundle `llama-b10825-oa-win-vulkan-x64.zip` that
  `installer/modelhost_engine.py derive` makes from the build ZIP and the
  package's pinned Visual C++ runtime (`--runtime`, the toolchain's
  `VC\Redist\MSVC\14.51.36231\x64\Microsoft.VC145.CRT`). The weights part
  takes `device:vk_nt`, then `mapping`, then `path` (KIT-PK3), and the
  profile states `slot_state: target+draft`. The release build runs it after
  signing and before it builds modelhostd, which embeds the manifest.

`py -3.12 -I adopters/llamacpp/test_build_native.py` checks the recipe
without a compiler. With `OA_LLAMACPP_ARCHIVE` set to the archive it also
runs `materialize`.

### Linux and macOS

Start with the same `materialize` step on each native build host. The POSIX
recipes build only `llama-server`, link the engine's own libraries into it,
and leave the system graphics libraries to the host. Give each build a
fresh work directory and use approved native tool and SDK paths.
The build rechecks the current patched source tree and the staged OA
headers against the recipe and checkout before CMake reads them.

```sh
python3 -I adopters/llamacpp/build_native.py build --platform linux-x64 \
  --work "$WORK" --cmake "$CMAKE" --cc "$CC" --cxx "$CXX" --ninja "$NINJA" \
  --vulkan-sdk "$VULKAN_SDK"
python3 -I adopters/llamacpp/build_native.py build --platform macos-arm64 \
  --work "$WORK" --cmake "$CMAKE" --cc "$CC" --cxx "$CXX" --ninja "$NINJA" \
  --macos-sdk "$MACOS_SDK" --macos-minimum "$MACOSX_DEPLOYMENT_TARGET"
```

For Linux use the Vulkan SDK's `1.4.357.0/x86_64` directory. The recipe
selects its Vulkan loader, shader compiler and SPIRV-Headers package explicitly.
For macOS take `MACOSX_DEPLOYMENT_TARGET` from the installer package's
declared minimum. The recipe embeds the Metal kernel sources in the server.
The compilers map `WORK` to `.` in compiled file names. Source paths in
assert and log messages carry no build host path.

The build checks the architecture of `WORK/build/bin/llama-server`. For
artifact qualification, retain the materialize receipt and the build tool
and SDK identities. Inspect Linux's ELF dynamic entries with `readelf -d`
for the expected system libraries and absence of build paths. Inspect the
arm64 Mach-O deployment target and linked libraries with `vtool -show-build`
and `otool -L`. Measure the exact executable shipped in the signed package
and record its size and SHA-256 in the engine manifest. The existing `bundle`
command creates the Windows ZIP. The POSIX engines require their own package
integration and an installed chat turn before release qualification.

## The OA IPC engine

`llama-oa-engine` is OA's llama.cpp engine program (engine adoption design
3.2 and 3.9, stage E2). It serves `abstraction.inference/chat@3`, `embed@1`
and `preload@1` over OA's frame protocol on its inherited endpoint, through
the generated dispatchers and `abstraction/ipc/receiver.hpp`, and opens no
port. Its source is [`oa-engine/`](oa-engine): `engine.cpp` and a
`CMakeLists.txt` that adds the patched tree as a subdirectory unchanged, with
llama.cpp's common library on and its tools off. `materialize` and `build`
stage both files and the nine OA headers they include into `WORK/oa-engine`
(`native-inputs.json`, `oa_engine`).

```
llama-oa-engine.exe --endpoint oa-endpoint:<N> --model oa-loan:<N>|PATH
                    [--ctx-size 8192] [--n-gpu-layers -1] [--threads N]
                    [--batch-size 2048] [--ubatch-size 512] [--embed-size 4096] [--verbose]
```

- Endpoint `Describe` answers from the first connection; the three contracts
  read ready once the model has loaded. A model that does not load ends the
  process with exit code 4.
- chat@3: a per-process history epoch; Start admits a request of the current
  epoch and queues it (16 waiting at most, then `exhausted`, `engine:busy`).
  One worker generates in admission order with the model's chat template,
  `max_output`, `temperature` and `stop`, and reuses the prefix the previous
  request left in the KV cache (`usage.cache_read`). Observe waits for new
  events within `wait_ms`; Cancel and ten unobserved seconds end the work as
  cancelled. Tools, JSON Schema, images and selection policies are refused
  `unsupported`.
- preload@1 waits for the load within the caller's deadline and evaluates the
  messages as the next request's prefix. It answers `busy` with
  `engine:used` once a chat request has been admitted or arrives during the
  evaluation, and `preload:running` beside another preload.
- embed@1 runs on its own context with the model's pooling, or the mean of
  the token embeddings for a model without one, and answers L2-normalized
  vectors. The context is sized to the longest input seen, in steps of 512
  tokens up to `--embed-size`: it reserves its graph, logits included, for a
  whole batch.
- Standard output is joined to standard error, the engine's only log.

Build and pack (Windows x64):

```
py -3.12 -I adopters/llamacpp/build_native.py build --product engine --backend vulkan --work WORK --vcvars VCVARS64 --cmake CMAKE --vulkan-sdk SDK
py -3.12 -I adopters/llamacpp/build_native.py build --product engine --backend hip --work WORK --vcvars VCVARS64 --cmake CMAKE --hip-sdk HIP_SDK
py -3.12 -I adopters/llamacpp/package/pack.py PACKAGE --work WORK --backend vulkan [--vc-redist CRT_FOLDER]
```

The engine builds into `WORK/engine-<backend>`. The HIP build follows
upstream's Windows ROCm release: the MSVC build of the engine and its CPU
backends, then a second configure of the same tree with the HIP SDK's clang
that builds only `ggml-hip.dll` for gfx1151, which ggml loads beside the
program. It copies the ROCm runtime app-local from the SDK's `bin` folder:
the libraries `native-inputs.json` lists and, from the rocBLAS and hipBLASLt
kernel folders, only the gfx1151 files. The engine starts with no `PATH`, and
the display driver's own `amdhip64_7.dll` in System32 would win otherwise.

[`package/oa-engine.json`](package/oa-engine.json) is the package manifest:
`llama.cpp-oa`, binding `oa-ipc` with kit `llamacpp`, arguments
`--endpoint {endpoint}` and `--model {part:weights}`, and one required
`weights` part in `gguf`, lent as `device:vk_nt` or `mapping`. `pack.py`
keeps the one build of the backend, copies exactly its files into
`PACKAGE/windows-x64-<backend>` and pins each by size and SHA-256.

`TestLlamaCppEngineServesPreloadChatAndEmbed`
(`abstraction-provider-kit/go/examples/enginereceiver`) starts the packed
program as its launcher would, with `OA_LLAMACPP_ENGINE_PACKAGE` naming the
package and `OA_LLAMACPP_ENGINE_MODEL` a GGUF model passed as the weights
path, and runs preload@1, `Describe`, one chat@3 turn and one embed@1 call.

Open: the HIP SDK release and its exact runtime file list (the kernel file
count must fit a build's 128 files), signing of every PE, and `{context}`
and `{threads}` arguments once modelhost fills them.

## Acceptance

`TestLiveLoanChat` (abstraction-provider-modelhost `go/host`,
`OA_LIVE_LOAN=1`) runs the production path: residencyd lends a Hugging Face
cache model from an isolated home, modelhost borrows it and installs this
build through `InstallBundledEngine`, and the engine answers a chat. The
engine's command line, its environment, its handle table and its mapped
views name no model file; it holds the lent section with
`SECTION_MAP_READ | SECTION_QUERY` only. A second engine borrows the same
holding, filled once.

## Release wiring

Done on branch m3-loan-package (2026-12-04), from an unsigned build:

1. The chat package manifest pins OA's build: 18 files, the build ZIP as its
   archive (no URL), the derived installer bundle, loans for the weights.
   `modelhostd engine pin --json` reads it unchanged.
2. `installer/modelhost_engine.py` derives the installer bundle from the
   build ZIP (`fetch` only checks a present copy) under the same
   `BUNDLE_NAME` and `RECEIPT_NAME`.
3. `installer/third-party.tsv` names the source archive, the build ZIP, the
   bundle and each file by the upstream commit.

Open:

- The release build runs `materialize`, `build`, the shared signer over the
  17 PEs, `bundle`, then `repin`, and only then builds modelhostd. The pins
  in the tree are the unsigned build's until that run.
- The b10825 security review gets an addendum for the patch and the build
  (`research/security-reviews/llama.cpp-b10825-win-vulkan-x64.md`); the
  package still names the publisher build's review.
- The release producer under `release/` that fetched the publisher's ZIP
  takes the build ZIP from the build step instead.
