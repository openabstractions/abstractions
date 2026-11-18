# Logging write/read quickstart

This example writes one structured event through the facade and prints the same
event after the runtime holds it. The runtime keeps every application's recent
records in memory, and the example reads its own there through `reader@2`
`ReadMemory`. A runtime without that method is read from retained history
instead. Each run uses a unique `event_id`, so earlier records cannot satisfy
the readback.

The source example uses an explicit isolated-development endpoint. That endpoint
is unverified transport. Local IPC still supplies the application's OS-backed
program and account identity to the runtime. Installed applications should use
`facade.Discover()` and registered installation trust.

## Windows PowerShell

Requirements: Go 1.26 or newer. This example's `go.mod` pins
`abstraction-facade/go` v0.7.0 and `abstraction-logging/go` v0.6.0.
The checkout's Go workspace selects its current source modules.
Run these commands at the checkout root. Build each executable once because the
history permission names the application's exact executable path.

```powershell
New-Item -ItemType Directory -Force .\out | Out-Null
go -C .\serve build -o ..\out\openabstractions.exe .

go -C .\examples\logging-quickstart build -o ..\..\out\logging-quickstart.exe .

$state = Join-Path (Resolve-Path .) '.build\logging-quickstart-state'
New-Item -ItemType Directory -Force $state | Out-Null
.\out\openabstractions.exe serve runtime --isolated logging-quickstart --state-dir $state
```

Keep the runtime running. It prints `ABSTRACTION_RUNTIME_ENDPOINT=...`. In a
second PowerShell window at the checkout root, copy the value after `=`:

A program reads its own records in the runtime's memory with no grant. The
`rights grant` call below is for a runtime that predates the memory read: it
lets the quickstart's own program read retained history, and without it that
read reports `history reading not permitted`.

```powershell
$env:ABSTRACTION_RUNTIME_ENDPOINT = '<printed endpoint>'
$runtimeProgram = (Resolve-Path .\out\openabstractions.exe).Path
$program = & .\out\logging-quickstart.exe --program

.\out\openabstractions.exe rights grant `
  --endpoint $env:ABSTRACTION_RUNTIME_ENDPOINT `
  --runtime-program "$runtimeProgram" `
  --program $program `
  --action abstraction.logging/history.read `
  --resource abstraction.logging/history `
  --why 'logging quickstart'

.\out\logging-quickstart.exe
```

The useful result is:

```text
rights grant: applied
wrote: worker started (quickstart-...)
read back: worker started (component=quickstart)
```

The isolated runtime keeps warnings and errors on disk as compressed segments in
`.build\logging-quickstart-state\logging\records.jsonl.history`. The example's
INFO record stays in memory.

The compiler-free development pack built by `scripts/panel_review.ps1
-Examples -PrepareOnly` includes this executable as `Logging.cmd`. That launcher
passes `--runtime-program` and the pack's explicit endpoint; the program checks
the runtime's executable and account before using its service clients. Its own
history-read grant remains separate from the download example's permission.

## POSIX shell

The same source path is supported on Linux. Current macOS program-proof limits
can prevent the exact history grant.

```sh
mkdir -p out .build/logging-quickstart-state
go -C ./serve build -o ../out/openabstractions .
go -C ./examples/logging-quickstart build -o ../../out/logging-quickstart .

./out/openabstractions serve runtime \
  --isolated logging-quickstart \
  --state-dir "$(pwd)/.build/logging-quickstart-state"
```

In a second shell, copy the printed endpoint:

```sh
export ABSTRACTION_RUNTIME_ENDPOINT='<printed endpoint>'
RUNTIME_PROGRAM="$(pwd)/out/openabstractions"
PROGRAM="$(./out/logging-quickstart --program)"

./out/openabstractions rights grant \
  --endpoint "$ABSTRACTION_RUNTIME_ENDPOINT" \
  --runtime-program "$RUNTIME_PROGRAM" \
  --program "$PROGRAM" \
  --action abstraction.logging/history.read \
  --resource abstraction.logging/history \
  --why 'logging quickstart'

./out/logging-quickstart
```

Log writes are open in the shipped runtime composition. A program's own records
in memory need no grant. Retained history is gated by the exact action
`abstraction.logging/history.read` on the exact resource
`abstraction.logging/history`. The example uses a five-second bound and waits
at the end of its memory ring, or of retained history, for the one-way write.
