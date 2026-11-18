# OpenAbstractions for llama.cpp

The default chat engine of OpenAbstractions. It runs llama.cpp's
`llama-server`, built from upstream release b13171 with the patches in
`upstream/`, and serves chat, embeddings and preload to every app on the PC.
The engine reads its model from memory OpenAbstractions lends it and holds
no model file.

## Install

Setup installs it with OpenAbstractions. On its own it is the engine package
`OpenAbstractions-for-llama.cpp-<version>.msi`. In Apps it shows as
"OpenAbstractions for llama.cpp" with the chat models it offers.

## The folder

| Part | What it holds |
|---|---|
| `cmd/llamacpp-provider/main.go` | The provider program: the shared model server with llama-server's words. |
| `words.go`, `engineargs.go`, `engineprofile.json` | How llama-server spells a launch, its option rules and its profiles by model family. |
| `manifest.go` | Builds `manifest/oa-engine.json` into the provider. |
| `manifest/` | `oa-engine.json` (the engine build and its pins), `declaration.json` (the provider), `models.json` (the models it offers). |
| `package/` | `pack.py` builds the package root, `package-alone.json` says what the package ships, `gguf_facts.py` fills the memory facts of `models.json`. |
| `upstream/` | `SOURCE.json` names the exact llama.cpp commit; the patches `0001-table-read-ahead.patch`, `0002-httplib-idle-accept.patch`, `0003-prefill-share.patch`, `0004-memory-region-file.patch`, `0005-model-loan.patch`, `0006-device-memory-import.patch` and `0007-pipeline-walk.patch` are our change to it, one purpose each. Its README says per patch what an upstream pull request needs and whether to offer it. |
| `build_native.py`, `posix_native.py`, `build_linux_cpu.sh`, `native-inputs.json`, `oa_model_bytes.h` | The native build of `llama-server` from the pinned source. They stay at the top while stable-diffusion.cpp's build reads `posix_native.py` and `oa_model_bytes.h` from here. |
| `CONTRACT.md` | The rules this package adds to the provider kit contract. |

Nothing from an earlier release needs translating: the package reads the
same engine folder, `llama.cpp-<release>`, that Setup and earlier versions
staged. There is no `former/` folder.

## Build

```
py -3.12 -I build_native.py materialize --archive llama.cpp-b13171.tar.gz --work WORK --git GIT
py -3.12 -I build_native.py build --work WORK --vcvars VCVARS64 --cmake CMAKE --vulkan-sdk SDK
py -3.12 -I build_native.py bundle --work WORK
py -3.12 -I build_native.py repin --work WORK --runtime VC_REDIST_CRT_FOLDER
py -3.12 package/pack.py --bundle WORK/llama-b13171-oa.3-win-vulkan-x64.zip ROOT
openabstractions engine check ROOT
```

`materialize` checks the archive against `upstream/SOURCE.json`, proves the
extracted tree is the commit's, applies the patches in order and proves the
patched tree. `build` runs CMake with the pinned options and fetches nothing.
`bundle` packs the outputs into the build ZIP. `repin` writes the build into
`manifest/oa-engine.json`. Linux and macOS use `build --platform linux-x64`
or `macos-arm64`; `build_linux_cpu.sh` builds the Linux CPU server in a
chroot of Ubuntu 22.04.

## Test

```
go test ./...
py -3.12 -m unittest discover -s .
py -3.12 -m unittest discover -s package
openabstractions engine check ROOT
```

`go test` checks the launch words, the declaration and that a provider built
for release refuses a package root with another manifest. The Python tests
check the build recipe and the pack step without a compiler.

## Limits

- One GGUF file per model; a split model is refused.
- A vision projector (`--mmproj`) is read from its file path.
- `--fit` counts weights already on the device as still to be loaded.
