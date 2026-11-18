# OpenAbstractions engine template

A complete engine package to copy and make your own. Its stand-in engine
answers chat with the first line of its model file and speech with a sine
tone. Every app that uses OpenAbstractions reaches it through the chat and
speech services. OpenAbstractions for llama.cpp (`adopters/llamacpp`) has
the same layout with a real engine.

## Install

`pack.py installer` builds `OpenAbstractions-for-<Engine>-<version>.msi`.
It installs the package root into the installed OpenAbstractions. In Apps it
shows under the title `manifest/oa-engine.json` gives, with the models
`manifest/declaration.json` lists.

## The folder

| Part | What it holds |
|---|---|
| `cmd/engine-template-provider/main.go` | The provider program: the shared model server, started on your engine. |
| `manifest.go` | Builds `manifest/oa-engine.json` into the provider. |
| `manifest/` | `oa-engine.json` (the services, the build and its files, how the engine starts, the device it uses), `declaration.json` (the provider, its services and models), `models.json` (the models it offers to download; none here). |
| `engine/` | Your engine: `engine.cpp`, `build.bat` that builds `engine-template.exe` with MSVC, and `model/` with the model file inside the package and `make_model.py` for a model people download. |
| `pack.py`, `package/` | The pack tool every engine package uses: it builds the package root, seals a signed provider into it and builds the installer from `package/package.wxs` and `package/package_aside.wxi`. |
| `CONTRACT.md` | The rules this package adds to the provider kit contract. |

The template has no `words.go`: its engine takes the launch the manifest
spells and no words of its own. It has no `upstream/`, because every line is
ours, and no `former/`, because no earlier release installed it.

## Build

```
.\engine\build.bat "C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" ..\out <headers>
py -3.12 pack.py root ..\out ..\roots\engine-template
openabstractions engine check ..\roots\engine-template
py -3.12 pack.py installer ..\roots\engine-template ..\installer --version 1.0.0
```

`<headers>` is a folder holding the `abstraction-identity`,
`abstraction-inference`, `abstraction-job` and `abstraction-rights`
repositories. `pack.py root` writes the size and SHA-256 of each engine
file into `manifest/oa-engine.json`, builds the provider with that file
built in, and writes the root: the provider, the manifest,
`declaration.json`, `models.json`, the `windows-x64-cpu` engine folder and
`SHA256SUMS`.

## Test

```
go test ./...
py -3.12 -m unittest discover -s .
openabstractions engine check ..\roots\engine-template
```

`engine check` starts your provider on a runtime of its own and calls chat
and speech once each. It installs nothing, and your own OpenAbstractions
stays as it was. When a call fails, it shows your provider's last records.

## Make it your engine

1. Replace `ChatEngine` and `SpeechEngine` in `engine/engine.cpp` with your
   model calls.
2. In `manifest/oa-engine.json`, set `name`, `version`, `publisher`,
   `serves`, `uses` and the files of each build. `uses` lists the
   OpenAbstractions contracts your provider calls.
3. In `manifest/declaration.json`, name your provider, its services and its
   models, and rename `cmd/engine-template-provider` to match its program.
4. Run `pack.py root` and `engine check` again.

The guide, `docs/engines/write-an-engine-package.md`, covers each step.

## Limits

- The package carries one Windows x64 CPU build.
- The engine opens no port: OpenAbstractions hands it one inherited channel.
