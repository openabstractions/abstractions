# Removed entry points

This migration log records retired entry points, their replacements and
the reasons for each change. Current applications resolve capabilities through
the facade and shared runtime. See the
[capability catalogue](https://openabstractions.org/catalogue.html) for current
interfaces and repositories.

Entries describe completed removals. Historical development commit identifiers
are retained for maintainers tracing the migration.

## Entries

### 26. 2026-12-22, the asks line protocol

- **Was:** `openabstractions serve asks`, the `asks` and `asksd` commands, and
  the Go `asks.Client`, `asks.Serve`, `asks.Start`, `asks.Service`,
  `asks.DefaultEndpoint` and `asks.DefaultStateDir`.
- **Went because:** it kept a second question book beside the runtime's with an
  admin secret in a file, and no installed program used it.
- **Replaced by:** the runtime's asks services (`permission@1`, `operator@1`)
  and `openabstractions questions`. The runtime deletes the old `admin.secret`
  files at its first start after the update.
- **In history:** 0.9.1 misfits ruling, L4.

### 25. 2026-12-22, the rights line protocol

- **Was:** `openabstractions serve rights`, the `rights` and `keepawake`
  commands of the rights module, its awake holder, and the Go `rights.Client`,
  `rights.Lease`, `rights.Serve`, `rights.ServeWithWake`, `rights.Start`,
  `rights.StartWithWake`, `rights.Service`, `rights.Registration`,
  `rights.Asker`, `rights.Question`, `rights.Decision`, `rights.WakeKeeper`,
  `rights.WakeFactory`, `rights.AwakeLeases`, `rights.DefaultEndpoint` and
  `rights.DefaultStateDir`.
- **Went because:** it kept a second policy beside the runtime's with an admin
  secret in a file, and no installed program used it.
- **Replaced by:** the runtime's rights service through
  `abstraction-rights/go/client`, the Panel and `permission@1`; awake through
  resource `lease@1` (`abstraction-resource/go/wake` and resource's
  `keepawake`).
- **In history:** 0.9.1 misfits ruling, L4.

### 24. 2026-12-22, the router line protocol

- **Was:** `openabstractions serve router`, the `router` and `routerd`
  commands, and the Go `router.Client`, `router.Serve`, `router.Start`,
  `router.Service`, `router.DefaultEndpoint` and `router.Window`.
- **Went because:** it started a second router beside the runtime's, and no
  installed program used it.
- **Replaced by:** the runtime's router service and
  `openabstractions serve router-v1`.
- **In history:** 0.9.1 misfits ruling, L4.

### 23. 2026-12-22, the `modelget` command

- **Was:** `abstraction-model/go/cmd/modelget`, a developer command that
  resolved, downloaded and resumed models in its own process through the
  legacy file job store.
- **Went because:** no OpenAbstractions installer shipped it, and the runtime's
  download service and model resolver do its work for every app.
- **Replaced by:** `abstraction.model/resolver@1` and the download service.
  Jobs it left in `~/.modelget`, `~/.abstraction` or `job-store` under the data
  folder stay where they are; no OpenAbstractions program reads or removes them.

### 22. 2026-12-04, the legacy first-run and Vault script paths (OA5501)

- **Retired:** `scripts/first-run.sh`, which built `dl` and `jobd` and used
  their file store, tier discovery and BITS handoff. `scripts/demo.sh` now
  asks llama.cpp and Ollama about pristine and corrupted copies. Its former
  Vault CLI comparison is recorded in [DEMO.txt](results/DEMO.txt).
- **Current checks:** `handover.sh` checks the BITS capability declaration,
  rejection of an unsuitable delegate and recovery through the Download
  service. `kill-and-resume.sh` checks the
  durable checkpoint, resumed HTTP Range and result digest on loopback.
  `supervisor.sh` checks lease expiry, unattended local adoption and a second
  sweep with no work. The Panel review examples use a fixture source for
  download and restart interactions.
- **Historical scenarios outside the current fixture coverage:**
  - Legacy clean-home discovery with empty settings and a refusal of foreign
    tiers. The old walkthrough also listed the interrupted `dl` job and
    resubmitted the same CLI command against the same file store.
  - Reusing an exact artifact from a pre-existing Ollama cache by digest,
    with a digest check and zero requests to the configured source.
  - Real Windows BITS delegation surviving termination of the submitting
    application, legacy `jobd` discovery, and the optional NAS execution and
    delivery paths. See [NAS1.txt](results/NAS1.txt) and
    [NAS2.txt](results/NAS2.txt) for the recorded NAS runs.
  - Live Hugging Face model transfer resumed at the proven byte and verified
    against the publisher's digest, including the legacy file-store supervisor
    sweep. See [RESUME1.txt](results/RESUME1.txt) and
    [SUPERVISOR1.txt](results/SUPERVISOR1.txt).
  - The Vault CLI accepting a pristine artifact stored under its digest, then
    naming and rejecting a corrupted artifact stored under that same digest.
    See [DEMO.txt](results/DEMO.txt).

### 21. 2026-11-25, the remaining hand-written client conveniences and logging's Go client (0.9.0, D30)

- **Was:** the raw-endpoint constructors (`New`, `New<Type>` over an
  endpoint string) and endpoint discovery (`EnvEndpoint`, `DefaultEndpoint`,
  `Discover`, `default_endpoint`, `ENV_ENDPOINT`) of the asks, config,
  credentials, inference, model, resource, rights, router and storage
  clients; config's no-argument `Read`, which copied `ABSTRACTION_*`
  variables into overrides; `WithTimeout`, `with_deadline` and
  `with_waiting` copies; the deprecated asks detail readers; resource's
  result unwrapping (`reply_data`); the storage write helpers
  (`WriteBytes`, `WriteFile`, `write_bytes`, `write_file`); model's
  `LocalPick`; rights' selector methods on `client.Client` and C++
  `rights::TrustedEnforcerClient`; logging's Go `client` package, its root
  `record.go`, `identity.go`, `native.go`, `slog.go`, `resolved.go` and
  `client_handler.go`; and the job acceptance decisions in the public
  acceptance package.
- **Went because:** each name either has no generator feature and no
  decision behind it, or decides something a service owns
  (`decisions/RULINGS-2026-11-24-generated-only.md`, 2;
  `decisions/RULINGS-2026-11-24-generated-only-2.md`, 5;
  `decisions/RULINGS-2026-11-24-generated-only-3.md`, 1 to 10). The table
  is `backlog/SDK-GENERATED-ONLY-DISPOSITIONS.md`.
- **Replaced by:** the typed resolvers and the generated clients with
  `WithContext`; `NewWithTransport` with an explicit `listen.FrameClient` for
  a caller that means an endpoint; catalog@1's `FitResult.pick` and
  `smallest`; the generated `SelectorAuthorizationClient`; the
  service-only packages `abstraction-rights/go/service/enforce`,
  `abstraction-logging/go/service/store`,
  `abstraction-logging/go/service/diagnostics` and the job acceptance
  provider, names kept; logging's generated adoption output (`Default`,
  `NewDefaultHandler`, `Resolve`, `Handler.Check`, `DefaultWithNative`).
- **Compatibility:** a 0.9.0 break under D30. `idl/compat_removed.tsv` and
  `docs/releases/0.9.0.md` list every removed or renamed published name.

### 20. 2026-11-24, hand-written typed resolution and its wrappers (0.9.0, D30)

- **Was:** the facade's hand-written typed resolvers in five languages, with
  irregular names (Go `Machine.ResolveLog`, Python and C++ `resolve_log`, Rust
  `LoggingMachine::resolve_log`, JavaScript `Machine.resolveRegistry`), their
  contract constants (`LogContract`), the Go wrappers `Applications`,
  `MachineControl`, `Registry`, `RegistryV2`, `RegistryV3` and `BoundJobs`, the
  Python `Rights`, `RightsOperator`, `ConfigObserver`, `LogHistory` and
  `LogObserver`, the Rust crate-root wrappers and checks, C++
  `resolve_trusted_rights_enforcer` and `Machine::log()`, `config()` and
  `router()`, `download_class` and `validate_extensions` in every language,
  Go `applications.NewRequestKey` and `appmodel.DecodeOne`, and the Go
  `client` aliases only the removed wrappers reached.
- **Went because:** client code in every language is generated from the
  definitions (`decisions/RULINGS-2026-11-24-generated-only.md`, 2;
  `decisions/RULINGS-2026-11-24-generated-only-2.md`, 1 to 4). A resolver is
  named from its service's wire name, and a wrapper with no generator feature
  and no decision behind it is removed.
- **Replaced by:** one generated resolve call per service in each language
  (`Machine.ResolveLoggingSink`, `resolve_logging_sink`, `resolveLoggingSink`)
  with its contract constant, the generated clients with `WithContext` in Go,
  `NewIdempotencyKey` and its spellings, and the decoders' `member_count` check.
  The application helpers moved, names kept, to the service-only package
  `abstraction-facade/go/service/applications`.
- **Compatibility:** a 0.9.0 break under D30. `idl/compat_removed.tsv` lists
  every removed or changed published Go client export with its replacement,
  ruling and the version it last shipped in, and `docs/releases/0.9.0.md`
  lists every removal and rename under "Removed and renamed".

### 19. 2026-11-24, Go logging's local sink, socket server and client-side store

- **Was:** in `github.com/openabstractions/abstraction-logging/go`: `FileSink`,
  `OpenFileSink` and the retained and tiered store (`OpenRetainedFileSink`,
  `OpenTieredFileSink`, `TierPolicy`, `LogsRetention`, `Emitter`,
  `WithEmitter`, `MemoryQuery` and the rest of the store), `Redact`,
  `PrivateAttr`, the application-log and caller-log resource helpers,
  `AboutCaller`, `ServedBy`, `SameCaller`, `FromEnv`, `EnvSink`
  (`ABSTRACTION_LOG`), `PerUser`, `MultiSink`, `DiscardSink`, `LegacyAuto`,
  `LegacyDefault`, `ServiceSink`, `NewServiceSink`, `LocalFallbackSink`,
  `NewLocalFallbackSink`, `EnvService` (`ABSTRACTION_LOG_SERVICE`), the
  unix-socket `Server`, `PeerOf`, `Separation`, `Separated`, `SeparationOf`,
  `Attester`, and the methods `Record.Assess` and `Record.Bind` with
  `Policy`, `Provenance` and `Standing`.
- **Went because:** client code is generated from `logging.thrift`, and
  behaviour that decides something lives in the service (architect rulings
  2026-11-23 C1 and 2026-11-24 G-B, removal under D30).
- **Replaced by:** `logging.Default` or `logging.Start` for applications. The
  store, redaction, resource helpers and provenance assessment are the
  service-only package `abstraction-logging/go/service/store`, with
  `store.Assess(record, anchor, policy)` and `store.BindStamp(&record, hop,
  keyID, key)` in place of the two methods.

### 18. 2026-11-23, the Synology package, the jobd NAS images and the NasDownload feature

- **Was:** the Synology DSM package (`research/org-edits/addon-synology/`,
  `scripts/check-spk.sh`), the Docker image sources `deploy/nas/` with
  `mkimage` and `scripts/nas-deploy.sh`, the `openabstractions-flat/docker-jobd/`
  image, their `addon-synology` and `docker-jobd` manifest entries, and the
  held, hidden installer feature `NasDownload`.
- **Went because:** ruling B2 of
  `decisions/RULINGS-2026-11-23-lend-nas-logging.md` keeps one NAS path. None of
  these pieces was used by the product, the package was never released, and
  `deploy/nas/` built a command that no longer exists.
- **Replaced by:** the download archive, a shared-drive folder chosen in
  Settings. Everything runs on the PC and the NAS stays a plain folder.
- **Compatibility:** the published `docker-jobd` and `addon-synology`
  repositories are unchanged until the owner decides on archiving them. The
  installer keeps removing and stopping the predecessor `jobd` programs of
  older installs.

### 16. 2026-10-30, the direct C++ Storage provider (native package 0.2.0)

- **Was:** `ContentStore`, `storage.h`, `abstraction::storage`, the
  `abstraction_storage` CMake package and their separate filesystem state engine.
- **Went because:** the Go content service owns content state and policy for
  every application language. The provider's only caller was its own test.
- **Replaced by:** `abstraction_storage_content` 0.2.0 and
  `abstraction::storage_client` over the generated content profiles and the
  shared transport.
- **Compatibility:** a C++ source and package break from 0.1.0. The legacy ON
  build option fails with a migration diagnostic. Wire versions and the
  transport ABI are unchanged.

### 17. 2026-10-30, aggregate C++ CAS and unpublished native migration surface

- **Was:** CAS in the root C++ SDK's build/export/header/schema installation;
  the aggregate mixed-writer expectation; the private Python
  `project_backend_controls` producer; and the unpublished CAS ABI1,
  cancellation/bounds/lock/staged-replacement control API.
- **Went because:** one Go CAS writer lives inside the services and providers.
  No C++ product wrote CAS, and every projector caller was a test.
- **Replaced by:** the generated domain-service clients. Go CAS and the wire
  are unchanged.
- **Compatibility:** the standalone `abstraction_cas` CMake package and its C++
  shapes remain. The ABI1 and control additions never reached a public tag.
- **Still held:** the ComfyUI adopter still carries the Python CAS module. It
  retires together with its producer and manifest.

### 15. 2026-10-27, the handwritten Python Config provider

- **Was:** `abstraction-config/python`, its `abstraction-config` distribution,
  local file reads, store locator and platform directory watchers.
- **Went because:** the Go Config service owns settings for every application
  language. The former vendored ComfyUI provider had already moved to IPC.
- **Replaced by:** `abstraction-config` from `config/py`, resolved with
  `Machine.resolve_config_reader()` and `Machine.resolve_config_observer()`. The Go
  provider, service, common corpus and stored settings remain.
- **Consumers retired:** `scripts/live-delegation.sh` used the removed `jobd`
  supervisor and read its old JSON records; the Python watcher probe and
  two-provider comparison runner under `research/conf180` were retired with it.
  Their dated findings and the old source remain in Git.
- **Boundary:** current source/build/publication selections omit the old Python
  provider. Immutable older tags and archives retain their original contents.

### 1. 2026-09-15, Go facade `legacy` package

- **Was:** `abstraction-facade/go/legacy`, exporting `Discover`, `Machine` and
  `SetDeprecationReporter`. It selected file-backed providers by reading the
  machine's store rather than by resolving a service.
- **Went because:** a facade whose answer comes from a store file names its
  binding. The resolved clients answer the same questions from the runtime.
- **Replaced by:** the parent facade `Discover` and its `Resolve*` clients.
- **In history:** `d41e9184`.

### 2. 2026-09-15, Go `logging.Auto` and its deprecation reporter

- **Was:** `logging.Auto`, `logging.DeprecatedUse` and
  `logging.SetDeprecationReporter`. `Auto` picked a logging sink by inspecting
  the machine.
- **Went because:** every in-tree caller had already moved to the explicit
  `LegacyAuto`, which says that it opens the file provider.
- **Replaced by:** `logging.Default` or the resolved logging client.
- **In history:** `f84dc4b4`.

### 3. 2026-09-15, unprefixed Go config entry points

- **Was:** `config.Load`, `config.JobStore`, `config.Watch`, `config.WatchQuiet`,
  `config.DeprecatedUse` and `config.SetDeprecationReporter`. Each returned a
  file location or a file-backed store to any caller that asked.
- **Went because:** an application that calls them holds the provider's binding.
  The names carried a typed deprecation warning for one release and then went.
- **Replaced by:** `client.Discover().ResolveConfigReader` and the resolved job
  service.
- **In history:** `84c99775`. The deprecation warnings they carried first landed
  in `78d58329`.

### 4. 2026-09-15, unprefixed Python config entry points

- **Was:** `abstraction_config.load`, `job_store`, `watch` and
  `LegacyConfigDeprecationWarning`.
- **Went because:** the same reason as entry 3, in the second language.
- **Replaced by:** the resolved config reader and the resolved job service.
- **In history:** `28160c57`.

### 5. 2026-09-15, the `services.json` discovery registry

- **Was:** a registry file at the root of a job store naming the services on the
  machine, with a C++ `abstraction::discovery` client, its test, its installed
  target and an identity consumer probe, plus a reserved root name in the Go,
  Python and C++ job layouts.
- **Went because:** jobd never read it. Store-file discovery is what the
  resolver replaces.
- **Replaced by:** resolver bootstrap and registered services.
- **In history:** `ef638d7f`. A store written by an older release may still hold
  a `services.json`; nothing reads it, and a sink may now overwrite it. The name
  is listed as a free sink name in the containment and layout tests of all three
  languages.

### 6. 2026-09-17, `dl`

- **Was:** the Go file-store downloader, `abstraction-download/go/cmd/dl`:
  `dl <url> -o <dir> [--digest sha256:<hex>]`, `dl list`, `dl watch` and
  `dl tiers`. It submitted a record into the legacy job store, ran the transfer
  in its own process or handed it to a supervisor it found through the
  `supervisor.json` heartbeat, resumed from the proven prefix and verified the
  digest. It shipped as `tools\dl.exe` in the Windows MSI and `~/.local/bin/dl`
  in the Linux and macOS packages through 0.1.7, signed on Windows.
- **Went because:** owner decision 2026-09-15 (VISION.md, "Legacy file-store
  tools, NAS/BITS demonstrations and file-store libraries are removed while the
  abstractions are made correct"). A command that names a store holds the
  provider's binding; the runtime's job service is the abstraction.
- **Replaced by:** `openabstractions download <url> [--sha256 HEX] [--out PATH]`,
  which submits to the installed runtime's job service and copies the result
  out, and `openabstractions jobs list|show|wait|cancel|result`
  (the 0.1.8 command design, `research/feedback-archive-2026-09-24/cli-service-commands-0.1.8.md` §2, maps
  each `dl` use). Downloads a `dl` left unfinished in the legacy store at upgrade are
  abandoned: their records and partial files stay on disk and nothing finishes
  them.
- **In history:** `6709771d` (source), `6827f846` and `a5acedf7` (payloads),
  `eeb255ac` (release workflows). The last published source is
  `abstraction-download/go@v0.4.4` `cmd/dl`.

### 7. 2026-09-17, `jobctl` (Go)

- **Was:** `abstraction-job/go/cmd/jobctl`, a shell driver over the legacy job
  store: `submit`, `claim`, `progress`, `finish`, `show`, `list`, `cancel`,
  `intent`, `recall` and `orphans`, resolving a store root through `JOB_STORE`,
  `ABSTRACTION_STORE`, the per-user configuration's `store` and then
  `<home>/.abstraction`. It shipped beside `dl` in the same packages, and it was
  the Go half of the cross-language job harness `scripts/xlang-job.sh`.
- **Went because:** the same owner decision as entry 6. Its worker-side verbs
  are the file store's lease protocol, which applications no longer hold.
- **Replaced by:** `openabstractions jobs list|show|wait|cancel|result` for the
  work `openabstractions` submitted; the store interface (`Store.SetIntent`,
  `Store.Recall`) for a program that embeds the Go store.
- **In history:** `6709771d`. The last published source is
  `abstraction-job/go@v0.4.4` `cmd/jobctl`.

### 8. 2026-09-17, `jobd`, its heartbeat, its bus and the `service-jobd` repository

- **Was:** `abstraction-download/go/cmd/jobd`, published as the
  `service-jobd` repository, with `jobdw.exe` its windowless link until the
  Windows host moved into `openabstractions` earlier in 0.1.8.
  - The file-store worker: `jobd run|once|status|stop|start|discover|setup|install`
    and `serve.JobsContext`, `StoreRoot`, `OpenRunner`, `DropFolder` and `Sweep`
    in `abstraction-download/go/serve`, which swept the legacy store,
    reconciled delegates, adopted orphans, took in `wanted/` requests and
    printed `schtasks` lines.
  - The `supervisor.json` heartbeat: `download.Heartbeat`, `StopHeartbeat`,
    `SupervisorOf` and `Supervisor`, by which a client decided whether to hand
    work to a supervisor.
  - The supervisor bus: `download.ListenBus`, `Nudge`, `Who`, `Scope`,
    `DefaultEndpoint`, and `StartSupervisor` with its detached launch.
  - `download.Discover` and `download.Open`, which found the legacy store
    through the configuration's job-store locator.
  - The Linux `abstraction-jobd.service` and `abstraction-jobd.timer` user units,
    a sweep every five minutes, and the macOS LaunchAgent label
    `com.openabstractions.jobd`, which by 0.1.7 already ran
    `openabstractions serve runtime`.
- **Went because:** the owner decision of entry 6, and the 2026-09-16 decision
  that `openabstractions` is the Windows host
  (`research/windows-service-host/DECISION.md`): jobd's
  remaining purpose was the provider the owner removed.
- **Replaced by:** the installed runtime, which runs the same sweep
  (`serve.Pass`) inside its download execution profile, is hosted by
  `openabstractions serve supervisor` on Windows, `abstraction-runtime.service` on
  Linux and the LaunchAgent `com.openabstractions.runtime` on macOS, and is
  found by resolution. The legacy client in `abstraction-download/go` remains
  for a program that embeds a store (`NewClient(DiscoverIn(store))`); it works
  every job in its own process, and `ExecuteDelegated` always refuses. An
  upgrade from 0.1.7 stops and disables the Linux timer and boots out the macOS
  `com.openabstractions.jobd` label. `supervisor.json`, `supervisor.json.tmp` and
  `supervisor.sock` stay reserved sink names. `service-jobd` publishes an
  archive README pointing here; archiving the repository is the owner's action.
- **In history:** `6709771d` (source), `a5acedf7` (Linux units and macOS label),
  `6827f846` and `eeb255ac` (Windows payload and workflows). Earlier moves of
  the Windows host out of jobd are `9e87d7e2`, `957dec72`, `195c8985` and
  `25d91954`. The last published `service-jobd` is `v0.3.6`.

### 9. 2026-09-17, the config job-store locator and legacy loaders

- **Was:** Go `config.LegacyLoad`, `config.LegacyJobStore`,
  `config.LegacyWatchQuiet` and the `config.Subscription` type they returned.
  `LegacyLoad` read the
  configuration files and this process's `ABSTRACTION_*` environment;
  `LegacyJobStore` answered where the legacy job store lived (the configured
  `store`, an existing `~/.modelget`, or `~/.abstraction`).
- **Went because:** owner decision 2026-09-15, recorded in TODO.md ("0.1.8
  removes them"). Their callers were `jobd setup`, jobd's store root, the legacy
  download client's `Discover`, all removed.
- **Replaced by:** `config.LoadWithOverrides(values)` for a provider that passes
  its run overrides, and `config.WatchInvalidations` followed by a reread for
  change observation, which the config service already used. Applications
  resolve the config service.
- **In history:** `6709771d`.

### 11. 2026-09-23, `docs/try-it.md`

- **Was:** a walkthrough that built `dl` and `jobd` from `abstraction-download`
  and ran one download three times: in-process, through BITS and through a NAS
  running `jobd`. The page existed in this repository alone; no private source
  produced it.
- **Went because:** `dl`, `jobd` and the download layer's `cmd` directory
  retired with entries 2 and 6, and the page kept naming
  `abstraction-download/go/cmd/jobd` as something to build.
- **Replaced by:** the installer and the runtime it installs. The website's
  [adopt page](https://openabstractions.org/adopt.html) is the current
  walkthrough for people who use applications and for developers, and
  `openabstractions downloads` is the command line over the same service.
- **Removed in:** the `drop docs/try-it.md` line in `scripts/split.manifest`
  (2026-09-23); the next publication of `abstractions` deletes the file.

### 10. 2026-09-17, the Python and C++ file-store libraries

- **Was:**
  - Python `abstraction_job` (`abstraction-job/python/abstraction_job.py`): the
    file job store, records, leases, ranges, recall and watch, with its
    `jobctl.py` driver and tests, packaged for PyPI and carried in the Windows,
    Linux and macOS developer files through 0.1.7.
  - Python `abstraction_download` (`abstraction-download/python/`): a download
    runner and client over that store, with `replay.py`, `specread.py`, its
    tests and a generated copy of the request codec, packaged the same way.
  - C++ `abstraction::job`, `abstraction::json` and `abstraction::job_layout`
    (`abstraction-job/cpp/`): store, record, ranges, the `supervisor.json`
    reader `discovery`, the awake lease, `jobctl.cpp` and tests.
  - C++ `abstraction::download` and `abstraction::download_runner`
    (`abstraction-download/cpp/`): runner, sink containment, fetchers, the
    `wanted/` reader, `specread.cpp`, `replay.cpp` and tests.
  - The harnesses that compared them with Go: `scripts/xlang-job.sh`,
    `xlang-download.sh`, `conformance.sh`, `verdict-conformance.sh`,
    `tiers.sh`, `lemonade-drives-it.sh`, the Python and C++ `obtain` projects
    and peer verdict drivers.
  - The resident broker `abstraction-model/python/resident.py`, a file-store
    program, with its tests and install scripts.
- **Went because:** owner decision 2026-09-15 (VISION.md): "yes. we have git
  history if what. note somehwere that we used to have it." Three
  implementations of a store that applications no longer reach made the file
  store look like the interface.
- **Replaced by:** the generated service clients in each language (`py/`,
  `cpp/abstraction/...`) resolved through the facade, and the runtime's job
  service. The generated acceptance and request targets remain. The Go store
  and runner remain as the runtime provider's persistence and execution, and
  `spec-conformance.sh`, `behaviour-conformance.sh` and the published suite
  judge the Go implementation.
- **In history:** `4533290e`. The last published sources are
  `abstraction-job` and `abstraction-download` at their `go/v0.4.4` commits.

### 12. 2026-09-22, Go `model.Inventory()`

- **Was:** `abstraction-model/go`'s `Inventory()`, which walked Ollama, the
  Hugging Face cache, LM Studio and `ABSTRACTION_MODEL_ROOTS` directly and
  grouped what it found into families.
- **Went because:** it was a second scanner that saw fewer stores than the
  storage inventory source and named families the descriptor now names; two
  scanners disagreed, and the one that is a service stayed.
- **Replaced by:** `abstraction.storage/inventory@1`, composed by the
  runtime over its declared sources (`abstraction-storage-over-local-stores`
  is one), which `modelget` and every other caller now read.
- **In history:** `9876a18d`.

### 13. 2026-10-07, the standalone `rightsd` command

- **Was:** `abstraction-rights/go/cmd/rightsd`, the rights service as its own
  program, which built an asks client for its registration questions.
- **Went because:** asks depends on rights for its permission decisions, and
  rights importing asks made the two modules require each other, which no
  release can tag in order. Rights now names an `Asker` and the host command
  supplies one backed by asks.
- **Replaced by:** `openabstractions serve rights`, with the same flags
  (`--endpoint`, `--state`, `--asks`) and usage text.

### 14. 2026-10-19, the NAS shared-folder store on a share

- **Was:** `abstraction-download/go/nas` with `ABSTRACTION_NAS_STORE` naming a
  store on an SMB share, used by the PC and a NAS `jobd` at once.
- **Went because:** the channel lost 147 to 149 of 2150 updates across the
  share. CAS now refuses a store on a network share (CAS-L2), and `nas.New`
  refuses it at configuration with `identity.ErrNotLocalPath`.
- **Replaced by:** the download archive (entry 18).
- **In history:** 0.8.0 W0-06(a).
