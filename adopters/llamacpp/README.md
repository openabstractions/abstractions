# OA's llama.cpp build

OA builds llama-server from llama.cpp release b13171 with one patch, and signs
it in the release build (architect rulings 2026-11-22, D: engines OA modifies
are built from source and signed with OA's certificate). ModelHost's chat
engine package (`llama.cpp-vulkan`) moves to this build, version
`b13171-oa.3`: commit `88405c1afe4557e6e90e078650d94d61a3a568aa`, tree
`961e89b72077a359535d7dea44f357d213753e17`. b13171 (2026-12-11) follows
b13122 (2026-12-09), the first release with Qwen4 (`qwen4exp`, ggml-org/llama.cpp#33626, b12969), the MTP
draft fixes (#33702, #33778) and the Vulkan `hc_post` fusion for Qwen4
again (#33710). Until the build runs, ModelHost's package manifest still
pins the b10825-oa.1 build (`build_native.py repin` moves it).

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
- `include/llama.h` and `src/llama-oa-loan.cpp`: `llama_oa_view_set` names a
  region the caller already holds, and the model path `oa-view:<id>` loads
  its weights from it. The chat engine on OA's engine SDK passes the
  `weights` part of the model `load` lent it this way; device parts reach
  only the `oa-loan:<N>` path.
- `src/llama-oa-receiver.c`: the definitions of the generated receiver and
  of its handle primitives (`oa_model_bytes.h`, idl/EXCEPTIONS.md class E2),
  compiled once as C.
- `src/llama-mmap.h` and `.cpp`: `llama_file` gains a read-only memory
  region in place of a file, and `llama_mmap` of such a file is the region
  itself. Reads past the region's end are refused.
- `src/llama-model-loader.cpp`: an `oa-loan:` model reads its metadata with
  `gguf_init_from_buffer` from the `weights` region and loads its tensors
  from it. A loaned model is one GGUF; a split model is refused.
- `src/llama-model-loader.cpp` and `src/llama-model.cpp`: a lent model is
  mapped already. Its CPU tensors point into the lent region whatever
  `--load-mode` says, with no copy (`CPU_Mapped`). A lent region has no
  path: the MoE expert reader skips it and reads those experts where they
  lie. On Linux and macOS the rows of a lazily read table in a lent region
  get the random-access hint, as a mapped file's do.
- `table-read-ahead.patch` (part of this patch, and the upstream PR text):
  `--lazy-read-rate B` reads a lazily read table whole once reading its rows
  one batch at a time has cost as long as one whole read at `B` bytes per
  second. Each batch's row read is logged at debug level with its time.
- `ggml/src/ggml-vulkan/ggml-vulkan.cpp` and `ggml-vulkan-types.h`: the device enables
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
- `src/llama-oa-loan.cpp`, `src/llama-context.cpp` and `ggml-backend.cpp`:
  a `promise` part of `weights` (storage STO-L10) is imported as a device
  part is, while the lender still fills it. The context's reserve then walks
  the prompt's graph and the graphs of 1 to 4 tokens on each backend that
  offers `ggml_backend_walk_graph`; Vulkan compiles their pipelines and
  submits nothing. The first graph that computes waits for the part's ready
  byte. End of file without the byte ends the engine with exit code 1.
- Upstream now carries two former OA changes. `gguf.cpp` checks each
  product of a tensor's dimensions before it is formed, so a wrapped zero no
  longer skips the element-count guard. A slot save appends the draft
  context's (MTP) state to the slot file itself and a restore reads it
  (`save_slot_draft`, `load_slot_draft`); the package profile's `slot_state`
  is `target+draft-inline`, and the prompt cache keeps one file per slot.
- `vendor/cpp-httplib/httplib.h` and `.cpp`: on Windows the accept loop
  blocks in `accept()` as it does on other systems. Upstream polls the
  listening socket with a 1 ms timeout. The 15.6 ms timer tick rounds it up
  to about 64 wake-ups a second while the server is idle. `stop()` closes
  the listening socket, and the blocked `accept()` returns `WSAEINTR`.
  `upstream-llamacpp-idle.md` under `research/release-0.9.0` is the
  upstream PR text. Upstream moved the loop into `accept_loop()`.
- `common/arg.cpp`, `common/common.h` and `tools/server/server-context.cpp`:
  `--prefill-share N` shares the engine between slots. While another slot is
  busy, a prompt reads at most N tokens in one step. After a step that read a
  prompt and also decoded a reply, the following steps decode only, until the
  replies have had as much time as that step. A prompt that cannot be split
  and a decision's question and options still read in one step. A long prompt in one chat then
  leaves the other chat about half the engine. Upstream fills each step with
  one prompt up to `--batch-size`, and a second chat's prompt or reply waits
  for it. 0, the default, keeps upstream's behaviour. ModelHost passes it
  from its engine profile when the package profile states `prefill_share`.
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

- the source archive GitHub serves for tag `b13171`
  (`llama.cpp-b13171.tar.gz`) by size and SHA-256. The patched tree `0c468d59722c6bbc1510828d9e43c004983c4d8d` was
  computed from the commit's tree and the patched files; the same method
  reproduces b10825's pinned tree;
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
  path, then CMake with Ninja and the pinned options and targets. It sets
  llama.cpp's build number and commit to the release and OA's package
  version, so `--version` reports `build 13171, commit b13171-oa.3` and
  never reads the Git repository around the work folder.
- `bundle` packs the 17 outputs and llama.cpp's licence text (`llama.cpp.txt`)
  into the build ZIP `llama-b13171-oa.3-build-win-vulkan-x64.zip` (sorted,
  stored, 1980 times) and writes its receipt. In the release build each PE is
  signed with OA's certificate before this phase.
- `repin` writes the build receipt into ModelHost's chat engine package
  (`go/reviewed/packages/llama.cpp-vulkan/oa-engine.json`): version, archive,
  files, and the installer bundle `llama-b13171-oa.3-win-vulkan-x64.zip` that
  `installer/modelhost_engine.py derive` makes from the build ZIP and the
  package's pinned Visual C++ runtime (`--runtime`, the toolchain's
  `VC\Redist\MSVC\14.51.36231\x64\Microsoft.VC145.CRT`). The weights part
  takes `device:vk_nt`, then `mapping`, then `promise`, then `path` (KIT-PK3), and the
  profile states `slot_state: target+draft-inline`. The release build runs it after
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
- The rendered prompt is tokenized part by part (`oa-engine/prompt_tokens.h`).
  Template text parses special tokens; message text, which the template
  marks as input, is plain text, so a message holding `<|im_start|>` cannot
  open a turn. After every engine build, `build` runs
  `llama-oa-engine-prompt-check` on the source's Qwen vocabulary
  (`models/ggml-vocab-qwen35.gguf`) and fails the build when message text
  yields a turn token.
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

### llama-chat-engine

`oa-engine/chat_engine.cpp` builds `llama-chat-engine`, the same model code on
OA's engine SDK (architect ruling 2026-12-12, engine interface, stage S2). It
serves `abstraction.provider/engine@1` and
`abstraction.inference/chat-engine@1` on the channel its launcher hands it in
`ABSTRACTION_ENGINE`. `load` takes the lent `weights` view and llama.cpp
reads it in place as `oa-view:<model>`. `generate` renders the messages with
the model's chat template, reuses the KV cache's prefix, and streams text
and reasoning; tool calls return in `Generated`. Adapters, grammar, media,
draft models and cache save and restore answer `unsupported`. It shares
`oa-engine/llama_chat.h` (UTF-8 boundaries, prefix reuse, sampler) with
`llama-oa-engine`, which keeps embed@1 and preload@1 until `embed-engine@1`
(S8).

[`package/chat-engine.json`](package/chat-engine.json) is its package,
`llama.cpp-oa-chat`, binding `oa-engine`. Pack it from the same build with
`pack.py PACKAGE --work WORK --backend vulkan --manifest
adopters/llamacpp/package/chat-engine.json`. `modelhostd serve-package`
starts it on the first chat@3 call, lends its weights (from model residency,
or from the `--part weights=PATH` file), and serves chat@3 on its
chat-engine@1. `TestModelhostServesChatOnAnOAEnginePackage`
(abstraction-provider-modelhost `go/service`) runs one turn through the
relay with `OA_LLAMA_CHAT_PACKAGE` naming the packed folder and
`OA_LLAMA_CHAT_MODEL` a GGUF.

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
- The publisher build of b13171 is reviewed in
  `research/security-reviews/llama.cpp-b13171-win-vulkan-x64.md`; the patch
  and OA build addendum follows the first build.
- The release producer under `release/` that fetched the publisher's ZIP
  takes the build ZIP from the build step instead.
