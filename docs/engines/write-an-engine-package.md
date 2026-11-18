# Write an engine package

An engine package brings your inference engine to every app on a computer
that runs OpenAbstractions. Apps reach your engine through OpenAbstractions'
services, and your engine opens no network port. The engine template in
[`adopters/engine-template`](../../adopters/engine-template) is a complete package to copy: a small C++ engine
that answers chat and speech from a model file, its provider program, and
the tool that packs and builds its installer. An engine can also serve
embeddings, pictures and video.

Three words appear throughout this guide:

- The **engine** is your program. It loads models and answers calls.
- The **provider** is a small Go program in your package. OpenAbstractions
  starts it when an app needs your engine, and it starts your engine and
  hands it its files and settings.
- The **runtime** is the OpenAbstractions service on the person's computer.
  It routes each app's call to the provider that serves the model the app
  names.

## Requirements

These are the versions this guide was run with on Windows 11 x64.

| Tool | Version | Used for |
| --- | --- | --- |
| Visual Studio 2026 with the C++ workload | MSVC 14.51 | building the C++ engine |
| Go | 1.26.5 | building the provider program and the example app |
| Python | 3.12.10 | `pack.py` |
| WiX Toolset | 5.0.2, with `WixToolset.UI.wixext` 5.0.2 | the installer |
| OpenAbstractions | 0.9.1 | `openabstractions engine check` |

Install WiX with `dotnet tool install --global wix --version 5.0.2`, then
`wix extension add --global WixToolset.UI.wixext/5.0.2`.

You also need the OpenAbstractions repositories side by side in one
folder. The engine includes the C++ headers of `abstraction-identity`,
`abstraction-inference`, `abstraction-job` and `abstraction-rights`, and
the provider builds against the Go modules of the others. This guide calls
that folder `<headers>`.

On Linux, `pack.py root --os linux` builds the package root.
OpenAbstractions 0.9.1 has no installer for other makers' packages there
yet.

## Copy the template

Copy `adopters/engine-template` from the `abstractions` repository and work
in the copy:

```
myengine\
  go.mod              the provider's Go module
  cmd\                the provider program
  manifest.go         builds manifest\oa-engine.json into the provider
  manifest\           oa-engine.json, declaration.json and models.json
  engine\             your engine: engine.cpp, build.bat and model\
  pack.py             packs, signs and builds the installer
  package\            the installer's WiX source
```

Until OpenAbstractions 0.9.1 publishes its Go modules, the template's
`go.mod` names v0.9.0 and the provider builds from the modules' source.
Put this `go.work` in the folder above your copy, with `<headers>` the
folder described above:

```
go 1.26.5

use (
	./myengine
	<headers>/abstraction-asks/go
	<headers>/abstraction-cas/go
	<headers>/abstraction-config/go
	<headers>/abstraction-credentials/go
	<headers>/abstraction-download/go
	<headers>/abstraction-download/reachwall
	<headers>/abstraction-facade/go
	<headers>/abstraction-facade/go-core
	<headers>/abstraction-identity
	<headers>/abstraction-inference/adapters/go
	<headers>/abstraction-inference/go
	<headers>/abstraction-job/go
	<headers>/abstraction-logging/go
	<headers>/abstraction-model/go
	<headers>/abstraction-model/identity
	<headers>/abstraction-provider-kit/go
	<headers>/abstraction-provider-modelbridge/go
	<headers>/abstraction-provider-modelhost/go
	<headers>/abstraction-resource/go
	<headers>/abstraction-resource/go/platform
	<headers>/abstraction-rights/go/abstraction/rights/refusal
	<headers>/abstraction-rights/go
	<headers>/abstraction-router/go
	<headers>/abstraction-storage/go
	<headers>/abstraction-storage-over-local-stores/go
	<headers>/abstraction-watch/go
)
```

[`adopters/llamacpp`](../../adopters/llamacpp) has the same layout around a real engine: OpenAbstractions
for llama.cpp, the default chat engine. Its `words.go` spells llama-server's
launch, and its `upstream/` holds the patches to llama.cpp on one exact
commit. Read the two folders side by side.

Build the engine and pack the package root beside your folder, so that
`adapter_check.py` measures your sources alone. Name the root folder after
your package, because the installer places it under that name:

```
.\engine\build.bat "C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" ..\out <headers>
py -3.12 pack.py root ..\out ..\roots\engine-template
```

`pack.py root` writes the size and SHA-256 of each engine file into
`manifest\oa-engine.json`, builds the provider with that file built
in, and writes the package root:

| File | Purpose |
| --- | --- |
| `engine-template-provider.exe` | The provider program. |
| `windows-x64-cpu\` | Your engine build, as `oa-engine.json` lists it. |
| `oa-engine.json` | The **manifest**: your engine's release, its services, builds, files, model parts and how it starts. |
| `declaration.json` | The provider: its program, its services and the models it serves. |
| `models.json` | The **offers**: the models your package offers to download. |
| `SHA256SUMS` | The SHA-256 of every other file. |

## Your model

Your engine reads its model from a file. A file can reach it in two ways.

**A small file inside the package.** List it in the build's `files` in
`oa-engine.json`, and your engine finds it beside its program. Such a file
may have any format. The template does this with
`engine\model\engine-template-words.txt`: without other words, the engine answers
with that file's first line.

**A file the person downloads or already has.** The manifest declares a
**part** for it: a role, the formats it reads, and how the file may reach
the engine. The template declares one:

```json
"parts": [{"role": "weights", "formats": ["safetensors"], "required": false, "loans": ["path"]}]
```

and passes the file's path with an argument group:

```json
"arguments": [["--endpoint", "{endpoint}"], ["--model", "{part:weights}"], ["--mood", "{option:mood}"]]
```

`{part:weights}` becomes the absolute path of the file. The provider opens
the file read-only, proves it against its SHA-256 beside the start, and
keeps it open until the engine ends; the engine does not wait for that
proof. An argument group whose part or setting is absent is left out.

A downloaded file must be in a model format OpenAbstractions reads: GGUF,
safetensors, ONNX, q4nx, or whisper.cpp's GGML. A file in another format is
never lent to an engine, and nobody can add it as a model. When an offer in
your `models.json` names such a file, the provider says so in its records
when it starts, and `engine check` shows those records. Put a text or JSON
setting in a safetensors file's header metadata, as the template does:

```
py -3.12 engine\model\make_model.py "Hello from a downloaded model." verse.safetensors
```

prints the file's size and SHA-256. Offer it in
`manifest\models.json`:

```json
{"offers": [{
  "model": "verse",
  "title": "Verse",
  "engine": "engine-template",
  "modalities": ["chat"],
  "license": "MIT",
  "files": [{"role": "weights", "name": "verse.safetensors",
             "artifact": {"digest": "sha256:<sha256>", "size": <size>},
             "sources": [{"scheme": "https", "locator": "https://<your server>/verse.safetensors"}],
             "path": "verse.safetensors"}],
  "options": [{"name": "mood", "values": ["plain", "loud"]}]
}]}
```

`engine` is the engine ID that `declaration.json` gives under `engines`.
Once the file is on the computer with that SHA-256, the runtime serves the
model `verse` on your provider. A person who has the file already adds it
with:

```
openabstractions models host --engine-id engine-template --as verse <store>/<file>
```

## Services your engine can serve

The template serves chat and speech. An engine can serve any of these
services. Name the service in `serves` in `oa-engine.json` and in the
provider's `services` in `declaration.json`, give each model the modality,
and hand the service's frames to its dispatcher. The C++ dispatchers are in
`abstraction-inference/cpp/abstraction/inference/api/rec.h`, the Go
dispatchers in the Go package
`github.com/openabstractions/abstraction-inference/go/abstraction/inference/api`.
`engine check` calls each of them once.

| What it does | Service | C++ dispatcher | Go dispatcher | Modality |
| --- | --- | --- | --- | --- |
| Chat | `abstraction.inference/chat@3` | `api::ChatV3Dispatcher` | `ChatV3Dispatcher` | `chat` |
| Embeddings | `abstraction.inference/embed@1` | `api::EmbedderDispatcher` | `EmbedderDispatcher` | `embed` |
| Speech from text | `abstraction.inference/speech@1` | `api::SpeechDispatcher` | `SpeechDispatcher` | `speech` |
| Pictures | `abstraction.inference/image@1` | `api::ImageDispatcher` | `ImageDispatcher` | `image` |
| Video | `abstraction.inference/video@1` | `api::VideoDispatcher` | `VideoDispatcher` | `video` |

An engine that serves embeddings answers each call with one vector per
input, each the standard base64 of its little-endian float32 values:

```cpp
#include <cstdint>
#include <string>
#include <vector>

#include <abstraction/inference/api/rec.h>

namespace api = abstraction::inference::api;

constexpr const char* kProgram = "my-engine";
constexpr std::int64_t kDimensions = 384;
std::vector<float> model_vector(const std::string& text);  // your model
std::string base64(const std::vector<float>& values);      // standard base64 of the float32 values

class Embedder : public api::Embedder {
public:
    api::Embeddings embed(const api::EmbedRequest& request) override {
        api::Embeddings reply;
        if (request.inputs.empty()) {
            reply.outcome = api::EmbedOutcome::Invalid;
            reply.reason = "inputs";
            return reply;
        }
        for (const std::string& text : request.inputs)
            reply.vectors.push_back(base64(model_vector(text)));  // your model
        reply.outcome = api::EmbedOutcome::Completed;
        reply.dimensions = kDimensions;
        reply.host = kProgram;
        reply.model = request.model;
        return reply;
    }
};
```

In `main`, hand embed frames to its dispatcher, and name it when the
endpoint describes itself:

<!-- cpp-setup
#include <atomic>
#include <string>
#include <string_view>
#include <abstraction/inference/api/rec.h>
#include <abstraction/ipc/receiver.hpp>
namespace api = abstraction::inference::api;
constexpr const char* kProgram = "my-engine";
constexpr const char* kVersion = "1.0.0";
class Embedder : public api::Embedder {
public:
    api::Embeddings embed(const api::EmbedRequest& request) override { return {}; }
};
abstraction::ipc::ReceiverHandlers handlers;
-->
```cpp
Embedder embedder;
api::EmbedderDispatcher embed_dispatcher(embedder);
handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
    const std::string service = api::detail::service_payload(frame).service;
    if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
        return api::describe_endpoint(frame, kProgram, kVersion, embed_dispatcher);
    return embed_dispatcher.exchange_frame(frame, &closed);
};
```

`oa-engine.json` then has `"serves": ["abstraction.inference/embed@1"]`,
and `declaration.json` names the same service and the model:

```json
"services": ["abstraction.inference/embed@1"],
"models": [{"modality": "embed", "model": "my-embedder"}]
```

A package without a downloaded model has `"parts": []`, and its
`arguments` keep only the `--endpoint` group.

## Streaming and stopping

Your engine answers a chat call in pieces. The template's `answer` waits
100 ms for each word, as a model waits for each token, and leaves the loop
as soon as `stop` is set:

<!-- quotes: adopters/engine-template/engine/engine.cpp -->
<!-- cpp-setup
#include <chrono>
#include <condition_variable>
#include <cstdint>
#include <memory>
#include <mutex>
#include <string>
#include <vector>
#include <abstraction/inference/api/rec.h>
namespace api = abstraction::inference::api;
constexpr std::chrono::milliseconds kStreamPace{100};
struct ChatRun {
    std::mutex mu;
    std::condition_variable changed;
    bool stop = false;
    void add(api::ChatEvent e) {}
};
std::vector<std::string> g_words;
std::shared_ptr<ChatRun> run;
std::int64_t output = 0;
-->
```cpp
for (const std::string& text : g_words) {
    {
        std::unique_lock<std::mutex> lock(run->mu);
        if (run->changed.wait_for(lock, kStreamPace, [&] { return run->stop; })) break;
    }
    api::ChatEvent e;
    e.kind = api::ChatEventKind::Part;
    api::ChatPart part;
    part.kind = api::ChatPartKind::Text;
    part.text = text;
    e.part = part;
    run->add(e);
    ++output;
}
```

An app that cancels, or stops reading, sets `stop`. The engine then ends
the call with the outcome `Cancelled`. Replace the word loop with your
model's token loop and keep the `stop` check.

## Call it from an app

This Go program asks the runtime for chat, streams the answer, and stops
after five pieces. Make a folder for it and run:

```
go mod init example.com/ask
go get github.com/openabstractions/abstraction-facade/go@v0.9.0
go get github.com/openabstractions/abstraction-inference/go@v0.9.0
```

Then write `main.go`:

```go
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/openabstractions/abstraction-facade/go/client"
	inference "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

func main() {
	ctx := context.Background()
	// Discover finds the runtime this computer runs and proves it is
	// OpenAbstractions before any call.
	chat, err := client.Discover().ResolveInferenceChatV4(ctx, client.Requirements{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "no chat service:", err)
		os.Exit(1)
	}
	admission, err := chat.WithContext(ctx).Start(inference.RequestV4{
		Target: inference.ChatTarget{Model: "engine-template"},
		Content: inference.ChatContentV4{Messages: []inference.ChatMessage{{Role: inference.RoleUser,
			Parts: []inference.ChatInputPart{{Kind: inference.PartKindText, Text: "Say hi."}}}}},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "the call failed:", err)
		os.Exit(1)
	}
	if admission.Outcome != inference.ChatStartOutcomeAccepted {
		fmt.Printf("%s %s\n", admission.Outcome, admission.Reason)
		return
	}
	pieces := 0
	for cursor := int64(0); ; {
		page, err := chat.WithContext(ctx).Observe(admission.Request, cursor, 64, 65536, 25000)
		if err != nil || page.Outcome != inference.PageOutcomePage {
			fmt.Fprintln(os.Stderr, "the call failed:", err, page.Outcome)
			os.Exit(1)
		}
		for _, event := range page.Events {
			switch {
			case event.Kind == inference.ChatEventKindPart && event.Part.Kind == inference.ChatPartKindText:
				fmt.Print(event.Part.Text)
				pieces++
			case event.Kind == inference.ChatEventKindEnd:
				fmt.Printf("\n%s %s\n", event.End.Outcome, event.End.Cause)
				return
			}
			if pieces == 5 {
				// Cancel stops the engine's answer.
				chat.WithContext(ctx).Cancel(admission.Request)
				fmt.Println("\nstopped after five pieces")
				return
			}
		}
		cursor = page.Next
	}
}
```

`go run .` prints the engine's words as they come. The first call from your
program starts with `not_permitted`, and OpenAbstractions asks the person
whether your program may use the engine. After they allow it, the next call
answers. The first call after a start can also end with `unavailable` and a
reason that starts with `activating:` while the engine loads; call again. The outcome
`no_host` with the reason `router:not-here` means no installed package
serves the model you named.

## Settings

A **setting** is a value your engine takes at start, such as the template's
`mood`. The offer names each setting with its values, and the provider
passes the first value as `{option:mood}`. In OpenAbstractions 0.9.1 a
person cannot change a package's setting yet. `engine check` tries another
value:

```
openabstractions engine check ..\roots\engine-template -- --option mood=loud
```

## A second model

Each model in `models.json` runs on an engine process of its own, with its
own file and settings. A call reaches the process of the model it names,
and both models can answer at the same time when memory allows.

## Memory

Each model takes the amount of memory its offer's `resources.base` gives, or
the manifest's `resources.base`, plus the size of its files. A model stays
loaded after its answer until another model or another app needs the memory.
OpenAbstractions then ends the model unused for longest, after its open
answers finish.

## Check it

```
openabstractions engine check ..\roots\engine-template
```

`engine check` starts your provider on a runtime of its own, in a scratch
folder, and calls each service your declaration names once. Your own
OpenAbstractions, its apps and its settings stay as they were. It prints one
line per case: PASS, FAIL or INCOMPLETE. Run it in Command Prompt or
PowerShell opened from the Start menu. A terminal inside a packaged app,
such as an app from the Microsoft Store, sees that app's own copy of your
folders, and the check stops there. A failed call shows the last lines
your engine wrote and your provider's last records. The template passes:

```
PASS  engine-template: abstraction.inference/chat@3: the runtime's chat@4 answered "Hello from the engine template.", served by engine-template
PASS  engine-template: abstraction.inference/chat@1: the runtime's chat@1 answered "Hello from the engine template.", served by engine-template
```

If your package serves the models your users already have, its declaration
names no model, and the check needs a model file to call. Give it one with
`--model`:

```
openabstractions engine check ..\roots\llamacpp --model ..\models\SmolLM2-135M-Instruct-Q2_K.gguf
```

The check hosts the file for your provider's first kind of model, here
chat. To host it for another kind, write `--model embed=..\models\your-model.gguf`.
The check links the file into its own scratch folder, and your provider
sees that one file. Keep the file on the same drive as your TEMP folder,
because a link cannot cross drives. Without `--model`, the check starts your provider, marks
each call INCOMPLETE with the model from `models.json` that it has no file
of, and ends with exit code 5. A path that names no file, or a file on
another drive, ends it with exit code 2.

A provider that serves chat@3 also answers apps that call chat@1.
OpenAbstractions adds `--runtime-program <path>` to the words your
declaration gives your provider, and the provider accepts it for you.

`scripts/adapter_check.py` from the OpenAbstractions repository measures the
folder's layout, names, comments, tests and patches against the checklist
every OpenAbstractions adapter follows. It needs Python 3 and nothing else:

```
python adapter_check.py path/to/your-engine
```

It prints each item that fails with its file and line, and the folder's
distance from a clean adapter.

## Make it your engine

The template's name stands in these places. Change each:

| File | Where |
| --- | --- |
| `engine\build.bat` | the output name `engine-template.exe` and the copied `engine-template-words.txt` |
| `engine\engine.cpp` | `kProgram` and the file name `engine-template-words.txt` |
| `engine\model\engine-template-words.txt` | the file name |
| `go.mod` | the module name |
| `manifest.go` | the package name `enginetemplate` |
| `cmd\engine-template-provider\` | the folder name, after your program |
| `cmd\engine-template-provider\main.go` | `Engine`, and the import of your module with its package name |
| `manifest\oa-engine.json` | `name`, `title` (`OpenAbstractions for <your engine>`), the program and the file paths |
| `manifest\declaration.json` | `program`, the provider `name`, `endpoint`, the `model` names and the engine `id` and `name` |
| `manifest\models.json` | each offer's `engine` |
| `pack.py root` and `pack.py installer` | the root folder name you pass |

Replace `ChatEngine` and `SpeechEngine` in `engine\engine.cpp` with your model
calls, and set `publisher`, `version` and `serves` in `oa-engine.json`. `pack.py root` writes `package_files` there: the SHA-256 of
`declaration.json` and `models.json`.

## Connect a separate program

Your engine may be a program you keep as it is, with its own way of being
called. Then the engine program of your package is a small bridge: it
serves the service on the channel OpenAbstractions hands it and starts your
program as its child. The child receives only its own pipes, never the
channel. [`examples/wrapped-engine`](../../examples/wrapped-engine) wraps
a console program that answers embed requests over standard input and
output, and its `bridge_test.go` starts the built bridge on an inherited
channel, as the provider does, and calls it without an installed
OpenAbstractions.

List both programs and the child's files in the build's `files`, so the
provider pins every one of them.

## Build the installer

```
py -3.12 pack.py installer ..\roots\engine-template ..\installer --version 1.0.0
```

This writes `..\installer\OpenAbstractions-for-Engine-Template-1.0.0.msi`. It
places the package root in the installed OpenAbstractions' tools folder,
under `engines\engine-template`, for everyone when OpenAbstractions is
installed for everyone and for the account otherwise. `pack.py` takes the
installer's update steps from the installed OpenAbstractions 0.9.1, so you
need no C++ compiler for this step. It prints the file it took. Options:

- `--upgrade-code GUID`: the code Windows uses to find earlier versions.
  Without it, `pack.py` makes one from the package name and prints it. Keep
  the name, or pass the printed code every time.
- `--min-core X.Y.Z`: the oldest OpenAbstractions that runs your package,
  0.9.1 by default.
- `--license FILE`: the licence the installer shows, RTF or plain text.
- `--about URL`: your support address, which Installed apps shows.
- `--actions FILE`: a `package_actions.dll` to use in place of the
  installed OpenAbstractions' copy.

## Sign it

The runtime starts your provider only when its folder or its signature
vouches for it:

- Installed for everyone, the package sits in a folder only an
  administrator can change, and an unsigned provider runs.
- Installed for one account, the folder is the person's own, and the
  provider needs a valid code signature from any publisher. Without one,
  apps that call your models get the reason `engine-package:by-path`, and
  the runtime's records name your package.
- On Linux, a signature counts when it is OpenAbstractions' own or from a
  developer certificate registered on that computer.

Your engine needs no signature: the manifest built into the provider pins
its SHA-256. Sign the provider and the MSI. Copy the provider out of the
root, sign the copy, and seal it in:

```
mkdir ..\signed
copy ..\roots\engine-template\engine-template-provider.exe ..\signed\
signtool sign /fd SHA256 /tr <timestamp server> /td SHA256 /f <certificate> ..\signed\engine-template-provider.exe
py -3.12 pack.py seal --signed ..\signed\engine-template-provider.exe ..\roots\engine-template
py -3.12 pack.py installer ..\roots\engine-template ..\installer --version 1.0.0
signtool sign /fd SHA256 /tr <timestamp server> /td SHA256 /f <certificate> ..\installer\OpenAbstractions-for-Engine-Template-1.0.0.msi
```

`seal` puts the signed provider into the root and writes `SHA256SUMS` again.
It refuses when any other file changed since `pack.py root`.

## Install it

The person runs the MSI. Windows asks for an administrator's approval when
OpenAbstractions is installed for everyone. An unsigned MSI shows Windows'
warning about an unknown publisher first. OpenAbstractions reads the new
package at once and lists your provider on the Panel's Services page.

A failed call answers with one short reason, such as `native:unreachable`.
Your provider's records hold the cause:

```
openabstractions logs --app engine-template
```

## Publish a new version

Raise `version` in `manifest\oa-engine.json`, run `pack.py root`
and `engine check` again, and build the installer with a higher
`--version` and the same upgrade code. Installing it replaces the earlier
version. The new version serves new calls once the old provider has
stopped. The person's choices, permissions and models stay. Removing the
package in Windows' Installed apps removes its folder and leaves the
person's model files where they are.
