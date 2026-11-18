package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go-core/crashoutput"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	download "github.com/openabstractions/abstraction-download/go"
	downloadoperators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-facade/go-core/protected"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-facade/go/runtime/readyhint"
	identity "github.com/openabstractions/abstraction-identity"
	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"

	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	model "github.com/openabstractions/abstraction-model/go"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	storage "github.com/openabstractions/abstraction-storage/go"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

type runtimeFlags struct {
	// applications are the options of the applications directory this
	// runtime opens; the command line sets none.
	applications                               []applicationsOption
	endpoint, logEndpoint, configEndpoint, out string
	// crashOutput and crashReport come from the supervisor (LOG-S18):
	// the inherited handles of the file this run sends its fatal output to
	// and of the previous run's crash this run writes to its own log.
	crashOutput, crashReport       string
	jobRoot, jobOwner, jobEndpoint string
	stateDir                       string
	withoutJobs                    bool
	withoutModels                  bool
	modelEndpoint                  string
	supervised                     bool
	xpc                            bool
	executeDownloads               bool
	downloadBackend                string
	isolated                       string
	// integrationsFolder is --integrations-folder: the one integrations
	// folder an isolated runtime reads in place of the computer's.
	integrationsFolder string
	gateway            string
	// Only the in-process isolated test fixture sets this; no CLI/config field.
	// The state guard must prove private ownership before composition can bind.
	gatewayEphemeral bool
	operatorProgram  string
	// engineCheck is --engine-check: an isolated runtime that serves engine
	// packages by path, as openabstractions engine check's own runtime does
	// (architect ruling 48.4). Every other runtime refuses them. It opens no
	// credential store, gateway window, pairing or messaging, and its
	// launcher is its one editor (48a.1).
	engineCheck         bool
	remoteConfiguration func(context.Context) (*runtimeRemoteConfig, error)
	// Set only after runRuntimeReady proves the effective state disjoint and
	// acquires its guard; CLI text and endpoint spelling do not set this bit.
	privateState bool
	// Private composition seams; CLI callers retain the bootstrap owners.
	endpointFor, installedEndpointFor func(string) (string, error)
	// composedRights is a test seam called with the composed rights before
	// anything serves; no flag or configuration sets it.
	composedRights func(*runtimeRights)
	// composedProviders is a test seam called with the runtime's providers
	// once they are composed, before anything serves; no flag or
	// configuration sets it.
	composedProviders func(*runtimeProviders)
	// credentialsTombstoneRetention is a test seam: how long a revoked key's
	// name stays taken. Zero keeps the holder's default.
	credentialsTombstoneRetention time.Duration
	// resetRoaming is a test seam: the roaming folder a private runtime's
	// startup reset checks read. No flag or configuration sets it.
	resetRoaming string
	// Router fixtures shorten the host reading bound before composition starts.
	routerReadingEvery time.Duration

	// logKeep is the lowest level of applications' records persisted;
	// lower levels stay in the memory ring.
	logKeep string
}

const runtimeUsage = `Usage: openabstractions serve runtime [options]

Hosts resolution, logging, config and durable jobs in one process: the
runtime every other command connects to. Foreground only; it does not
install or register itself with the OS.

  --endpoint EP             resolver endpoint, a full platform path: \\.\pipe\
                            <name> on Windows, an absolute socket path
                            elsewhere (default: the installed runtime's
                            per-user runtime-v1)
  --log-endpoint EP         logging service endpoint, same form as --endpoint
  --config-endpoint EP      configuration service endpoint, same form
  --out PATH                service-owned log file (default: user cache/
                            openabstractions/logging/records.jsonl; with
                            --isolated, <state-dir>/logging/records.jsonl)
  --log-keep LEVEL          lowest level of applications' records kept on
                            disk: debug, info, warn or error (default warn;
                            lower levels stay in memory)
  --state-dir DIR           absolute private durable runtime state directory
  --without-jobs            omit durable job execution
  --without-models          omit model registry lookup
  --model-endpoint EP       model lookup service endpoint (default with
                            --endpoint: that endpoint followed by -model)
  --jobs-root DIR           explicit service-owned job store; requires
                            --jobs-owner
  --jobs-owner NAME         stable logical owner for --jobs-root; required
                            together
  --jobs-endpoint EP        job service endpoint, same form as --endpoint
  --jobs-run-downloads      execute accepted HTTP(S) downloads
                            inside the service-owned jobs root
  --jobs-download-backend B download provider: native (managed jobs only)
  --gateway PORT            open the inference gateway window on
                            127.0.0.1:PORT for programs holding a local key
                            (default: closed)
  --isolated NAME            run beside an installed runtime: derive every
                            endpoint from this name (a-z, 0-9, -); requires
                            --state-dir
  --operator-program PATH    with --isolated and --state-dir only: also
                            admit this executable as an operator, such
                            as a Panel built from source; the installed
                            runtime refuses it
  --integrations-folder DIR  with --isolated and --state-dir only: read
                            installed integrations from DIR alone, in
                            place of the computer's
  --engine-check             with --isolated and --state-dir only, and no
                            listener, --out, --gateway, --xpc or
                            --operator-program option: serve engine
                            packages by path, as the runtime that
                            openabstractions engine check starts does. It
                            opens no credential store, gateway window,
                            pairing or messaging; every other runtime
                            refuses packages by path
  --supervised               installed-parent mode: private stdin pipe EOF
                            cancels; stdout READY 1 after listeners initialize
  --xpc                      use macOS LaunchAgent Mach services; requires
                            launchd registration. With --isolated, every
                            service uses its own development namespace

To run beside an installed runtime, give one name and one directory:
  openabstractions serve runtime --isolated <name> --state-dir <absolute dir>
It prints the ABSTRACTION_RUNTIME_ENDPOINT value for its clients.

To require explicit download grants for ordinary clients, turn off the download
account default in this isolated runtime, then grant the chosen program:
  openabstractions rights defaults --off download --endpoint <isolated-endpoint>
  openabstractions rights grant --program <absolute-app> --action abstraction.job/acceptance.submit --resource job:download --endpoint <isolated-endpoint>
The grant uses the existing Rights policy; it does not grant another job kind.

On macOS, add --xpc for native Program proof. Register its MachServices in
the same user's launchd domain as com.openabstractions.isolated.<name>.<service-v1>.

Exit codes: 0 done (a supervised runtime told to stop), 1 not now (an
unexpected argument, a refused value or a startup failure), 2 misuse (an
unknown flag or a malformed value), 3 refused (this process sees a packaged
app's private copy of AppData), 7 start again (a file busy at the start
reads now).
`

func parseRuntime(args []string, output io.Writer) (runtimeFlags, error) {
	return parseRuntimeWithEndpoints(args, output, nil, nil)
}

func parseRuntimeWithEndpoints(args []string, output io.Writer, endpointFor, installedEndpointFor func(string) (string, error)) (runtimeFlags, error) {
	options := runtimeFlags{endpointFor: endpointFor, installedEndpointFor: installedEndpointFor}
	if oasetup.ContainsHelp(args) {
		if _, err := io.WriteString(output, runtimeUsage); err != nil {
			return options, err
		}
		return options, flag.ErrHelp
	}
	flags := flag.NewFlagSet("runtime", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// runtimeUsage already documents every option; the fallback on a genuine
	// parse error prints it once, not a second time as flag.PrintDefaults'
	// own single-dash listing.
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	flags.BoolVar(&options.xpc, "xpc", false, "use macOS LaunchAgent Mach services; with --isolated derive a development namespace; requires launchd registration")
	flags.BoolVar(&options.supervised, "supervised", false, "installed-parent mode: private stdin pipe EOF cancels; stdout READY 1 after listeners initialize")
	flags.StringVar(&options.isolated, "isolated", "", "run beside an installed runtime: derive every endpoint from this name (a-z, 0-9, -); requires --state-dir")
	flags.StringVar(&options.endpoint, "endpoint", "", `resolver endpoint as a full platform path: \\.\pipe\<name> on Windows, an absolute socket path elsewhere (default: the installed runtime's per-user runtime-v1)`)
	flags.StringVar(&options.logEndpoint, "log-endpoint", "", "logging service endpoint, same form as --endpoint")
	flags.StringVar(&options.configEndpoint, "config-endpoint", "", "configuration service endpoint, same form as --endpoint")
	flags.StringVar(&options.out, "out", "", "service-owned log file (default: user cache/openabstractions/logging/records.jsonl; with --isolated, <state-dir>/logging/records.jsonl)")
	flags.StringVar(&options.logKeep, "log-keep", "", "lowest level of applications' records kept on disk: debug, info, warn or error (default warn)")
	flags.StringVar(&options.crashOutput, "crash-output", "", "with --supervised: inherited handle of the file the supervisor reads this run's fatal output from")
	flags.StringVar(&options.crashReport, "crash-report", "", "with --supervised: inherited handle of the supervisor's report of the previous run's crash, written to the runtime's log once it starts")
	flags.StringVar(&options.stateDir, "state-dir", "", "absolute private durable runtime state directory")
	flags.BoolVar(&options.withoutJobs, "without-jobs", false, "omit durable job execution")
	flags.BoolVar(&options.withoutModels, "without-models", false, "omit model registry lookup")
	flags.StringVar(&options.modelEndpoint, "model-endpoint", "", "model lookup service endpoint (default with --endpoint: that endpoint followed by -model)")
	flags.StringVar(&options.jobRoot, "jobs-root", "", "explicit service-owned job store; requires --jobs-owner")
	flags.StringVar(&options.jobOwner, "jobs-owner", "", "stable logical owner for --jobs-root; required together")
	flags.StringVar(&options.jobEndpoint, "jobs-endpoint", "", "job service endpoint, same form as --endpoint")
	flags.BoolVar(&options.executeDownloads, "jobs-run-downloads", false, "execute accepted HTTP(S) downloads inside the service-owned jobs root")
	flags.StringVar(&options.downloadBackend, "jobs-download-backend", "", "download provider: native (managed jobs only)")
	flags.StringVar(&options.gateway, "gateway", "", "open the inference gateway window on 127.0.0.1:<port> for programs holding a local key (default: closed)")
	flags.StringVar(&options.operatorProgram, "operator-program", "", "with --isolated and --state-dir only: also admit this executable as an operator, such as a Panel built from source; the installed runtime refuses it")
	flags.StringVar(&options.integrationsFolder, "integrations-folder", "", "with --isolated and --state-dir only: read installed integrations from this absolute folder alone, in place of the computer's")
	flags.BoolVar(&options.engineCheck, "engine-check", false, "with --isolated and --state-dir only: serve engine packages by path, as engine check's own runtime does")
	if err := flags.Parse(args); err != nil {
		return options, badFlag(flags, output, "serve runtime", runtimeUsage, args, err)
	}
	if err := gatewayAddress(options.gateway); err != nil {
		return options, err
	}
	if _, err := runtimeLogKeep(options.logKeep); err != nil {
		return options, err
	}
	if flags.NArg() != 0 {
		return options, fmt.Errorf("runtime: unexpected arguments")
	}
	if (options.jobRoot == "") != (options.jobOwner == "") {
		return options, fmt.Errorf("runtime: --jobs-root and --jobs-owner are required together")
	}
	if options.withoutJobs && (options.jobRoot != "" || options.jobEndpoint != "" || options.executeDownloads) {
		return options, fmt.Errorf("runtime: --without-jobs conflicts with job options")
	}
	if _, err := normalizeDownloadProvider(options.downloadBackend); err != nil {
		return options, err
	}
	if options.withoutJobs && options.downloadBackend != "" {
		return options, fmt.Errorf("runtime: --without-jobs conflicts with download provider options")
	}
	if options.withoutModels && options.modelEndpoint != "" {
		return options, fmt.Errorf("runtime: --without-models conflicts with --model-endpoint")
	}
	if options.stateDir != "" && (!filepath.IsAbs(options.stateDir) || options.jobRoot != "") {
		return options, fmt.Errorf("runtime: --state-dir requires an absolute path and managed jobs")
	}
	for _, item := range endpointFlags(options) {
		if err := endpointForm(runtime.GOOS, item.flag, item.value); err != nil {
			return options, err
		}
	}
	if err := validateXPCOptions(options, runtime.GOOS); err != nil {
		return options, err
	}
	if err := engineCheckFlags(options); err != nil {
		return options, err
	}
	if err := integrationsFolderFlag(options); err != nil {
		return options, err
	}
	if options.isolated != "" {
		derive := options.bootstrapEndpoint
		if options.xpc {
			derive = options.defaultEndpoint
		}
		if err := isolateRuntime(&options, derive); err != nil {
			return options, err
		}
	} else if err := completeSelection(options); err != nil {
		return options, err
	}
	if err := checkRuntimeTransport(options); err != nil {
		return options, err
	}
	if _, err := isolatedOperatorProgramWithState(options, false); err != nil {
		return options, err
	}
	if err := engineCheckState(options); err != nil {
		return options, err
	}
	return options, nil
}

// isolatedRuntimeUsage names the accepted way to run beside an installed runtime.
const isolatedRuntimeUsage = "use --isolated <name> --state-dir <absolute dir> to derive every endpoint from one name"

type endpointFlag struct{ flag, value string }

func endpointFlags(options runtimeFlags) []endpointFlag {
	return []endpointFlag{
		{"--endpoint", options.endpoint}, {"--log-endpoint", options.logEndpoint}, {"--config-endpoint", options.configEndpoint},
		{"--jobs-endpoint", options.jobEndpoint}, {"--model-endpoint", options.modelEndpoint},
	}
}

// endpointForm refuses endpoint text the listener cannot open, naming the flag
// and the accepted form. An empty value selects the default and is accepted.
func endpointForm(platform, flag, value string) error {
	if value == "" {
		return nil
	}
	if platform == "windows" {
		const prefix = `\\.\pipe\`
		if len(value) > len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
			return nil
		}
		hint := ""
		if strings.Contains(strings.ToLower(value), "pipe") {
			hint = " (a shell such as Git Bash can rewrite backslashes; run from PowerShell or cmd)"
		}
		return fmt.Errorf(`runtime: %s %q is not a named pipe path; give the full form \\.\pipe\<name>%s, or %s`, flag, value, hint, isolatedRuntimeUsage)
	}
	if !strings.HasPrefix(value, "/") {
		return fmt.Errorf("runtime: %s %q is not an absolute socket path; give the full form /absolute/dir/<name>.sock, or %s", flag, value, isolatedRuntimeUsage)
	}
	return nil
}

// isolateRuntime derives every unset core listener from one private name.
// Socket names preserve their -runtime/-logging/-config/-jobs/-model suffixes.
// XPC uses canonical service names beneath the bootstrap owner's isolated prefix.
func isolateRuntime(options *runtimeFlags, derive func(string) (string, error)) error {
	name := options.isolated
	valid := len(name) > 0 && len(name) <= 64
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			valid = false
		}
	}
	if !valid {
		return fmt.Errorf("runtime: --isolated %q must be 1-64 characters from a-z, 0-9 and -", name)
	}
	if options.stateDir == "" {
		return fmt.Errorf("runtime: --isolated %q requires --state-dir <absolute dir> to keep its jobs and log apart from the installed runtime's", name)
	}
	for _, item := range []struct {
		value      *string
		service    string
		xpcService string
		enabled    bool
	}{
		{&options.endpoint, "runtime", "runtime-v1", true}, {&options.logEndpoint, "logging", "logging-v1", true}, {&options.configEndpoint, "config", "config-v1", true},
		{&options.jobEndpoint, "jobs", "job-acceptance-v1", !options.withoutJobs}, {&options.modelEndpoint, "model", "model-v1", !options.withoutModels},
	} {
		if *item.value != "" || !item.enabled {
			continue
		}
		service := name + "-" + item.service
		if options.xpc {
			service = item.xpcService
		}
		endpoint, err := derive(service)
		if err != nil {
			return fmt.Errorf("runtime: --isolated %q: %w", name, err)
		}
		*item.value = endpoint
	}
	if options.out == "" {
		options.out = filepath.Join(options.stateDir, "logging", "records.jsonl")
	}
	return nil
}

// completeSelection refuses a partly explicit runtime. An explicit endpoint
// marks a separate runtime; each listener or store left on its default would
// share the installed runtime's endpoint, job store or log file.
func completeSelection(options runtimeFlags) error {
	var explicit, missing []string
	for _, item := range endpointFlags(options) {
		if item.value != "" {
			explicit = append(explicit, item.flag)
		}
	}
	if len(explicit) == 0 {
		return nil
	}
	for _, item := range []struct {
		flag    string
		missing bool
	}{
		{"--endpoint", options.endpoint == ""},
		{"--log-endpoint", options.logEndpoint == ""},
		{"--config-endpoint", options.configEndpoint == ""},
		{"--jobs-endpoint", !options.withoutJobs && options.jobEndpoint == ""},
		{"--model-endpoint", !options.withoutModels && options.modelEndpoint == "" && options.endpoint == ""},
		{"--state-dir", !options.withoutJobs && options.stateDir == "" && options.jobRoot == ""},
		{"--out", options.out == ""},
	} {
		if item.missing {
			missing = append(missing, item.flag)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("runtime: %s given without %s, which would share the installed runtime's defaults; give them too, or %s",
		strings.Join(explicit, ", "), strings.Join(missing, ", "), isolatedRuntimeUsage)
}

// describeIsolated tells the operator where an isolated runtime listens. The
// resolver endpoint is the value clients take as ABSTRACTION_RUNTIME_ENDPOINT.
func describeIsolated(w io.Writer, options runtimeFlags) {
	//unchecked: describeIsolated has no return value to report a write failure through
	fmt.Fprintf(w, "runtime: isolated runtime %q is listening\n", options.isolated)
	//unchecked: describeIsolated has no return value to report a write failure through
	fmt.Fprintf(w, "  ABSTRACTION_RUNTIME_ENDPOINT=%s\n", options.endpoint)
	for _, item := range []endpointFlag{
		{"logging", options.logEndpoint}, {"config", options.configEndpoint}, {"jobs", options.jobEndpoint},
		{"model", options.modelEndpoint}, {"state", options.stateDir}, {"log file", options.out},
	} {
		if item.value != "" {
			//unchecked: describeIsolated has no return value to report a write failure through
			fmt.Fprintf(w, "  %-8s %s\n", item.flag, item.value)
		}
	}
}

func serveRuntime(args []string) error {
	// Requested help (--help, help) prints to stdout and exits 0; parseRuntime's
	// own leading isHelp check would also catch this, but its output goes to
	// whichever writer this call passes it, which flags.Usage on a genuine
	// parse error also uses (stderr) below.
	if len(args) > 0 && oasetup.IsHelp(args[0]) {
		_, err := io.WriteString(os.Stdout, runtimeUsage)
		return err
	}
	options, err := parseRuntime(args, os.Stderr)
	if err != nil {
		return err
	}
	// A runtime on the account's default state must see the real profile. One
	// whose state directory is named explicitly serves only the clients that
	// name it, as tests and isolated runtimes do.
	if options.stateDir == "" {
		if err := oasetup.RefuseVirtualizedProfile("serve runtime", bootstrap.CurrentProfileView); err != nil {
			return err
		}
	}
	if options.integrationsFolder != "" {
		isolateIntegrations(options.integrationsFolder)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if options.supervised {
		return runtimeExit(superviseRuntime(ctx, options, os.Stdin, os.Stdout))
	}
	return runtimeExit(runRuntime(ctx, options))
}

func runRuntime(ctx context.Context, options runtimeFlags) error {
	return runRuntimeReady(ctx, options, nil)
}

// runtimeApplicationsComposed receives the composed applications host of the
// runtime whose state directory is stateDir. An in-process test runtime uses
// it to attach a fixture application to the runtime's own gateway.
var runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {}

// runtimeListening runs just before the runtime of stateDir binds its
// endpoints. A test reads with it how far a start went.
var runtimeListening = func(stateDir string) {}

// startGoesOn answers the caller's stop between two start steps. A start
// whose caller stopped it ends at the next step boundary with the caller's
// cause, and the deferred closes of the composed steps run.
func startGoesOn(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		slog.Info("runtime: the start ends because its caller stopped it", "cause", context.Cause(ctx))
		return err
	}
	return nil
}

// runtimeModelEndpoint is the one name of the model listener: the explicit
// --model-endpoint, else the runtime namespace's model companion.
func runtimeModelEndpoint(options runtimeFlags) (string, error) {
	if options.modelEndpoint != "" {
		return options.modelEndpoint, nil
	}
	return options.companionEndpoint("model-v1", "", "model")
}

func runRuntimeReady(ctx context.Context, options runtimeFlags, ready func() error) error {
	var receive func(string) error
	if ready != nil {
		receive = func(string) error { return ready() }
	}
	return runRuntimeReadyAddress(ctx, options, receive)
}

// runtimeComposedActions are the rights actions the composition's services
// enforce beside the always-composed ones: the job catalogue with a job
// store, and the download operator's actions beside a job executor that
// serves it [DL-O1].
func runtimeComposedActions(o host.Options) []string {
	actions := []string{remoteServeAction, host.ConfigKeyReadAction, storage.BorrowAction}
	if o.JobRoot != "" {
		actions = append(actions, jobapi.ResourceActions...)
		if kind, ok := o.JobExecutor.(acceptanceprovider.KindOperatorServer); ok && kind.KindOperatorContract() == host.DownloadOperatorResource {
			actions = append(actions, downloadoperators.ResourceActions...)
		}
	}
	return actions
}

// runRuntimeReadyAddress is the same startup owner with the actual gateway
// listener address available to private in-process readiness receiving. A
// run whose permission list could not be read at its start stops in order
// once the list reads, as at every stop, and answers errRightsReadable: the
// process exits 7 and its supervisor starts a fresh one.
func runRuntimeReadyAddress(ctx context.Context, options runtimeFlags, ready func(string) error) error {
	run, end := context.WithCancelCause(ctx)
	defer end(nil)
	err := runRuntimeStarted(run, options, ready, end)
	// A run that failed for a reason of its own reports that reason.
	if cause := context.Cause(run); errors.Is(cause, errStartAgain) && ctx.Err() == nil && (err == nil || errors.Is(err, context.Canceled)) {
		return cause
	}
	return err
}

// runRuntimeStarted starts and runs the runtime until ctx ends. end stops the
// run with its cause.
func runRuntimeStarted(ctx context.Context, options runtimeFlags, ready func(string) error, end func(error)) error {
	ctx, cancelRuntime := context.WithCancel(ctx)
	defer cancelRuntime()
	releaseSettings, err := runtimeSettingsGuard(ctx, options)
	if err != nil {
		return err
	}
	defer releaseSettings()
	// The instance claim comes before retained logging and every listener: a
	// runtime that loses it opens and binds nothing (RUN-R11).
	releaseClaim, err := claimRuntime(ctx, options)
	if err != nil {
		return err
	}
	defer releaseClaim()
	options.privateState = options.stateDir != ""
	// A save cut off by a stop, a restart or a power loss is finished or
	// cleared before any store reads its folder.
	if state := options.stateDir; state != "" {
		healStateWrites(ctx, state)
	} else if state, err := defaultRuntimeStateDir(); err == nil {
		healStateWrites(ctx, state)
	}
	speakRuntime(options)
	useHostLogLines()
	if err := crashoutput.CaptureCrashOutput(options.crashOutput); err != nil {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: crash output: "+err.Error())
	}
	// Read now, so the inherited handle is closed before this run starts a
	// child of its own; written to the log once the store is open.
	crashReport, err := readRuntimeCrashReport(options.crashReport)
	if err != nil {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: "+err.Error())
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkRuntimeTransport(options); err != nil {
		return err
	}
	// The account's runtime repairs what the standalone services left: their
	// plaintext admin secrets leave at the first start after an update.
	if !options.privateState {
		removeAccountLegacyAdminSecrets()
	}
	// Adoption reads the account before the policy load can canonicalize its
	// file, the registry can attach, or a receiver can bind.
	rightsState, err := composeRightsBeforeLoad(ctx, options)
	if errors.Is(err, errInitialPermissionMarker) {
		return err
	}
	defer rightsState.close()
	if err := composeCollision("runtime rights:", err); err != nil {
		return err
	}
	// The stores another program held at this start; a follower reads them
	// once the runtime listens.
	var held []heldStore
	if rightsState != nil && rightsState.unreadYet != nil {
		held = append(held, rightsHeldStore(rightsState.path, rightsState.unreadYet))
	}
	releaseAppAdmission, err := configureRuntimeAppSandbox(options)
	if err != nil {
		return err
	}
	defer func() {
		if err := releaseAppAdmission(); err != nil {
			complain("runtime app admission cleanup:", err)
		}
	}()
	managed := !options.withoutJobs && options.jobRoot == ""
	if managed {
		state := options.stateDir
		if state == "" {
			var err error
			state, err = defaultRuntimeStateDir()
			if err != nil {
				return err
			}
		}
		if !filepath.IsAbs(state) {
			return fmt.Errorf("runtime: absolute state directory required")
		}
		options.jobRoot = modelplace.JobStoreIn(state)
		options.executeDownloads = true
		// A host's Retry-After holds its requests across a restart
		// [DL-R53].
		download.UseHostWaits(filepath.Join(state, download.HostWaitsName))
		// The person's raises outlive a restart until their records carry
		// them [DL-O3].
		downloadRaises.Path = filepath.Join(state, download.RaisesName)
		// Each source's measured rate and health order OA's own requests
		// across a restart [DL-R56].
		download.UseSourceRecords(filepath.Join(state, download.SourceRecordsName))
		// The runtime's account keeps one key, with its state, that tags
		// the credential bounds the download archive keeps, so only this
		// account on this machine meets them [DL-R54].
		if self, err := identity.Self(); err != nil {
			complain("runtime: download account key:", err)
		} else if account, err := self.Account(); err != nil {
			complain("runtime: download account key:", err)
		} else {
			download.UseAccountKey(filepath.Join(state, download.AccountKeyName), self.Kind, account)
		}
	}
	keep, _ := runtimeLogKeep(options.logKeep)
	sink, closeSink, err := runtimeKeptLogSink(options.out, keep)
	if err := composeCollision("runtime logging:", err); err != nil {
		return err
	}
	if closeSink != nil {
		defer closeSink.Close()
	}
	var executor acceptanceprovider.Executor
	// OA's own programs, named once rights are composed below [DL-R56].
	own := &ownRequests{}
	report := runtimeReporter(os.Stderr)
	var packing *runtimePacking
	chosenKeeps := &chosenOfferKeeps{logf: packingLog}
	// A managed runtime always executes downloads (set above).
	if options.executeDownloads {
		chosenKeeps.pins = compiledArchiveModelPins()
		if managed {
			if err := migrateNASBinding(options.jobRoot, report); err != nil {
				return fmt.Errorf("runtime jobs: %w", err)
			}
		}
		if executor, err = configuredDownloadExecutor(ctx, options, managed, report); err != nil {
			return fmt.Errorf("runtime jobs: %w", err)
		}
		// Each model file the download service proves goes to OA's model
		// packer (download DL-R51, provider kit INF-MP15).
		packing = newRuntimePacking(packingLog)
		executor = withProvenHook(executor, func(d download.ProvenDelivery) {
			packing.proven(d)
			// Confirmed model members share the chosen archive writer (DL-R61).
			chosenKeeps.proven(d)
		})
		executor = withOwnRequests(executor, own.is, chosenKeeps.modelMember)
	}
	var registry *model.Registry
	var registries []string
	// installedFormats answers the formats installed engine packages read,
	// once the inference composition knows its packages.
	var installedFormats atomic.Pointer[func() []string]
	if !options.withoutModels {
		formats := func() []string {
			if f := installedFormats.Load(); f != nil {
				return (*f)()
			}
			return nil
		}
		resolvers := modelResolvers(formats)
		registry = model.NewServiceRegistry(resolvers...)
		for _, r := range resolvers {
			registries = append(registries, r.Registry())
		}
		// Explicit bootstrap endpoints also isolate companion model listeners.
		if options.endpoint != "" {
			if options.modelEndpoint, err = runtimeModelEndpoint(options); err != nil {
				return err
			}
		}
	}
	credentials, err := composeCredentials(options, rightsState, report)
	// The runtime's rights live in its credentials composition, so a runtime
	// whose credentials fail to compose reports the failure and does not start.
	if err != nil {
		return fmt.Errorf("runtime credentials: %w", err)
	}
	// The deferred closes unwind composed applications, inference and credentials
	// on return. host.Listen also closes hosts it has taken over when it fails;
	// these deferred closes still run.
	defer credentials.close()
	if err := startGoesOn(ctx); err != nil {
		return err
	}
	credentials.finishRevokedPermits(ctx)
	own.rights.Store(credentials.runtimeRights)
	downloadPanels.Store(credentials.runtimeRights)
	executor = credentials.executor(executor)
	hostOptions := host.Options{Endpoint: options.endpoint, LogEndpoint: options.logEndpoint, ConfigEndpoint: options.configEndpoint, Sink: sink,
		ModelRegistry: registry, ModelEndpoint: options.modelEndpoint,
		JobRoot: options.jobRoot, JobOwner: options.jobOwner, JobEndpoint: options.jobEndpoint,
		JobExecutor: executor, ManagedJobs: managed,
		JobOfferRequestLookup: func(lookup func(context.Context, string) ([]byte, bool, error)) {
			chosenKeeps.accepted = lookup
		},
		JobSuccessor: func(submit func(context.Context, string, map[string]json.RawMessage) (string, jobapi.AcceptanceOutcome, error)) {
			if packing != nil {
				packing.refetch.ready(submit)
			}
		},
		JobOperationProgram: func(program func(string) (string, bool)) {
			if packing != nil {
				packing.refetch.programs(program)
			}
		},
		OnError: func(err error) { runtimeDiagnostic(logstore.LevelWarn, "runtime: "+err.Error()) },
	}
	hostOptions.ConfigStore, hostOptions.ConfigUserKey = isolatedConfigStore(options.stateDir)
	var downloadArchive, accountArchive *archiveSetting
	if managed {
		// The archive folder is the person's setting; a 0.8 state file's
		// folder becomes it before the config service serves (ruling B3).
		if dir, err := archive.StateFor(options.stateDir); err != nil {
			complain("runtime: download archive:", err)
		} else {
			archive.UseState(dir)
			stopModelWrites := archive.BindModelWrites()
			defer func() {
				stopModelWrites()
				downloadArchive.release()
				accountArchive.release()
			}()
			importArchiveSetting(hostOptions.ConfigStore, hostOptions.ConfigUserKey, report)
			downloadArchive = useArchiveSetting(ctx, options, report)
			// Engine check's own runtime reads none of the account's
			// settings: it downloads no models, and the account's archive
			// would put the person's archive folder under its inventory.
			if options.stateDir != "" && !options.engineCheck {
				accountArchive = useAccountArchive(ctx, report)
			}
		}
	}
	// A runtime with its own configuration file reads no machine rung either.
	hostOptions.ConfigWithoutMachine = hostOptions.ConfigStore != nil
	if hostOptions.ConfigStore != nil {
		// The installed runtime's default store gets its observation source
		// from abstraction-config/go/service.Listen itself; a state-dir-scoped
		// store is this process's own file, so this composition supplies one.
		hostOptions.ConfigObservationSource = configservice.FileObservation(hostOptions.ConfigUserKey)
	}
	credentials.configure(&hostOptions)
	selfLogs, callerLogs, err := runtimeLogWriters(sink)
	if err != nil {
		return fmt.Errorf("runtime self logging: %w", err)
	}
	// Each job journal the job store's start sets aside is one log line and
	// one Activity line (records_set_aside.go).
	jobNotes := &setAsideNotes{}
	jobNotes.use(setAsideActivity(selfLogs, report))
	hostOptions.JobSetAside = func(path, reason string) { jobNotes.note("jobs", filepath.Base(path), reason, false) }
	// From here until the store closes, the runtime's diagnostics are
	// records of its own program (L3).
	stopDiagnostics, err := useRuntimeDiagnostics(sink)
	if err != nil {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: diagnostics stay in the host log: "+err.Error())
	}
	defer stopDiagnostics()
	// Rights was composed before this runtime installed its attributed log.
	previousLogger := slog.Default()
	useRuntimeCrashLog(selfLogs, os.Stderr)
	if rightsState != nil && rightsState.policy.Logger == previousLogger {
		rightsState.policy.Logger = slog.Default()
	}
	deliverRuntimeCrashReport(selfLogs, crashReport, report)
	inference, err := composeInference(ctx, options, credentials, callerLogs, report)
	if err == nil && inference != nil && inference.providers != nil {
		formats := inference.providers.installedPackageFormats
		installedFormats.Store(&formats)
	}
	if inference != nil && inference.providers != nil {
		inference.providers.useCrashRecords(providerCrashRecorder(sink, report))
		inference.providers.useOutputRecords(providerOutputRecorder(sink, report))
		inference.providers.removeLegacyLogs()
		credentials.designateKeyWrap(inference.providers)
	}
	defer inference.close()
	if err := composeCollision("runtime inference:", err); err != nil {
		return err
	}
	if err := startGoesOn(ctx); err != nil {
		return err
	}
	executor = composeInferenceJobs(executor, inference, credentials, report)
	hostOptions.JobExecutor = executor
	if packing != nil {
		// Each name LinkResult gives a download joins its catalogue entry,
		// and the router lists what OA's model store holds as packages
		// (provider kit INF-MP16).
		hostOptions.JobResultLinked = packing.resultLinked
		// A result the catalogue holds as a model's plain file stays
		// while the catalogue names it.
		hostOptions.JobResultHeld = packing.resultHeld
		if inference != nil && inference.provenance != nil {
			inference.provenance.packing = packing
			packing.held.Store(&inference.provenance.changedFunc)
		}
		if inference != nil && inference.providers != nil {
			inference.providers.heldPlacing = packing.heldPlacing
			packing.recipes = inference.providers.recipeDigests
		}
	}
	routerEndpoint, err := runtimeRouterEndpoint(options)
	if err != nil {
		return err
	}
	resourceEndpoint, err := resourceTableEndpoint(options)
	if err != nil {
		return err
	}
	inference.configure(&hostOptions, routerEndpoint, resourceEndpoint)
	questions, err := composeAsks(options, rightsState, report)
	if err := composeCollision("runtime asks:", err); err != nil {
		return err
	}
	if credentials != nil {
		credentials.asks.Store(questions)
	}
	if err := startGoesOn(ctx); err != nil {
		return err
	}
	questions.configure(&hostOptions)
	if err := inference.openWindows(options.gateway); err != nil {
		return err
	}
	// Every operator edit and answer goes through the change gate (rights
	// RIGHTS-O17, asks ASK-O17). Its settling workers stop with ctx.
	changesCtx, stopChanges := context.WithCancel(ctx)
	changes := rightsState.configureChanges(changesCtx, &hostOptions, questions)
	defer func() { stopChanges(); changes.wait() }()
	inference.configureStorageRemoval(&hostOptions, questions)
	if packing != nil && hostOptions.StorageRemoval != nil {
		hostOptions.StorageRemoval.Models = packing.modelStore()
		// The Storage page keeps model files in the download archive (m-2);
		// OA's pinned model sets came from open sources. Copies are admitted
		// as archive restore is.
		rights := inference.content.rights
		hostOptions.StorageRemoval.ArchiveKeep = packing.archiveKeeper(func(digest string) bool { return chosenKeeps.pins[digest] },
			func(ctx context.Context, peer *identity.Peer, actor storageservice.ArchiveActor) bool {
				_, ok := rights.archivePanel(ctx, peer, actor)
				return ok
			})
	}
	questions.useLogs(selfLogs)
	rightsState.useLogs(selfLogs)
	stopIntegrity := rightsState.watchIntegrity(ctx)
	defer stopIntegrity()
	questions.useTierFacts(inference.hosts(), inference.managedHost(), registries)
	// The protected Security-log path (logging LOG-N1, facade FAC-H2) exists
	// only beside a trusted machine-wide helper; elsewhere the denial stays
	// and the runtime log names the cause.
	protectedSources, protectedErr := composeProtected(options, questions, protected.OwnImage)
	if protectedErr != nil {
		report(protectedErr)
	}
	if protectedSources != nil {
		hostOptions.LogProtectedSources = protectedSources
	}
	rightsState.requireApplicationRoles()
	applications, applicationsEndpoint, appErr := composeApplications(ctx, options, rightsState, report)
	var applicationsHeld bool
	if appErr != nil && notReadYet(appErr) {
		if state, err := credentialsState(options); err == nil && state != "" {
			slog.Warn("applications: another program holds the app list at this start; apps and messages answer unavailable until it reads", "cause", appErr.Error())
			held = append(held, applicationsHeldStore(filepath.Join(state, "applications"), appErr))
			applicationsHeld, appErr = true, nil
		}
	}
	if appErr == nil && applications != nil {
		// Each record the directory set aside at its open, and from here
		// on, is one Activity line (records_set_aside.go).
		applications.directory.setAside.use(setAsideActivity(selfLogs, report))
		if err := applications.configureMessageAudit(selfLogs); err != nil {
			applications.Close()
			applications, appErr = nil, err
		}
	}
	if err := composeCollision("runtime applications:", appErr); err != nil {
		return err
	}
	if applications != nil {
		defer applications.Close()
		applications.messageNotices = questions
		applications.directory.chatActivities.askPerson(approvalAsksPerson(questions, applications.directory.now))
		configureMessageAccessNotices(ctx, questions, applications, report)
		if err := composeCollision("runtime native applications:", enableApplicationV3(ctx, applications, rightsState, questions, sink)); err != nil {
			return err
		}
		if rightsState.boxOwnApplies(applications.directory) {
			directory := applications.directory
			refresh := func(ctx context.Context, app string) bool { return rightsState.refreshBoxOwnFor(ctx, directory, app) }
			directory.boxOwnRefresh.Store(&refresh)
		}
		if err := rightsState.configureBoxOwn(ctx, applications.directory); err != nil {
			return err
		}
		closeBoxChats, err := listenRuntimeBoxChats(ctx, options, applications)
		if err := composeCollision("runtime box chats:", err); err != nil {
			return err
		}
		defer func() {
			if err := closeBoxChats(); err != nil {
				complain("runtime box chats cleanup:", err)
			}
		}()
		if runtime.GOOS == "windows" && applications.messages != nil {
			hostOptions.RightsActions = append(hostOptions.RightsActions, grants.ApplicationMessageRetainAction)
		}
		applications.startApplicationSessions()
		runtimeApplicationsComposed(options.stateDir, applications)
		if err := startGoesOn(ctx); err != nil {
			return err
		}
		// A held operator act is asked only while a presenter watches, read
		// as Setup requests read it (command-line-asks §5).
		if changes != nil {
			changes.presenter = applications.setup.watching
			changes.title = applications.directory.applicationDisplayTitleForProgram
		}
		if options.endpoint == "" && options.isolated == "" && options.endpointFor == nil && options.installedEndpointFor == nil {
			watchPresenterHeard(ctx, presenterHeardWithin, presenterClaimHeld, applications.setup.asked, logPresenterHeard)
		}
	}
	configureApplications(&hostOptions, applications, applicationsEndpoint)
	if applicationsHeld {
		if endpoint, err := runtimeApplicationsEndpoint(options); err == nil {
			hostOptions.Applications, hostOptions.ApplicationsEndpoint = heldApplications{}, endpoint
		}
	}
	if inference != nil {
		bindSetupCheck(applications, hostOptions.Router, hostOptions.ResourceTable, hostOptions.ResourceLeases, inference.operator, inference.providers)
		if questions != nil {
			questions.hostBindingOwner = inference.providers
		}
	}
	var registrationQuestions *selfRegisteredQuestions
	followDiscovery := func() {}
	if applications != nil {
		// A program that registered itself is asked about in the native
		// prompt (runtime_self_registered.go).
		var review *shippedProgramReview
		if inference != nil {
			review = inference.programReview
		}
		registrationQuestions = questions.keepSelfRegisteredWithProgramReview(ctx, applications.directory, review, true)
		defer review.stop()
		if inference != nil && inference.providers != nil && applications.v3 != nil {
			inference.providers.followReturnedProviderImages(ctx)
			inference.providers.readyRegistrationDirectory.Store(applications.directory)
			applications.directory.hostBindingOwner.Store(inference.providers)
			inference.providers.followInstallationDiscovery(ctx)
		}
		if applications.v3 != nil {
			applications.directory.afterDiscovery = applications.checkInstalledIntegrations
			applications.directory.connectionsOpened = applications.pageOpened
			applications.directory.integrationEvent = applications.connectionEvent
			// Discovery starts once the rights know the composed actions,
			// the apps the runtime starts receive its endpoint and that
			// endpoint listens: a helper the start check starts reaches it.
			followDiscovery = func() { applications.directory.followIntegrationDiscovery(ctx) }
		} else {
			slog.Warn("applications: integration discovery off: applications@3 is not attached")
		}
		// The download operator names each app by its directory title
		// [DL-O2].
		downloadTitles.Store(applications.directory)
	}
	stopApplicationsLogon := startApplicationsLogon(ctx, options, applications, reconcileRuntimeLogon, report)
	defer stopApplicationsLogon()
	composedActions := runtimeComposedActions(hostOptions)
	gateByRights(&hostOptions, rightsState.decider())
	hostOptions.LogApplicationHistoryPolicy.Person = rightsState.panelLogReads(hostOptions.LogHistoryPolicy)
	hostOptions.ConfigKeyEditPolicy = rightsState.panelOnlyConfigKeys()
	hostOptions.LogApplicationHistoryPolicy.RuntimeTargets = runtimeLogTargets(runtimeLogEmitter, report)
	var agentDirectory *applicationDirectory
	if applications != nil {
		agentDirectory = applications.directory
	}
	var providers *runtimeProviders
	if inference != nil {
		providers = inference.providers
	}
	if hostOptions.StorageInventoryPolicy != nil && agentDirectory != nil {
		hostOptions.StorageReportPolicy = ownRecipeDamageReports(agentDirectory, providers)
	}
	hostOptions.LogApplicationHistoryPolicy.Runtime = runtimeLogReads(agentDirectory, host.RuntimeLogReadFromRights(rightsState.decider()))
	hostOptions.LogKeepInfoMilestone = runtimeKeptMilestones(runtimeSetupMilestones(rightsState, signedSetupPanel), providers)
	if err := composeServingLog(&hostOptions, report); err != nil {
		return err
	}
	configureRuntimeTypedConfig(&hostOptions, applications, rightsState, options.out)
	configureRuntimeMessageStartSettings(applications, options)
	gateJobStanding(&hostOptions, rightsState)
	if err := rightsState.configureContext(ctx, &hostOptions, composedActions); err != nil {
		return err
	}
	if questions != nil && rightsState != nil && rightsState.policy != nil {
		// The configured rights state has its final epoch: the Book is
		// compared with it before anything can decide.
		questions.bindRetryMarks(ctx, agentDirectory)
		questions.openAfterRights(ctx, rightsState.policy, rightsState.policyOutage)
		defer questions.stopOpening()
	}
	if rightsState != nil && hostOptions.RightsPolicy != nil && inference != nil && inference.provenance != nil {
		borrow := &runtimeBorrow{rights: rightsState, providers: inference.providers}
		inference.provenance.borrow = borrow
		hostOptions.RightsEnforcer = borrow.enforcer(hostOptions.RightsEnforcer)
	}
	rightsWritesHeld := false
	if rightsState != nil && !rightsState.policyOutage {
		installErr := rightsState.installContext(ctx, hostOptions.RightsActions, installationRules(hostOptions, registries))
		if installErr != nil {
			complain("runtime rights:", installErr)
			rightsWritesHeld = rightsState.heldOnFile(installErr)
		}
		if err := rightsState.withdrawInstalledRemovalRules(hostOptions); err != nil {
			complain("runtime storage removal:", err)
		}
		if installErr == nil {
			if err := rightsState.withdrawInstalledDigestReads(hostOptions); err != nil {
				complain("runtime digest reads:", err)
			}
		}
		if applications != nil && applications.directory != nil && applications.messages != nil {
			if err := applications.directory.upgradeReceiverGrants(ctx, rightsState.permitReceiverOnUpgrade); err != nil {
				complain("runtime receiver names:", err)
			}
			// Start permits an earlier release stored are carried to the
			// receivers' current start resources before discovery runs.
			if err := applications.directory.translateStartPermits(ctx, rightsState, ""); err != nil {
				complain("runtime start permits:", err)
			}
			// Receiver names the installed integrations granted follow
			// their declarations as they stand now.
			rightsState.followIntegrationDeclarations(ctx, "")
		}
		if applications != nil && applications.directory != nil {
			names, err := applications.directory.registeredApplicationNames(ctx)
			if err != nil {
				complain("runtime application listing permissions:", err)
			} else if err := rightsState.permitRegisteredApplications(ctx, names); err != nil {
				complain("runtime application listing permissions:", err)
			}
		}
		// A declaration that names a card resource loads weights into it
		// itself, so its own program holds the resource; the operators' rules
		// are not its rules. This covers the installation's and a product's
		// declarations, already read once the runtime opens, and a provider
		// declared while the runtime is running gets the rule when its
		// declaration lands, not at the next start.
		// An inventory source's declaration names the stores it reads; its
		// own program provides them. The installation's local-stores
		// declaration reaches the runtime only this way.
		if inference != nil && inference.providers != nil {
			for _, written := range []func(){
				writeCardHoldRules(inference.operator, inference.providers),
				writeMemoryHoldRules(inference.operator, inference.providers),
				writeEnginePackageHoldRules(inference.operator, inference.providers),
				writeStoreRules(inference.operator, inference.providers),
				writeHostedApplyRules(ctx, inference.operator, inference.providers),
			} {
				written()
				inference.providers.watchDeclarations(written)
			}
		}
	}
	// Moved install rules are copied once the start permits are carried.
	rightsState.finishStartupCarry()
	// Catalogue lookup and receiving policy are configured above; the exact
	// action is registered before existing kept-provider grants are reconciled.
	if applications != nil && applications.directory != nil {
		if err := applications.directory.reconcileProviderConfigGrants(ctx); err != nil {
			report(fmt.Errorf("config provider key grants: %w", err))
		}
		// A kept integration's hold rules, written once its Keep lands, are
		// written again here for a Keep given before they existed.
		if hostOptions.ResourceLeases != nil {
			applications.directory.writeKeptHolds(ctx)
		}
	}
	if options.xpc {
		if err := xpcHostEndpoints(&hostOptions, options.defaultEndpoint); err != nil {
			return err
		}
	}
	applicationSet := applicationEnvironment(options, hostOptions)
	if applications != nil && applications.directory != nil {
		applications.directory.ownedApplicationSet.Store(&applicationSet)
	}
	if inference != nil && inference.providers != nil {
		inference.providers.setChildEnvironment(providerEnvironment(options, hostOptions))
	}
	// MachineControl is composed beside the native registry. Its explicit
	// receiving preparation owns paired listeners; startup creates no default.
	// Engine check's own runtime composes no pairing (architect ruling 48a.1).
	var pairing *runtimePairing
	if !options.engineCheck {
		pairing, err = composeRuntimePairing(ctx, options, questions, inference, sink, report, applications)
		if err != nil {
			report(fmt.Errorf("runtime pairing unavailable: %w", err))
		} else {
			defer pairing.Close()
		}
	}
	if err := startGoesOn(ctx); err != nil {
		return err
	}
	remoteListener, err := prepareRuntimeRemoteHost(ctx, options, rightsState, inference, sink, report)
	if err != nil {
		return err
	}
	if err := startGoesOn(ctx); err != nil {
		return err
	}
	runtimeListening(options.stateDir)
	runtime, err := host.Listen(hostOptions)
	if err != nil {
		return err
	}
	defer runtime.Close()
	// The permission list held while the start writes it leaves this run's
	// permissions incomplete; the run follows it as a list it could not read.
	if rightsState != nil && rightsState.unreadYet == nil {
		for _, err := range runtime.StartupErrors() {
			rightsWritesHeld = rightsWritesHeld || rightsState.heldOnFile(err)
		}
		if rightsWritesHeld {
			held = append(held, rightsHeldStore(rightsState.path, errors.New("another program held the permission list when the start wrote it")))
		}
	}
	if len(held) != 0 {
		defer followHeldStores(ctx, held, end)()
	}
	if inference != nil && inference.content != nil {
		servicesFor := runtime.StorageServicesFor
		inference.content.storageFor.Store(&servicesFor)
	}
	if applications != nil {
		// The Panel's offer reservation uses this host's Job owner (AL, AM).
		admit := offerAdmission(runtime.OfferDownload)
		applications.offerDownload.Store(&admit)
		if holder := credentials.holder; holder != nil {
			list := offerCredentialsOf(holder)
			applications.directory.offerCredentials.Store(&list)
		}
	}
	remoteFailure := make(chan error, 1)
	stopRemote, err := remoteListener.start(ctx, func(err error) {
		if errors.Is(err, errRemoteExposure) {
			report(err)
			return
		}
		remoteFailure <- err
		cancelRuntime()
	}, func(network, address string) (net.Listener, error) { return listenRuntimeRemote(ctx, network, address) })
	if err != nil {
		if !errors.Is(err, errRemoteExposure) {
			return err
		}
		report(err)
		stopRemote = func() {}
	}
	defer stopRemote()
	stopLegacy := serveLegacyCompatibility(ctx, options, report)
	defer stopLegacy()
	// Pending typed requests follow rights changes while the runtime serves;
	// deferred after runtime.Close, the stop runs first, so no settling pass
	// edits the Book once the asks host starts closing (ASK-A13).
	defer questions.followRights(ctx)()
	if err := ctx.Err(); err != nil {
		return err
	}
	// This runtime now owns its endpoints and serves nothing yet: the previous
	// runtime's pending system-access questions go before any request is
	// accepted (asks ASK-S1). A runtime that failed to bind returned above.
	if err := questions.withdrawStale(); err != nil {
		return err
	}
	// A Book that opens after the start's time is no longer compared once
	// the runtime closes.
	defer questions.stopOpening()
	if registrationQuestions != nil {
		registrationQuestions.programReview.attach(registrationQuestions)
		// The recorded questions are followed once the Book takes
		// questions: now, or when it opens later in this run.
		defer questions.whenOpen(ctx, registrationQuestions.resume)()
	}
	// Messages that wait for a permission without an open question are
	// asked about once, after the previous runtime's questions were settled
	// and the Book takes questions.
	if applications != nil {
		heldCtx, stopHeld := context.WithCancel(ctx)
		heldDone := make(chan struct{})
		go func() {
			defer close(heldDone)
			if questions.awaitOpening(heldCtx.Done()) == nil {
				applications.askHeldMessagesAtStart(heldCtx)
			}
		}()
		defer func() { stopHeld(); <-heldDone }()
	}
	if pairing != nil {
		if err := pairing.restoreNormal(); err != nil {
			report(err)
		}
	}
	retentionCtx, stopRetention := context.WithCancel(ctx)
	waitRetention := inference.serveInputRetention(retentionCtx, runtime.ConfigInvalidated)
	if fileSink, ok := sink.(*logstore.FileSink); ok {
		var onRightsChange func(func()) func()
		if rightsState != nil && rightsState.policy != nil {
			onRightsChange = rightsState.policy.OnChange
		}
		joinSettings := followRuntimeLogSettings(retentionCtx, options, fileSink, runtime.ConfigInvalidated, onRightsChange, report)
		joinLogs := fileSink.MaintainRetention(retentionCtx, func(err error) {
			runtimeHostLine("runtime: log retention: " + err.Error())
		})
		defer func() { stopRetention(); joinSettings(); joinLogs() }()
	}
	defer waitRetention()
	waitScrub := inference.serveContentScrub(retentionCtx)
	defer waitScrub()
	// A rule that expired while the machine slept is reported at the resume,
	// where Go's timers can run late (rights RIGHTS-R23).
	waitResume := followResume(retentionCtx, credentials.runtimeRights.expireDue)
	defer waitResume()
	// Finished downloads' files are collected after work ends and once a day:
	// expired linked results with no other name left, the partials of
	// failed or cancelled work, and then the journals of finished work. The
	// host closes after this pass loop has stopped.
	waitTmp := serveRuntimeJobTmp(retentionCtx, options, runtime, sink, report)
	defer waitTmp()
	// Expired message records, their lock files and killed writers' staged
	// files are collected daily under tmp_max_retention.
	waitRecords := serveRuntimeRecordRetention(retentionCtx, options, applications, sink, report)
	defer waitRecords()
	if packing != nil {
		var apps *applicationV3Gateway
		if applications != nil {
			apps = applications.v3
		}
		waitPacking := packing.serve(retentionCtx, runtimePackingSetup(options, inference, credentials.runtimeRights, apps, questions))
		defer waitPacking()
	}
	defer stopRetention()
	if options.isolated != "" {
		describeIsolated(os.Stderr, options)
	}
	stopProtected := protectedSources.serve(ctx, report)
	defer stopProtected()
	// Adoption can give a declaration its canonical generation and a new
	// binding ID. It completes, and the router reads the adopted hosts,
	// before the runtime reports ready, so no early request carries the
	// replaced binding. It follows withdrawStale: questions it opens stay.
	var hostBindingsReady <-chan struct{}
	var startupProviders *runtimeProviders
	if inference != nil {
		startupProviders = inference.providers
		var adoptErr error
		hostBindingsReady, adoptErr = startupProviders.adoptHostsBeforeReady(ctx, report)
		if adoptErr != nil {
			return adoptErr
		}
	}
	// Discovery starts once the endpoint listens and startup adoption of
	// the host permissions is over: the start check it runs reaches the
	// registration store, which refuses while adoption runs.
	followDiscovery()
	registrationQuestions.resumeProgramRemovalsAfter(startupProviders.hostRightsReadyAfter(hostBindingsReady), startupProviders.startupHostViewLive)
	if ready != nil {
		address := ""
		if inference != nil {
			address = inference.gateway.boundAddress()
		}
		if err := ready(address); err != nil {
			return err
		}
	}
	if downloadArchive != nil {
		defer downloadArchive.startWorkers(ctx, runtime.ConfigInvalidated, accountArchive)()
	}
	// The runtime's own revocation is fetched once it serves, off every
	// caller's path.
	startOwnRevocationCheck()
	{
		// The ready signal goes out on the channel of the endpoint this
		// runtime serves.
		endpoint, err := readyEndpoint(options)
		if err != nil {
			report(fmt.Errorf("runtime readiness notification: %w", err))
		} else {
			// Publication is a wake hint. A busy marker cannot delay service.
			// A change of the registration enrollments publishes it again,
			// so parked chats of an app turned on meanwhile admit again.
			// The start removes the ready files of endpoints whose runtime
			// ended; the installed endpoint's and its own stay.
			installed := installedReadyEndpoint()
			if removed, err := readyhint.RemoveEndedRuntimeReady(ctx, endpoint, installed); err != nil {
				slog.Warn("runtime: ready files of ended runtimes stay", "removed", removed, "err", err)
			} else if removed > 0 {
				slog.Info("runtime: removed the ready files of ended runtimes", "removed", removed)
			}
			stopPublication := publishRuntimeReady(ctx, endpoint, agentDirectory, report)
			defer func() {
				stopPublication()
				// A runtime that ends removes its own endpoint's ready file;
				// the installed runtime keeps its own.
				if endpoint == installed || options.endpoint == "" && options.stateDir == "" {
					return
				}
				if err := readyhint.RetireRuntimeReady(context.WithoutCancel(ctx), endpoint); err != nil {
					slog.Warn("runtime: this runtime's ready file stays", "err", err)
				}
			}()
		}
	}
	err = runtime.Serve(ctx)
	select {
	case failure := <-remoteFailure:
		return failure
	default:
		return err
	}
}

// installedReadyEndpoint is the installed runtime's endpoint, or "" where
// this process may not name it, as in a test.
func installedReadyEndpoint() string {
	endpoint, err := bootstrap.Endpoint("runtime-v1")
	if err != nil {
		return ""
	}
	return endpoint
}

// readyEndpoint is the runtime endpoint this runtime serves: the one it was
// given, else its default.
func readyEndpoint(options runtimeFlags) (string, error) {
	if options.endpoint != "" {
		return options.endpoint, nil
	}
	return options.defaultEndpoint("runtime-v1")
}

// isolatedConfigStore selects the configuration file an isolated runtime
// reads and edits, under its own state directory instead of the installed
// runtime's config.UserPath(). An empty state directory keeps the installed
// runtime's own user configuration store, which is the intended shared
// behavior for a runtime that was not given --state-dir.
func isolatedConfigStore(stateDir string) (casapi.Store, string) {
	if stateDir == "" {
		return nil, ""
	}
	return casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, filepath.Join(stateDir, "config", "config.json")
}

// managedJobRoot is the managed job store the runtime opens for a state
// directory; an empty state selects the current user's runtime-v1 directory.
func managedJobRoot(state string) (string, error) {
	return managedJobRootFrom(state, func() (string, error) {
		return oasetup.RuntimeStateDir(runtime.GOOS, os.Getenv, os.UserHomeDir)
	}, func() string { return modelplace.DefaultJobStore(os.Getenv) })
}

func managedJobRootFrom(state string, stateDirectory func() (string, error), defaultStore func() string) (string, error) {
	if state == "" {
		var err error
		if state, err = stateDirectory(); err != nil {
			return "", err
		}
		if root := defaultStore(); root != "" {
			return root, nil
		}
	}
	if !filepath.IsAbs(state) {
		return "", fmt.Errorf("runtime: absolute state directory required")
	}
	return modelplace.JobStoreIn(state), nil
}

// managedJobExecutor is used by storage inspection and migration commands.
// It remains read-only and does not pin a runtime provider selection.
func managedJobExecutor(root string, onError func(error)) (acceptanceprovider.Executor, error) {
	profile, owned, err := acceptanceprovider.RecordedExecutionProfile(root)
	if err != nil {
		return nil, err
	}
	execution := downloadserve.HTTPExecution{OnError: onError}
	if owned && profile == downloadserve.LegacySinkProfile {
		return downloadserve.LegacySinkExecution{HTTPExecution: execution}, nil
	}
	return execution, nil
}

// Durable work survives user cache cleanup; config.DataDirFor owns the
// per-user data folder and modelplace.RuntimeStateFor the runtime's folder
// in it, beside its job store.
func defaultRuntimeStateDir() (string, error) {
	return oasetup.RuntimeStateDir(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

// runtimeLogPath resolves only metadata; selecting a guard must not open a log.
func runtimeLogPath(path string) (string, error) {
	if path == "" {
		return logservice.DefaultRecordsPath()
	}
	return path, nil
}

// runtimeLogKeep reads --log-keep. The default is WARN (design §3.2): lower
// levels stay in the memory ring, which reader@2 ReadMemory serves to the
// Panel, follow and applications (LOG-P11, ruling A3).
func runtimeLogKeep(name string) (*logstore.Level, error) {
	levels := map[string]logstore.Level{"debug": logstore.LevelDebug, "info": logstore.LevelInfo, "warn": logstore.LevelWarn, "error": logstore.LevelError}
	if name == "" {
		name = "warn"
	}
	level, ok := levels[strings.ToLower(name)]
	if !ok {
		return nil, fmt.Errorf("runtime: --log-keep takes debug, info, warn or error")
	}
	return &level, nil
}

func runtimeLogSink(path string) (logstore.Sink, io.Closer, error) {
	keep, _ := runtimeLogKeep("")
	return runtimeKeptLogSink(path, keep)
}

func runtimeKeptLogSink(path string, keep *logstore.Level) (logstore.Sink, io.Closer, error) {
	path, err := runtimeLogPath(path)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, nil, err
	}
	// The runtime's store is tiered: applications' records enter a memory
	// ring and reach the disk by policy, compressed and batched.
	sink, err := logstore.OpenDefaultTieredFileSink(path, logstore.TierPolicy{KeepLevel: keep, Report: func(err error) {
		runtimeHostLine("runtime: log store: " + err.Error())
	}})
	if err != nil {
		return nil, nil, err
	}
	return sink, sink, nil
}

// modelResolvers are the download sources the runtime registers for model
// lookup; formats answers the formats installed engine packages read.
func modelResolvers(formats func() []string) []model.Resolver {
	return []model.Resolver{model.HF{Formats: formats}, model.Ollama{}}
}

// downloadRegistryNames are the names of the registered download sources.
func downloadRegistryNames() []string {
	var names []string
	for _, r := range modelResolvers(nil) {
		names = append(names, r.Registry())
	}
	return names
}

// publishRuntimeReady publishes this runtime's ready signal on endpoint, and
// again after each change of d's registration enrollments, until ctx ends or
// stop is called. The wake is in place before the first publication: a
// change made while it goes out publishes once more. d may be nil.
func publishRuntimeReady(ctx context.Context, endpoint string, d *applicationDirectory, report func(error)) (stop func()) {
	publication, cancel := context.WithCancel(ctx)
	published := make(chan struct{})
	again := make(chan struct{}, 1)
	wake := func() {
		select {
		case again <- struct{}{}:
		default:
		}
	}
	if d != nil {
		d.enrollmentsChanged.Store(&wake)
	}
	go func() {
		defer close(published)
		for {
			if err := readyhint.PublishRuntimeReady(publication, endpoint); err != nil && publication.Err() == nil {
				report(fmt.Errorf("runtime readiness notification: %w", err))
			}
			select {
			case <-again:
			case <-publication.Done():
				return
			}
		}
	}()
	return func() {
		cancel()
		<-published
		if d != nil {
			d.enrollmentsChanged.CompareAndSwap(&wake, nil)
		}
	}
}
