# Service clients

These checks build the real Go host and an application client, run both against
isolated local endpoints, and inspect observable service behavior. They do not
install a service or exercise an upstream application integration.

Run a check with `python logging/run.py --help` (or the corresponding capability
directory). Checks name the platform they measure and refuse unsupported ones.
The C++ consumer builds through installed CMake packages.
On Windows, `python wsl_run.py <runner> [args]` runs a check inside WSL from an
extracted copy of the current worktree with `OA_SOURCE_REVISION` set; see
`python wsl_run.py --help`.

In a public `abstractions` checkout, put the required `abstraction-*` repositories
beside it. The Go host uses those source checkouts through a temporary workspace,
and CMake resolves their sibling sources before testing a fresh install prefix.
In the private source tree the same checks use `openabstractions-flat/`.
Dependencies must already be cached; set `GOPROXY=https://proxy.golang.org,direct`
to allow Go to download missing dependencies. No repositories are fetched by a
check. Build outputs and temporary service state stay under `.build/`.

Maintainer manifests bind results to source and toolchain inputs in the private
tree. Recorded results describe their stated scenario; they do not establish
whole-provider conformance or installed-service crash recovery.

## Logging

The [logging quickstart](https://github.com/openabstractions/abstraction-logging#adopt-in-one-line)
has examples for Go, Python, JavaScript, Rust and C++. This command uses the
same logging entry points, builds the five clients, and checks their first
records in an isolated runtime:

```console
python logging_adoption/run.py --language go --language python --language javascript --language rust --language cpp
```

Run it from this directory. The C++ client needs a C++ toolchain. See
`python logging_adoption/run.py --help` for the runner's requirements.
The installed five-minute journey is a separate timed run from the public page.

## Short calls

`short_calls/run.py --run` runs the cases of
`abstraction-inference/testdata/short-calls.json` (answer, streamed answer,
picture, embed call, refusal, permission pending then allowed, cancelled
caller, request over 1 MiB) through the generated short calls of Go,
JavaScript, C++, Python and Rust against one Go stand-in that serves the
generated chat@4, image@2 and embed@1 dispatchers.

## Framed caller budgets

`ipc_budget/run.py` runs the common IPC-D1 vectors against a Unix listener.
It prints each binding's observed `timeout_ms` and its reply or timeout.
The Rust probe also resolves a service through `NativeConnector` and captures
the resolver and provider budgets over separate native sessions.
From the source root, build the existing C++ session fixture and the Rust
probe against the static IPC prefix, plus the shared library for Python.
These commands use only local source and a private build directory.

```sh
ipc=openabstractions-flat/abstraction-identity/cpp
dir="$PWD/.build/ipc-budget"
cmake -S "$ipc" -B "$dir/static" -DCMAKE_BUILD_TYPE=Release
cmake --build "$dir/static" --target abstraction_fileid abstraction_ipc ipc_session_client
cmake --install "$dir/static" --prefix "$dir/prefix"
cmake -S "$ipc" -B "$dir/shared" -DBUILD_SHARED_LIBS=ON -DABSTRACTION_IPC_BUILD_TESTS=OFF
cmake --build "$dir/shared" --target abstraction_ipc
OA_IPC_PREFIX="$dir/prefix" CARGO_TARGET_DIR="$dir/cargo" cargo build --offline --locked --manifest-path conformance/clients/ipc_budget/Cargo.toml
python3 -B conformance/clients/ipc_budget/run.py \
  --native-library "$dir/shared/libabstraction_ipc.so" \
  --cpp-client "$dir/static/ipc_session_client" \
  --rust-client "$dir/cargo/debug/ipc-caller-budget-probe"
```

The shared library uses `.dylib` on macOS. Run `SessionClient` separately
through MSVC CTest for the Windows named-pipe transport.
