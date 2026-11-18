# A program with its own way of being called

This example connects a separate program to OpenAbstractions without
changing it. `wordprint.exe` turns texts into vectors and talks over its
standard input and output in a line protocol of its own. The bridge is the
program the engine package starts: it serves `abstraction.inference/embed@1`
on the channel OpenAbstractions hands it, starts `wordprint.exe` as its
child, and asks it for every vector.

| File | What it holds |
| --- | --- |
| `program/wordprint.cpp` | The separate program. It knows nothing about OpenAbstractions. |
| `program/wordprint-en.wpm`, `program/make_model.py` | Its model file and the script that writes it. |
| `bridge/bridge.cpp` | The bridge: the embed service, and the child it starts and starts again when it ends. |
| `build.bat` | Builds both programs with MSVC. |
| `bridge_test.go` | Starts the built bridge as the provider does and calls it. |

The child receives its two pipes and standard error, never the channel.
When it ends, the call that was running answers `unavailable` with the
reason `engine:stopped`, and the next call starts it again.

## Build and test

`<headers>` is the folder with the `abstraction-identity`,
`abstraction-inference`, `abstraction-job` and `abstraction-rights`
repositories.

```
build.bat "C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" ..\wrapped-build <headers>
set WRAPPED_ENGINE_BUILD=<full path of ..\wrapped-build>
go test ./...
```

Without `WRAPPED_ENGINE_BUILD` the tests are skipped.

## Make it a package

Start from the engine template and put both programs in its build. In
`manifest\oa-engine.json`, `serves` names `abstraction.inference/embed@1`,
`program` is `wordprint-bridge.exe`, and `files` lists
`wordprint-bridge.exe`, `wordprint.exe` and `wordprint-en.wpm`. In
`manifest\declaration.json`, the provider's `services` name
`abstraction.inference/embed@1` and its model has the modality `embed`.
