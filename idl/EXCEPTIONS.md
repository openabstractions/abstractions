# Hand-written client code

Client code in every language is generator output from the capability's
Thrift (decisions/RULINGS-2026-11-23-lend-nas-logging.md, G1). This page
lists the exceptions G2 allows, each admitted by an architect ruling (G3):

- **E1, forced by a language runtime.** Code whose form the runtime dictates
  and the IDL cannot express.
- **E2, the shared language runtime.** The one per-language library that
  generated code calls for transport, framing, peer binding and OS handle
  primitives.
- **E3, a capability that runs inside the application.** Code that
  implements a capability whose contract places it in the calling
  application's process, with no service serving it. Its bindings in other
  languages are generated (decisions/RULINGS-2026-11-24-generated-only.md, 1).
- **F, a frozen contract's published name.** An exported name in the
  published surface of a frozen contract (CLAUDE.md), kept as an adapter
  over generated code until the module's next major version
  (decisions/RULING-2026-11-29-frozen-storage-helpers.md, 2–3).
- **T, a recipe the generator will emit.** Client code that composes generated calls
  only, in a shape a named generator item will produce. Its row names that item, and the
  file is deleted in the change that makes the generator emit it. It calls generated
  clients and codecs alone, holds no wire knowledge beyond the shared fixtures, and its
  tests are the shared conformance fixtures the generator's output must pass in turn
  (decisions/RULING-2026-12-22-requests-stream.md, 13).

A file outgrowing its line budget needs a new ruling. A class F file holds
adapters alone, and its row names each retained export. Its budget is the
file's line count plus 10%, rounded up to the next 10.

| Path | Language | Class | Contract | Admitted by | Budget |
|---|---|---|---|---|---|
| `openabstractions-flat/abstraction-inference/javascript/message-lists.js` | JavaScript | T | inference INF-V7; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 13 and 21 | 580 lines |
| `openabstractions-flat/abstraction-inference/javascript/embed-batches.js` | JavaScript | T | inference INF-V6; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 13 | 50 lines |
| `openabstractions-flat/abstraction-inference/go/client/chat3_large.go` | Go | T | inference INF-V7; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 13 | 520 lines |
| `openabstractions-flat/abstraction-inference/cpp/include/abstraction/inference/chat_store.hpp` | C++ | T | inference INF-V7; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 13 | 620 lines |
| `openabstractions-flat/abstraction-inference/go/chatlists/lists.go` | Go | T | inference INF-V7; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 18.2 | 620 lines |
| `openabstractions-flat/abstraction-inference/go/chatlists/read.go` | Go | T | inference INF-V7; until `backlog/SHORT-CALLS.md` | decisions/RULING-2026-12-22-requests-stream.md, 18.2 | 200 lines |
| `openabstractions-flat/abstraction-facade/go-core/crashoutput/crashoutput.go` | Go | E1 | logging LOG-S18 | decisions/RULINGS-2026-11-23-logging-adoption-crash.md, 2 | 50 lines |
| `openabstractions-flat/abstraction-provider-kit/go/modelbytes/oa_model_bytes.h` | C, C++ | E2 | provider kit KIT-MB1..MB7; storage STO-N4 | decisions/RULINGS-2026-11-23-lend-nas-logging.md, A4; decisions/RULINGS-2026-11-24-generated-only.md, 3 | 690 lines; the `fd:` URI half leaves in 0.9.1 |
| `openabstractions-flat/abstraction-provider-kit/go/modelbytes/oa_model_bytes.py` | Python | E2 | provider kit KIT-MB1..MB7; storage STO-N4 | decisions/RULINGS-2026-11-23-lend-nas-logging.md, A4; decisions/RULINGS-2026-11-24-generated-only.md, 3 | 450 lines; the `fd:` URI half leaves in 0.9.1 |
| `openabstractions-flat/abstraction-facade/go-core/jsonstream/jsonstream.go` | Go | E2 | ipc IPC-F1 | decisions/RULING-2026-12-22-requests-stream.md, 18.2 | 1090 lines |
| `openabstractions-flat/abstraction-facade/go-core/handles/handles.go` | Go | E2 | storage STO-N4; idl DEF-A14 | decisions/RULINGS-2026-11-23-lend-nas-logging.md, A4; decisions/RULINGS-2026-11-24-generated-only.md, 3 | 135 lines |
| `openabstractions-flat/abstraction-facade/go-core/handles/handles_windows.go` | Go | E2 | storage STO-N4; idl DEF-A14 | decisions/RULINGS-2026-11-23-lend-nas-logging.md, A4 | 160 lines |
| `openabstractions-flat/abstraction-facade/go-core/handles/handles_other.go` | Go | E2 | storage STO-N4; idl DEF-A14 | decisions/RULINGS-2026-11-23-lend-nas-logging.md, A4 | 110 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/fileid.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 80 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/bootstrap.hpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 90 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/client.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULING-2026-12-19-model-request-size.md, A1 | 250 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/client.hpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 260 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/frame.hpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULINGS-2026-11-24-generated-only-2.md, 2. q134, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-19-model-request-size.md, A1 | 410 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/process.hpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 70 lines |
| `openabstractions-flat/abstraction-identity/cpp/include/abstraction/ipc/receiver.hpp` | C++ | E2 | abstraction-ipc IPC-F1..F4, IPC-S1..S4, IPC-P3; listen/FRAMING.md | decisions/RULINGS-2026-11-24-backlog-batch.md, 47.15 and 47.16; decisions/RULING-2026-11-30-identity-receiver-e2.md; decisions/RULING-2026-12-19-model-request-size.md, A1 | 860 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/cancellation.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 90 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/channel.cpp` | C++ | E2 | abstraction-ipc IPC-S7..S10; listen/FRAMING.md | decisions/RULING-2026-12-12-ipc-transport.md, B1 and B3 | 520 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/client.cpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-12-ipc-transport.md, B3; decisions/RULING-2026-12-19-model-request-size.md, A1 | 860 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/client_core.h` | C++ | E2 | abstraction-ipc IPC-S7..S10; listen/FRAMING.md | decisions/RULING-2026-12-12-ipc-transport.md, B3 (the declarations client.cpp and channel.cpp share; accepted by the coordinator, 2026-12-12); decisions/RULING-2026-12-19-model-request-size.md, A1 | 100 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/fileid_private.cpp` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 520 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/fileid_private.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 20 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/local_stream.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 400 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/runtime_activation.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 310 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/runtime_selection.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 170 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/runtime_selection_darwin.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 290 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/runtime_selection_linux.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 200 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/server_guard.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 220 lines |
| `openabstractions-flat/abstraction-identity/cpp/src/session_test_hooks.h` | C++ | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 30 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/resolution.hpp` | C++ | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULINGS-2026-11-24-generated-only-2.md, 3 | 460 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/bootstrap.hpp` | C++ | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 40 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/activation.hpp` | C++ | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 70 lines |
| `openabstractions-flat/abstraction-identity/javascript/addon.cpp` | C++ (Node addon) | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134-rust-js, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-19-model-request-size.md, A1 | 550 lines |
| `openabstractions-flat/abstraction-identity/javascript/bun-worker.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134-rust-js, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-19-model-request-size.md, A1 | 200 lines |
| `openabstractions-flat/abstraction-identity/javascript/bun.d.ts` | TypeScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 40 lines |
| `openabstractions-flat/abstraction-identity/javascript/bun.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 260 lines |
| `openabstractions-flat/abstraction-identity/javascript/index.d.ts` | TypeScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULING-2026-12-19-model-request-size.md, A1 | 110 lines |
| `openabstractions-flat/abstraction-identity/javascript/index.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULING-2026-12-19-model-request-size.md, A1 | 210 lines |
| `openabstractions-flat/abstraction-identity/javascript/path.d.ts` | TypeScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 10 lines |
| `openabstractions-flat/abstraction-identity/javascript/path.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 80 lines |
| `openabstractions-flat/abstraction-identity/javascript/path_identity_windows.h` | C++ (Node addon) | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 390 lines |
| `openabstractions-flat/abstraction-identity/javascript/platform.d.ts` | TypeScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 20 lines |
| `openabstractions-flat/abstraction-identity/javascript/platform.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 50 lines |
| `openabstractions-flat/abstraction-identity/javascript/stream.d.ts` | TypeScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 10 lines |
| `openabstractions-flat/abstraction-identity/javascript/stream.js` | JavaScript | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 90 lines |
| `openabstractions-flat/abstraction-identity/javascript/windows_delay_load.cpp` | C++ (Node addon) | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 30 lines |
| `openabstractions-flat/abstraction-facade/javascript/index.js` | JavaScript | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 260 lines |
| `openabstractions-flat/abstraction-facade/javascript/index.d.ts` | TypeScript | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 150 lines |
| `openabstractions-flat/abstraction-identity/py/abstraction/ipc/__init__.py` | Python | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134-rust-js, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-19-model-request-size.md, A1 | 490 lines |
| `openabstractions-flat/abstraction-identity/py/abstraction/ipc/_native.py` | Python | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 100 lines |
| `openabstractions-flat/abstraction-identity/py/abstraction/ipc/runtime.py` | Python | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 140 lines |
| `openabstractions-flat/abstraction-identity/py/abstraction/ipc/stream.py` | Python | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 60 lines |
| `openabstractions-flat/abstraction-identity/py/abstraction/ipc/receiver.py` | Python | E2 | abstraction-ipc IPC-F1..F4, IPC-S1..S4, IPC-P3; listen/FRAMING.md | decisions/RULINGS-2026-11-24-backlog-batch.md, 44.13, 47.15 and 47.16; decisions/RULING-2026-11-30-identity-receiver-e2.md | 777 lines |
| `openabstractions-flat/abstraction-facade/py-native/abstraction_facade_native/__init__.py` | Python | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 30 lines |
| `openabstractions-flat/abstraction-identity/rust/src/lib.rs` | Rust | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134-rust-js, OA4999 (temporary, shrink after 0.9.0); decisions/RULING-2026-12-19-model-request-size.md, A1 | 1070 lines |
| `openabstractions-flat/abstraction-identity/rust-frame/src/lib.rs` | Rust | E2 | identity CONTRACT.md; listen/FRAMING.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULINGS-2026-11-24-generated-only-2.md, 2. q134-rust-js, OA4999 (temporary, shrink after 0.9.0) | 97 lines |
| `openabstractions-flat/abstraction-facade/rust/src/lib.rs` | Rust | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 630 lines |
| `openabstractions-flat/abstraction-facade/rust-native/src/lib.rs` | Rust | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1. q134-rust-js, OA4999 (temporary, shrink after 0.9.0) | 326 lines |
| `openabstractions-flat/abstraction-facade/go/client/client.go` | Go | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULING-2026-12-15-facade-logging-cycle.md, 2 | 140 lines |
| `openabstractions-flat/abstraction-facade/py/abstraction/facade/client.py` | Python | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 280 lines |
| `openabstractions-flat/abstraction-facade/go/runtimefollow/follower.go` | Go | E2 | facade CONTRACT.md FAC-L6; IPC-A5 | decisions/RULING-2026-12-15-idle-wake-signals.md, 2 | 170 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/status.hpp` | C++ | E2 | facade CONTRACT.md FAC-B1..B6; RESOLUTION.md | decisions/RULINGS-2026-11-24-generated-only.md, 1; decisions/RULINGS-2026-11-24-generated-only-2.md, 3 | 70 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/appmodel.h` | C, C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 240 lines |
| `openabstractions-flat/abstraction-facade/cpp/include/abstraction/facade/appmodel_mcp.h` | C, C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 70 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel.cpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 1080 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel_mcp.cpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 470 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel_session.cpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 110 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel_json.hpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 310 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel_lifetime.hpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 20 lines |
| `openabstractions-flat/abstraction-facade/cpp/src/appmodel_ready.hpp` | C++ | E3 | facade CONTRACT.md FAC-M1..M34 | decisions/RULINGS-2026-11-24-backlog-batch.md, 49.9 | 100 lines |
| `openabstractions-flat/abstraction-cas/cpp/include/abstraction/cas.h` | C++ | E3 | cas CONTRACT.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 100 lines |
| `openabstractions-flat/abstraction-cas/cpp/include/abstraction/cas_api.h` | C++ | E3 | cas CONTRACT.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 30 lines |
| `openabstractions-flat/abstraction-cas/cpp/src/cas.cpp` | C++ | E3 | cas CONTRACT.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 470 lines |
| `openabstractions-flat/abstraction-watch/cpp/include/abstraction/watch/watch.h` | C++ | E3 | watch CONTRACT.md | decisions/RULINGS-2026-11-24-generated-only.md, 1 | 220 lines |
| `openabstractions-flat/abstraction-facade/go/client/upload_input.go` | Go | E3 | storage CONTRACT.md STO-W13 | decisions/RULINGS-2026-11-24-generated-only-3.md, 5 | 240 lines |
| `openabstractions-flat/abstraction-storage/go/client/writer_compat.go` | Go | F | storage CONTRACT.md, `Writer.WriteBytes` and `Writer.WriteFile` | decisions/RULING-2026-11-29-frozen-storage-helpers.md, 1 and 4 | 50 lines |
