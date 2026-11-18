package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go-core/redact"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Hosting a model is one registry declaration of role provider: the model host
// serves abstraction.inference/chat@1 on its own OA endpoint with an explicit
// allowlist, and the runtime mediates to it like any other native inference
// provider (facade CONTRACT.md FAC-R8). The declaration carries the engine path
// and the objects, so what the provider loads is decided here and never by the
// provider looking around the machine.
const (
	// modelHostName is the declaration, the router host and the provider
	// identity a hosted model is listed under (product.ModelHost, llama.cpp).
	modelHostName = product.ModelHost
	// modelHostProgram is the provider's program, installed beside the
	// runtime's own operator programs.
	// leaves with modelhostd (S7)
	modelHostProgram = "modelhostd"
	// modelHostEmbed is the embedding profile this provider publishes when the
	// engine was started with embeddings.
	modelHostEmbed = "abstraction.inference/embed@1"
	// residencyProgram is model residency (oa:residency, provider kit
	// KIT-MR1), the model host's lender, installed beside modelhostd by the
	// ModelHost feature.
	residencyProgram = "residencyd"
	// residencyEndpoint is the per-account endpoint residencyd serves
	// abstraction.storage/loan@1 on (KIT-MR1).
	residencyEndpoint = "residency"
)

// modelHostArgument names the flags a declaration carries, so reading a
// declaration back gives the same command a person typed.
const (
	argEndpoint       = "--endpoint"
	argConfig         = "--config"
	argEngine         = "--engine"
	argModel          = "--model"
	argModelContent   = "--model-content"
	argResource       = "--resource-endpoint"
	argHold           = "--resource"
	argIdle           = "--idle"
	argEmbed          = "--embeddings"
	argEngineArg      = "--engine-arg"
	argRuntimeProgram = "--runtime-program"
	argState          = "--state"
	// argModelStore names the model store residencyd keeps its span records
	// in (residencyd serve --model-store PATH): the starting runtime's own.
	argModelStore     = "--model-store"
	argVideoModel     = "--video-model"
	argVideoKind      = "--video-kind"
	argVideoEngine    = "--video-engine"
	argVideoEngineArg = "--video-engine-arg"
	// argResidency names the lender modelhostd borrows model memory from
	// (modelhostd serve --residency NAME).
	argResidency = "--residency"
	// argKeyWrap names the credentials service that wraps the persisted
	// prompt cache's data keys (modelhostd serve --key-wrap NAME;
	// credentials CRED-W1). keyWrapEndpoint is the runtime's credentials
	// endpoint name; modelhostd reads the starting runtime's own instance of
	// it from credentialsEndpointVar.
	argKeyWrap      = "--key-wrap"
	keyWrapEndpoint = "credentials-v1"
)

// videoKindWord is the shape of a --video-kind value: a word the core passes
// to the provider program unread.
var videoKindWord = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// videoKindOf is the video kind a line writes: the one it was given or
// carried, else the kind an earlier model host line wrote (moved_options.json
// line_defaults).
func (m hostMedia) videoKindOf() string {
	if m.videoKind != "" {
		return m.videoKind
	}
	return moved.LineDefaults[argVideoKind]
}

// hostMedia is the sd-server video this command sets beside the chat models
// (modelhost README "Video").
type hostMedia struct {
	// videoModel is the video model set served for profile video; empty
	// serves no video.
	videoModel  string
	videoEngine string
	// videoKind is the provider's word for the engine the video runs on,
	// passed to the provider as its --video-kind; empty is the line default.
	videoKind string
	// engineArgs are sd-server's extra arguments (modelhostd serve
	// --video-engine-arg), which a hand-made declaration may carry.
	engineArgs []string
}

// hostVideo reports a video the model host serves.
func (m hostMedia) hostVideo() bool { return m.videoModel != "" }

// hostedModel is one entry of the allowlist as the declaration spells it.
type hostedModel struct {
	Name    string `json:"name"`
	Store   string `json:"store"`
	Object  string `json:"object"`
	Content string `json:"content,omitempty"`
}

func (m hostedModel) argument() string { return m.Name + "=" + m.Store + "/" + m.Object }

// hostSettings is everything a declaration of the model host carries besides
// its models: read from an existing declaration, then overridden by the flags
// this command was given.
type hostSettings struct {
	program  string
	endpoint string
	engine   string
	resource string
	idle     string
	embed    bool
	extra    []string
	// configs are the store configurations modelhostd reads beside the
	// stores it finds itself (modelhostd serve --config, repeated): each
	// one an inventory source's own --config whose store holds a hosted
	// model, so the provider resolves an object in a store only that
	// source's configuration names, such as Setup's model folder.
	configs []string
	// state is the model host's private state folder, where engine install
	// wrote the engine folder's record; empty is the provider's default.
	state string
	// modelStore is the starting runtime's model store, where residencyd
	// keeps its span records; empty is residencyd's default.
	modelStore string
	// media is the sd-server video the provider also serves.
	media hostMedia
	// card is the number of the card the engines load into; empty is 0. The
	// serve line carries it as --resource card:N, the declaration as the
	// resource card:N: one value.
	card        string
	invalidHold string
	// passthrough are serve arguments a declaration carried that this
	// command does not set itself, such as a hand-made declaration's
	// --video-ready; they are kept as they were.
	passthrough []string
	// declared is what an existing declaration said that this command does
	// not decide; a hand-made declaration keeps it.
	declared declaredFields
	// dropped are an engine package's words a model host serve line still
	// carried; modelhostd refuses them, and the next declaration leaves them
	// out with one log line.
	dropped []string
}

// declaredFields are the parts of an existing model host declaration this
// command keeps as they were: its activation (an attach declaration stays
// attach), transport, guarantees, resources other than card and profile (a
// store:* resource among them) and the contracts, profiles and scoped models
// this command does not manage. A declaration written first takes defaults.
type declaredFields struct {
	present    bool
	activation wire.Activation
	transport  wire.DeclarationTransport
	guarantees []string
	resources  []string
	contracts  []string
	models     []string
	extensions []wire.DeclarationExtension
	remotePin  string
}

// hostContracts are the contracts this command declares for the model host
// from its settings; image@1 among them is the one an older declaration
// carried.
var hostContracts = []string{inference.Contract, modelHostEmbed, inference.PreloadContract, inference.VideoContract, inference.ImageContract}

// nativeProviderLimit is why this platform runs no native provider, or ""
// where it runs them. A macOS socket endpoint cannot carry the Program proof a
// provider requires of the runtime; the macOS package ships no model host.
var nativeProviderLimit = nativeProviderLimitOn(runtime.GOOS)

func nativeProviderLimitOn(goos string) string {
	if goos == "darwin" {
		return "native providers are not available on macOS: their caller check needs an XPC endpoint"
	}
	return ""
}

func modelsHostCommand(command string, args []string, output, diagnostics io.Writer) error {
	return modelsHostCommandOn(runtime.GOOS, command, args, output, diagnostics)
}

// The platform choice governs CLI availability. Engine checks and declarations
// still use the host operating system.
func modelsHostCommandOn(goos, command string, args []string, output, diagnostics io.Writer) error {
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, modelsUsage)
		return err
	}
	// Declaring a hosted model names a provider this platform cannot start;
	// listing and removing what an earlier version declared still work.
	if command == "models host" && nativeProviderLimit != "" {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %s", command, nativeProviderLimit)}
	}
	if moved := movedOption(args); moved != "" {
		return movedOptionMistake(diagnostics, command, moved)
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	var options serviceOptions
	options.bind(flags)
	engine := flags.String("engine", "", "the engine path an earlier model host line named; the provider serves the engine of its own package")
	program := flags.String("program", "", "the model host provider's program")
	providerEndpointName := flags.String("provider-endpoint", "", "the provider's own OA endpoint name; the declaration's own, else modelhost")
	resourceEndpoint := flags.String("resource-endpoint", "", "where abstraction.resource/leases@1 answers")
	as := flags.String("as", "", "the name callers ask for; the store's own name by default")
	contentPin := flags.String("content", "", "the reviewed catalogue SHA-256 for this downloaded object")
	idle := flags.Duration("idle", 0, "unload a model nothing has asked for")
	embeddings := flags.Bool("embeddings", false, "start the engine with embeddings and publish embed@1")
	var engineArgs repeated
	flags.Var(&engineArgs, "engine-arg", "one extra argument for the engine")
	stateDir := flags.String("state", "", "the model host's state folder, where engine install recorded the engine")
	videoModel := flags.String("video-model", "", "the video model set the model host serves")
	videoKind := flags.String("video-kind", "", "the provider's word for the engine the video runs on")
	videoEngine := flags.String("video-engine", "", "absolute path of the sd-server engine install staged")
	getVideo := flags.Bool("get", false, "download the installed engine package's video model files through download jobs")
	credential := flags.String("credential", "", "a registered Hugging Face credential for gated video files")
	card := flags.String("card", "", "the card the engines load into")
	engineID := flags.String("engine-id", "", "the engine ID of the installed engine package that hosts the model")
	planOnly := flags.Bool("plan", false, "print the registry edits this command would make, as JSON, and write nothing")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, command, modelsUsage, args, err)
	}
	contentGiven := false
	flags.Visit(func(f *flag.Flag) { contentGiven = contentGiven || f.Name == "content" })
	if contentGiven && *contentPin == "" {
		return flagMistake(diagnostics, command, modelsUsage, "--content requires a reviewed catalogue SHA-256")
	}
	if *getVideo && (*videoModel == "" || *videoEngine != "" || *videoKind != "") {
		return flagMistake(diagnostics, command, modelsUsage, "--get takes --video-model SET of an installed engine package, and no --video-kind or --video-engine")
	}
	if *credential != "" && (!*getVideo || !validCredentialName(*credential)) {
		return flagMistake(diagnostics, command, modelsUsage, "--credential names a registered credential and goes with --get")
	}
	mediaFlags := *videoModel != "" || *videoKind != "" || *videoEngine != ""
	if contentGiven && (command != "models host" || len(positional) != 1) {
		return flagMistake(diagnostics, command, modelsUsage, "--content requires one models host object")
	}
	if *planOnly && command == "models hosts" {
		return flagMistake(diagnostics, command, modelsUsage, "--plan goes with models host and models unhost")
	}
	switch {
	case command == "models hosts":
		if len(positional) != 0 {
			return flagMistake(diagnostics, command, modelsUsage, "takes no arguments")
		}
	case command == "models host" && len(positional) == 0 && mediaFlags:
		// Only the video and image engine is set.
	case command == "models host" && len(positional) == 0 && *engine != "":
		// The hosted models are declared again with this engine: Setup's
		// start duty does this after an upgrade changed the pin.
	case len(positional) != 1:
		if command == "models host" {
			return flagMistake(diagnostics, command, modelsUsage, "name exactly one object, as <store>/<id>, or set --engine or --video-model")
		}
		return flagMistake(diagnostics, command, modelsUsage, "name exactly one object, as <store>/<id>")
	}
	if options.budget < 0 {
		return flagMistake(diagnostics, command, modelsUsage, "--timeout must not be negative")
	}
	if digestModelName.MatchString(*as) {
		return flagMistake(diagnostics, command, modelsUsage, "--as names the model plainly, never by a file digest")
	}
	// The program is run to prove the engine and named in the declaration;
	// a bare name would be looked up on PATH.
	if *program != "" && !filepath.IsAbs(*program) {
		return flagMistake(diagnostics, command, modelsUsage, "--program must be an absolute path")
	}
	if *stateDir != "" && !filepath.IsAbs(*stateDir) {
		return flagMistake(diagnostics, command, modelsUsage, "--state must be an absolute path")
	}
	if *videoKind != "" && !videoKindWord.MatchString(*videoKind) {
		return flagMistake(diagnostics, command, modelsUsage, "--video-kind is one lowercase word")
	}
	if *card != "" {
		if !validHostCardNumber(*card) {
			return flagMistake(diagnostics, command, modelsUsage, "--card is a card number: 0, 1, ...")
		}
	}
	if *videoEngine != "" && !filepath.IsAbs(*videoEngine) {
		return flagMistake(diagnostics, command, modelsUsage, "--video-engine must be an absolute path")
	}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, command, modelsUsage)
	if err != nil {
		return err
	}
	if *getVideo {
		return getVideoSet(w, command, source, machine, *videoModel, *credential, output)
	}
	call, done := w.call()
	registry, err := machine.ResolveRegistryV2(call, client.Requirements{})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	call, done = w.call()
	typedRegistry, err := machine.ResolveRegistryV3(call, client.Requirements{})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	if !mediaFlags {
		// The installed engine package's registration holds the person's
		// models; its own declaration starts its engine. A model host line an
		// earlier version wrote stays as it is until the package takes it
		// over, and these words no longer edit it.
		if ownProgram := hostProgramWords(*engine, *program, *stateDir); len(ownProgram) > 0 {
			return flagMistake(diagnostics, command, modelsUsage, strings.Join(ownProgram, ", ")+
				" named the model host program and engine an earlier version started; the installed engine package now starts its own. Leave them out, and pass engine words with --engine-arg")
		}
		if len(engineArgs) > 0 && command != "models host" {
			return flagMistake(diagnostics, command, modelsUsage, "--engine-arg goes with models host")
		}
		// With --plan the package edit is printed for the Panel to write.
		var packageEditor providerRegistrationEditor = registryV3Editor{typedRegistry}
		packageOutput := output
		var packagePlan *modelHostPlan
		if *planOnly {
			packagePlan = &modelHostPlan{Steps: []modelHostPlanStep{}}
			packageEditor, packageOutput = modelHostPlanTyped{registryV3Editor{typedRegistry}, packagePlan}, io.Discard
		}
		planned := func(err error) error {
			if packagePlan == nil {
				return err
			}
			return packagePlan.write(err, output)
		}
		call, done = w.call()
		records, err := readAllRegistrations(call, registryV3Editor{typedRegistry})
		done()
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		switch {
		case command == "models host":
			store, id, ok := strings.Cut(positional[0], "/")
			if !ok || store == "" || id == "" {
				return flagMistake(diagnostics, command, modelsUsage, "name the object as <store>/<id>, the way the inventory names it")
			}
			// The recipe binds the manifest id the catalogue lists, so a file
			// name or locator keeps its alias through the inventory's
			// refreshes. An object the catalogue does not list yet is
			// recorded as named.
			name, given := *as, id
			found, object, _, err := lookupHostedObject(w, options, diagnostics, command, store, id)
			if errors.Is(err, errAmbiguousObject) {
				return err
			}
			if err == nil && object != "" {
				id = object
				if name == "" {
					name = found
				}
			} else if err != nil {
				slog.Info("models host: the catalogue could not be read; the object is recorded as named", "command", command, "store", store, "error", err)
			}
			if name == "" {
				name = id
			}
			if digestModelName.MatchString(name) {
				return flagMistake(diagnostics, command, modelsUsage, "the model would be listed by a file digest; name it with --as")
			}
			call, done = w.call()
			defer done()
			// The file name the person gave states the format when the
			// manifest id does not.
			format := formatOfName(given)
			if format == "" {
				format = addedObjectFormat(call, func(ctx context.Context) (storeLister, error) {
					inventory, err := machine.ResolveStorageInventory(ctx, client.Requirements{})
					if err != nil {
						return nil, err
					}
					return inventory.WithContext(ctx), nil
				}, store, id)
			}
			req := packageHostRequest{command: command, engineID: *engineID, name: name, store: store, object: id, content: *contentPin, format: format, engineArgs: engineArgs}
			// The runtime's own pass may write the package between this
			// read and the edit; the edit is made again on a fresh read.
			for attempt := 1; ; attempt++ {
				err := hostInPackage(call, packageEditor, records, req, packageOutput, diagnostics)
				if !errors.Is(err, errPackageRevision) || attempt == packageEditAttempts {
					return planned(err)
				}
				slog.Info("models host: the package changed while the edit was made; reading it again", "attempt", attempt)
				if records, err = readAllRegistrations(call, registryV3Editor{typedRegistry}); err != nil {
					return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
				}
			}
		case command == "models unhost":
			store, id, ok := strings.Cut(positional[0], "/")
			if ok && store != "" && id != "" {
				call, done = w.call()
				handled, err := unhostFromPackage(call, packageEditor, records, command, store, id, packageOutput)
				done()
				if handled {
					return planned(err)
				}
				// A model hosted by its file name is recorded by the manifest id
				// the catalogue lists for it.
				_, object, _, err := lookupHostedObject(w, options, diagnostics, command, store, id)
				if errors.Is(err, errAmbiguousObject) {
					return err
				}
				if err == nil && object != "" && object != id {
					call, done = w.call()
					handled, err := unhostFromPackage(call, packageEditor, records, command, store, object, packageOutput)
					done()
					if handled {
						return planned(err)
					}
				}
			}
			if !ok || store == "" || id == "" {
				return flagMistake(diagnostics, command, modelsUsage, "name the object as <store>/<id>, the way the inventory names it")
			}
			call, done = w.call()
			legacy := legacyHostHolds(call, registry, store, id)
			done()
			if !legacy {
				return refusal(command, "unknown", store+"/"+id+" is not hosted")
			}
			// Only the model host line an earlier version wrote holds the
			// model: it leaves that line, whose other models and words stay.
		case command == "models hosts":
			call, done = w.call()
			hosted := packageHosted(call, records)
			done()
			if len(hosted) > 0 {
				if options.asJSON {
					return writeJSON(output, hosted)
				}
				return printHosted(output, hostSettings{}, hosted)
			}
		}
	}
	// run reads the declarations and writes the model host's one
	// declaration from them: the video set an earlier line serves, and the
	// models it lists. A registry that changed in between answers
	// conflict before anything was withdrawn; run then reads again once.
	run := func() error {
		var legacyEditor modelHostRegistryEditor = registryV2Editor{registry}
		var typedEditor providerRegistrationEditor = registryV3Editor{typedRegistry}
		var plan *modelHostPlan
		if *planOnly {
			// The Panel declares what this command plans, through its own
			// registry client (A-SEC6 declarer ruling, FAC-R9).
			plan = &modelHostPlan{Steps: []modelHostPlanStep{}}
			legacyEditor, typedEditor = modelHostPlanLegacy{plan}, modelHostPlanTyped{registryV3Editor{typedRegistry}, plan}
		}
		call, done = w.call()
		writer, snapshotErr := newModelHostRegistryWriter(call, legacyEditor, typedEditor)
		done()
		if snapshotErr != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: snapshotErr}
		}
		call, done = w.call()
		page, err := registry.WithContext(call).DeclarationsPinned()
		list := wire.DeclarationList{Outcome: page.Outcome, Revision: page.Revision}
		for _, entry := range page.Declarations {
			list.Declarations = append(list.Declarations, entry.State)
		}
		done()
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		if list.Outcome != wire.DeclarationListOutcomePage {
			return refusal(command, list.Outcome.String(), "")
		}
		settings, models := readHostDeclaration(list)
		for _, entry := range page.Declarations {
			if entry.State.Declaration.Name == modelHostName {
				settings.declared.extensions = slices.Clone(entry.SupportedExtensions)
				settings.declared.remotePin = entry.RemoteServerKeySHA256
			}
		}

		if plan != nil {
			// An earlier runtime answers no standing; every declaration then
			// reads as third_party and must match the shipped defaults.
			call, done = w.call()
			standings, _ := registry.WithContext(call).Standings()
			done()
			for _, entry := range page.Declarations {
				name := entry.State.Declaration.Name
				if (name == modelHostName || name == residencyName) && plannedFromAnotherProgram(entry.State, appservice.ShippedDeclaration(standings.Standings, entry.State.Declaration)) {
					return refusal(command, "forbidden", name+" was declared by another program; Setup replaces it explicitly")
				}
			}
		}

		if command == "models hosts" {
			if options.asJSON {
				return writeJSON(output, models)
			}
			return printHosted(output, settings, models)
		}

		if command == "models unhost" {
			store, id, ok := strings.Cut(positional[0], "/")
			if !ok || store == "" || id == "" {
				return flagMistake(diagnostics, command, modelsUsage, "name the object as <store>/<id>, the way the inventory names it")
			}
			count := len(models)
			kept := slices.DeleteFunc(models, func(m hostedModel) bool { return m.Store == store && m.Object == id })
			if len(kept) == count {
				// The declaration binds the manifest id; a file name or
				// locator the person hosted the object by names the same
				// object through the inventory. An object the inventory
				// cannot resolve stays "not hosted" below.
				_, object, _, err := lookupHostedObject(w, options, diagnostics, command, store, id)
				if errors.Is(err, errAmbiguousObject) {
					return err
				}
				if err == nil && object != "" {
					kept = slices.DeleteFunc(kept, func(m hostedModel) bool { return m.Store == store && m.Object == object })
				}
			}
			if len(kept) == count {
				return refusal(command, "unknown", store+"/"+id+" is not hosted")
			}
			// The last model with no sd-server video withdraws the model host.
			if plan != nil {
				return plan.write(declareHost(w, writer, list, settings, kept, command, io.Discard, true, ""), output)
			}
			return declareHost(w, writer, list, settings, kept, command, output, options.asJSON,
				fmt.Sprintf("unhosted %s/%s", store, id))
		}
		if len(positional) == 0 && !mediaFlags && len(models) == 0 {
			return refusal(command, "unknown_object", "no model is hosted; name one as <store>/<id>")
		}

		// The declaration names a lease endpoint only when the person passes
		// one. An earlier one that names this runtime's own is recognized by
		// asking the runtime where it serves leases@1, and dropped.
		runtimeLease := ""
		if *resourceEndpoint == "" && settings.resource != "" {
			call, done = w.call()
			//unchecked: a runtime that cannot answer leaves only the derived endpoints to compare against
			runtimeLease, _ = runtimeLeaseEndpoint(call, machine)
			done()
		}
		settings = settings.with(*program, *providerEndpointName, *engine, *resourceEndpoint, *idle, *embeddings, engineArgs, options.endpoint, runtimeLease)
		if *stateDir != "" {
			settings.state = *stateDir
		}
		if *card != "" {
			settings.card, settings.invalidHold = *card, ""
		}
		var said []string
		if mediaFlags {
			media, mistake := settings.media.with(*videoModel, *videoKind, *videoEngine)
			if mistake != "" {
				return flagMistake(diagnostics, command, modelsUsage, mistake)
			}
			settings.media = media
		}
		if settings.program == "" && (len(positional) == 1 || len(models) > 0 || settings.media.hostVideo()) {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: no %s beside this command; pass --program", command, modelHostProgram)}
		}
		if mediaFlags {
			if err := proveVideoEngine(command, settings, diagnostics); err != nil {
				return err
			}
			if settings.media.hostVideo() {
				said = append(said, "serving video "+settings.media.videoModel+" on "+settings.media.videoKindOf())
			}
		}
		if len(settings.dropped) > 0 {
			slog.Warn("models host: the model host's declaration drops words its provider refuses; set them with the engine package's own command", "flags", strings.Join(droppedFlagNames(settings.dropped), " "), "command", movedCommand(settings.dropped))
		}

		if len(positional) == 1 {
			store, id, ok := strings.Cut(positional[0], "/")
			if !ok || store == "" || id == "" {
				return flagMistake(diagnostics, command, modelsUsage, "name the object as <store>/<id>, the way the inventory names it")
			}
			// The name callers ask for is the store's own name for the content, so
			// the router's family and the inventory's held_in are the same model
			// (abstraction-model CONTRACT.md MODEL-C2).
			found, object, digest, err := lookupHostedObject(w, options, diagnostics, command, store, id)
			if err != nil {
				var exit *oasetup.ExitError
				if errors.As(err, &exit) {
					return err
				}
				return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			if found == "" {
				return refusal(command, "unknown_object", "no store called "+store+" holds "+id)
			}
			// The declaration binds the manifest id the inventory lists, so
			// the reconciler finds the object still held and the catalogue
			// projection joins the alias to it; an object named by a file
			// name or locator would read as gone and lose its alias.
			given := id
			id = object
			pin := ""
			for _, prior := range models {
				if prior.Store == store && (prior.Object == id || prior.Object == given) {
					pin = prior.Content
				}
			}
			if contentGiven {
				var err error
				call, done := w.call()
				pin, err = catalogueContent(call, nil, *contentPin, digest)
				done()
				if err != nil {
					return flagMistake(diagnostics, command, modelsUsage, err.Error())
				}
			}
			name := *as
			if name == "" {
				name = found
			}
			// A hosted name is what every client lists the model by; a file
			// digest is no name for a person (owner, 2026-11-01).
			if digestModelName.MatchString(name) {
				return flagMistake(diagnostics, command, modelsUsage, "the model would be listed by a file digest; name it with --as")
			}
			models = slices.DeleteFunc(models, func(m hostedModel) bool {
				return (m.Store == store && (m.Object == id || m.Object == given)) || m.Name == name
			})
			models = append(models, hostedModel{Name: name, Store: store, Object: id, Content: pin})
			sort.Slice(models, func(i, j int) bool { return models[i].Name < models[j].Name })
			said = append([]string{fmt.Sprintf("hosting %s/%s as %s", store, given, name)}, said...)
		}
		if plan != nil {
			return plan.write(declareHost(w, writer, list, settings, models, command, io.Discard, true, ""), output)
		}
		return declareHost(w, writer, list, settings, models, command, output, options.asJSON, strings.Join(said, "; "))
	}
	return retryHostConflict(run)
}

// A conflict before the first write reruns the existing read/prepare path once.
func retryHostConflict(run func() error) error {
	err := run()
	var conflict *hostConflict
	if errors.As(err, &conflict) {
		err = run()
	}
	if errors.As(err, &conflict) {
		return conflict.err
	}
	return err
}

// with applies this command's video flags over what the declaration already
// carried. The mistake is a configuration that cannot run.
func (m hostMedia) with(videoModel, videoKind, videoEngine string) (hostMedia, string) {
	if videoModel != "" {
		m.videoModel = videoModel
	}
	if videoKind != "" {
		m.videoKind = videoKind
	}
	if videoEngine != "" {
		m.videoEngine = videoEngine
	}
	if m.videoModel != "" && m.videoEngine == "" {
		return m, "--video-engine names the video engine the provider's engine install staged"
	}
	return m, ""
}

// waitingSaid is what the command says when the runtime keeps the model
// host's change for the person's Keep: what is set up, and that it starts
// once the person allows the change. The last approved declaration keeps
// serving meanwhile.
func (m hostMedia) waitingSaid() string {
	if m.videoModel == "" {
		return "The model host is updated. The change starts once you allow the model host change in the OpenAbstractions question."
	}
	title := m.videoModel
	for _, offer := range product.DefaultPackageOffers(router.ProfileVideo) {
		if offer.Model == m.videoModel && offer.Title != "" {
			title, _, _ = strings.Cut(offer.Title, " (")
		}
	}
	return title + " is set up. It starts once you allow the model host change in the OpenAbstractions question."
}

// proveVideoEngine asks modelhostd whether the sd-server the declaration
// names is the one its pin allows (modelhost MODELHOST-V1).
func proveVideoEngine(command string, settings hostSettings, diagnostics io.Writer) error {
	m := settings.media
	if m.videoModel == "" || m.videoEngine == "" {
		return nil
	}
	args := []string{"engine", "check", "--kind", m.videoKindOf(), "--engine", m.videoEngine}
	if settings.state != "" {
		args = append(args, argState, settings.state)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	releaseSettings, guardErr := selectedStateGuard(ctx, settings.state)
	if guardErr != nil {
		return guardErr
	}
	defer releaseSettings()
	var stderr strings.Builder
	check := childproc.Hidden(exec.CommandContext(ctx, settings.program, args...))
	check.Stdout, check.Stderr = io.Discard, &stderr
	if err := check.Run(); err != nil {
		// The provider's words can quote the engine's output; they are shown
		// only as redact.Line makes them.
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		first = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(first), "modelhostd engine check:"))
		if first = redact.Line(first, 0); first == "" {
			first = err.Error()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return flagMistake(diagnostics, command, modelsUsage, fmt.Sprintf("the %s video engine is refused engine:none: %s", m.videoKindOf(), first))
		}
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %s cannot check the %s video engine: %s", command, settings.program, m.videoKindOf(), first)}
	}
	return nil
}

// with applies this command's flags over what the declaration already carried.
// runtimeEndpoint is the endpoint this command reached the runtime at, and
// runtimeLease what that runtime named for its leases@1, or "".
func (s hostSettings) with(program, endpoint, engine, resource string, idle time.Duration, embed bool, extra []string, runtimeEndpoint, runtimeLease string) hostSettings {
	if program != "" {
		s.program = program
	}
	if s.program == "" {
		s.program = siblingProgram(modelHostProgram)
	}
	if endpoint != "" {
		s.endpoint = endpoint
	}
	if s.endpoint == "" {
		s.endpoint = modelHostName
	}
	if engine != "" {
		s.engine = engine
	}
	s.resource = leaseEndpointFor(s.resource, resource, runtimeEndpoint, runtimeLease)
	if idle > 0 {
		s.idle = idle.String()
	}
	if embed {
		s.embed = true
	}
	if len(extra) > 0 {
		s.extra = append([]string(nil), extra...)
	}
	return s
}

// leaseEndpointFor is the lease endpoint a provider's declaration carries,
// given the one it carried and the one this command was given. The runtime
// that starts the provider names its own lease endpoint in the provider's
// environment (providerEnvironment), so the declaration carries one only when
// the person names one. An endpoint an earlier models host derived or took
// from the runtime is dropped: the derived one was not served by an isolated
// runtime (live walkthrough 2026-10-02, D8), and either would override the
// environment.
func leaseEndpointFor(declared, named, runtimeEndpoint, runtimeLease string) string {
	if named != "" {
		return named
	}
	if declared != "" && (declared == runtimeLease || declared == legacyLeaseEndpoint(runtimeEndpoint) || declared == legacyLeaseEndpoint("")) {
		return ""
	}
	return declared
}

// legacyLeaseEndpoint is the lease endpoint models host wrote into a
// declaration before the runtime named its own to the providers it starts:
// <runtime endpoint>-resource-table, or the installed one. It misses an
// isolated runtime's bootstrap.Endpoint(<name>-resource-table), which
// runtimeLeaseEndpoint's answer covers.
func legacyLeaseEndpoint(runtimeEndpoint string) string {
	if runtimeEndpoint != "" {
		return runtimeEndpoint + "-resource-table"
	}
	return listen.Endpoint("resource-table-v1")
}

// runtimeLeaseEndpoint asks the runtime this command talks to where it serves
// abstraction.resource/leases@1. models host never writes the answer into a
// declaration, where it would override the endpoint the runtime names in the
// provider's environment; it only recognizes a declared endpoint that names
// this runtime's own, which an earlier models host wrote, so it is dropped.
func runtimeLeaseEndpoint(ctx context.Context, machine *client.Machine) (string, error) {
	binding, err := machine.ResolveService(ctx, client.ResourceLeasesContract, client.Requirements{Scope: wire.ScopeLocal})
	if err != nil {
		return "", err
	}
	endpoint := binding.Reference().Endpoint
	if endpoint == "" {
		return "", errors.New("the runtime answered with no endpoint")
	}
	return endpoint, nil
}

// siblingProgram is one of the runtime's operator programs, beside this
// command's own executable.
func siblingProgram(name string) string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(filepath.Dir(filepath.Clean(exe)), name)
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

// readHostDeclaration reads the model host's declaration back: what it was
// given and what it hosts, the video and the card among it, and the fields
// this command keeps as they were. A registry without one reads empty. No
// other provider's declaration is read.
func readHostDeclaration(list wire.DeclarationList) (hostSettings, []hostedModel) {
	var settings hostSettings
	var models []hostedModel
	if d := existingDeclaration(list, modelHostName); d != nil {
		settings, models = readServeArguments(d.Arguments)
		settings.program, settings.endpoint = d.Program, d.Endpoint
		var card string
		settings.declared, card = readDeclared(d, hostContracts)
		// The serve line's --resource card:N is the card; the resource is
		// read only for a line that names none.
		if settings.card == "" {
			settings.card = card
		}
	}
	return settings, models
}

// readDeclared is what a declaration said that this command does not decide,
// and the card among its resources: its activation, transport and
// guarantees, resources and scoped models of retained profiles, and contracts
// other than the ones this command declares.
func readDeclared(d *wire.Declaration, declares []string) (declaredFields, string) {
	declared := declaredFields{present: true, activation: d.Activation, transport: d.Transport, guarantees: slices.Clone(d.Guarantees)}
	for _, contract := range d.Contracts {
		if !slices.Contains(declares, contract) {
			declared.contracts = append(declared.contracts, contract)
		}
	}
	profiles := declarationOf(*d).mediatedInferenceProfiles()
	_, byProfile := router.DeclaredModels(d.Models, profiles)
	for _, profile := range profiles {
		if !slices.Contains(declares, profileContracts[profile]) {
			for _, model := range byProfile[profile] {
				declared.models = append(declared.models, profile+":"+model)
			}
		}
	}
	card := ""
	for _, resource := range d.Resources {
		number, isCard := strings.CutPrefix(resource, "card:")
		switch {
		case isCard:
			if card == "" {
				card = number
			}
		case strings.HasPrefix(resource, "profile:") && slices.Contains(declares, profileContracts[strings.TrimPrefix(resource, "profile:")]):
		default:
			declared.resources = append(declared.resources, resource)
		}
	}
	return declared, card
}

// serveFlags are the modelhostd serve flags this command writes itself, each
// taking one value; a repeatable one gathers every value. The words an older
// line carries for an engine package's provider are among them, to be
// dropped.
var serveFlags = map[string]bool{
	argEndpoint: false, argRuntimeProgram: true, argEngine: false, argResource: false, argHold: false,
	argIdle: false, argState: false, argEngineArg: true, argModel: true, argModelContent: true, argVideoModel: false, argConfig: true,
	argVideoKind: false, argVideoEngine: false, argVideoEngineArg: true, argResidency: false, argKeyWrap: false,
	"--torch-python": false, "--torch-source": false, "--video-model-option": true, "--image-model": false, "--image-time-limit": false,
}

// walkServeLine is the one reader of a provider's serve line, the arguments
// this command wrote and a hand-made declaration's alike. It accepts every
// form Go's flag package does (-x v, --x v, -x=v, --x=v, and the boolean flag
// alone or with =value) and stops at "--" or the first positional argument.
// Each
// flag among known is given to take with its value, in order, so the last
// one wins as in the provider; every other argument, and everything from
// "--" on, passes through as written.
func walkServeLine(args []string, known map[string]bool, boolean string, take func(name, value string, inline bool)) []string {
	var passthrough []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return append(passthrough, args[i:]...)
		}
		name, value, inline, isFlag := serveFlag(args[i])
		if !isFlag {
			if i == 0 && args[i] == "serve" {
				continue
			}
			return append(passthrough, args[i:]...)
		}
		if boolean != "" && name == boolean {
			take(name, value, inline)
			continue
		}
		if _, ok := known[name]; !ok {
			passthrough = append(passthrough, args[i])
			if _, _, _, next := serveFlagAt(args, i+1); !inline && i+1 < len(args) && !next && args[i+1] != "--" {
				passthrough = append(passthrough, args[i+1])
				i++
			}
			continue
		}
		if !inline {
			// A value may itself start with "-" (an engine flag), as
			// Go's flag package takes it.
			if i+1 < len(args) {
				value = args[i+1]
				i++
			}
		}
		take(name, value, true)
	}
	return passthrough
}

// readServeArguments reads a model host's serve line. A flag this command
// writes is taken, so a duplicate cannot survive beside the value this
// command writes; an engine package's words an older line carries are
// gathered in dropped.
func readServeArguments(args []string) (hostSettings, []hostedModel) {
	var settings hostSettings
	var models []hostedModel
	var contents []string
	settings.passthrough = walkServeLine(args, serveFlags, argEmbed, func(name, value string, inline bool) {
		switch name {
		case argEmbed:
			on, err := strconv.ParseBool(value)
			settings.embed = !inline || err == nil && on
		case argEndpoint, argRuntimeProgram, argResidency, argKeyWrap:
			// Rewritten from this runtime at every declaration.
		case argEngine:
			settings.engine = value
		case argResource:
			settings.resource = value
		case argHold:
			settings.card, settings.invalidHold = readHostHold(value)
		case argIdle:
			settings.idle = value
		case argState:
			settings.state = value
		case argEngineArg:
			settings.extra = append(settings.extra, value)
		case argConfig:
			settings.configs = append(settings.configs, value)
		case argModel:
			if m, ok := parseHostedModel(value); ok {
				models = append(models, m)
			}
		case argModelContent:
			contents = append(contents, value)
		case argVideoModel:
			settings.media.videoModel = value
		case argVideoKind:
			if _, gone := movedOptions[name+"="+value]; gone {
				settings.dropped = append(settings.dropped, name, value)
			} else {
				settings.media.videoKind = value
			}
		case argVideoEngine:
			settings.media.videoEngine = value
		case argVideoEngineArg:
			settings.media.engineArgs = append(settings.media.engineArgs, value)
		default:
			settings.dropped = append(settings.dropped, name, value)
		}
	})
	seenContent := map[string]bool{}
	for _, value := range contents {
		object, pin, ok := strings.Cut(value, "=")
		bound := false
		if ok && pin != "" && !seenContent[object] {
			for i := range models {
				if models[i].Store+"/"+models[i].Object == object {
					models[i].Content = pin
					bound = true
				}
			}
		}
		if !bound {
			// Preserve invalid/repeated inputs so modelhostd refuses them;
			// rewriting the declaration must never silently remove a pin.
			settings.passthrough = append(settings.passthrough, argModelContent, value)
		}
		seenContent[object] = true
	}
	if len(settings.dropped) > 0 {
		// A video an older line ran on another engine is that engine's;
		// the model host serves no video for it.
		if slices.Contains(settings.dropped, argVideoKind) {
			settings.dropped = append(settings.dropped, argVideoModel, settings.media.videoModel)
			settings.media = hostMedia{}
		}
	}
	return settings, models
}

// serveFlag reads one argument as a flag: its name in this command's --name
// spelling, its inline value after "=", and whether it is a flag at all.
func serveFlag(arg string) (name, value string, inline, isFlag bool) {
	if len(arg) < 2 || arg[0] != '-' || arg == "--" {
		return "", "", false, false
	}
	bare := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
	if bare == "" || bare[0] == '-' || bare[0] == '=' {
		return "", "", false, false
	}
	name, value, inline = strings.Cut(bare, "=")
	return "--" + name, value, inline, true
}

// serveFlagAt is serveFlag of args[i], not a flag past the end.
func serveFlagAt(args []string, i int) (string, string, bool, bool) {
	if i >= len(args) {
		return "", "", false, false
	}
	return serveFlag(args[i])
}

// existingHostDeclaration is the model host's declaration, nil when there is
// none.
func existingHostDeclaration(list wire.DeclarationList) *wire.Declaration {
	return existingDeclaration(list, modelHostName)
}

// existingDeclaration is the declaration called name, nil when there is none.
func existingDeclaration(list wire.DeclarationList, name string) *wire.Declaration {
	for _, state := range list.Declarations {
		if state.Declaration.Name == name {
			d := state.Declaration
			return &d
		}
	}
	return nil
}

func parseHostedModel(entry string) (hostedModel, bool) {
	name, object, ok := strings.Cut(entry, "=")
	if !ok {
		return hostedModel{}, false
	}
	store, id, ok := strings.Cut(object, "/")
	if !ok || name == "" || store == "" || id == "" {
		return hostedModel{}, false
	}
	return hostedModel{Name: name, Store: store, Object: id}, true
}

// hostArguments is the model host's declared serve command line for these
// settings and models; readHostDeclaration reads it back.
func hostArguments(settings hostSettings, models []hostedModel, runtimePrograms []string) []string {
	arguments := []string{"serve", argEndpoint, providerEndpointToken}
	if settings.engine != "" {
		arguments = append(arguments, argEngine, settings.engine)
	}
	// A lease endpoint only when the person named one; otherwise the runtime
	// that starts the model host names its own (ABSTRACTION_RESOURCE_ENDPOINT).
	if settings.resource != "" {
		arguments = append(arguments, argResource, settings.resource)
	}
	// The card the engines hold, the same value as the declaration's card:N
	// resource (modelhostd serve --resource).
	arguments = append(arguments, argHold, ResourceCard(settings.cardNumber()))
	for _, program := range runtimePrograms {
		arguments = append(arguments, argRuntimeProgram, program)
	}
	// The lender modelhostd borrows from, when the installation put
	// residencyd beside it (KIT-MR1; architect rulings 2026-11-23, A3).
	if residencyBeside(settings.program) {
		arguments = append(arguments, argResidency, residencyEndpoint)
	}
	// The credentials service of the runtime that starts the model host
	// wraps the keys of its persisted prompt cache; the runtime designates
	// this declaration's program as the only wrap@1 caller (CRED-W1).
	arguments = append(arguments, argKeyWrap, keyWrapEndpoint)
	if settings.idle != "" {
		arguments = append(arguments, argIdle, settings.idle)
	}
	if settings.embed {
		arguments = append(arguments, argEmbed)
	}
	if settings.state != "" {
		arguments = append(arguments, argState, settings.state)
	}
	for _, extra := range settings.extra {
		arguments = append(arguments, argEngineArg, extra)
	}
	for _, config := range settings.configs {
		arguments = append(arguments, argConfig, config)
	}
	for _, m := range models {
		arguments = append(arguments, argModel, m.argument())
		if m.Content != "" {
			arguments = append(arguments, argModelContent, m.Store+"/"+m.Object+"="+m.Content)
		}
	}
	if media := settings.media; media.hostVideo() {
		arguments = append(arguments, argVideoKind, media.videoKindOf(), argVideoModel, media.videoModel)
		if media.videoEngine != "" {
			arguments = append(arguments, argVideoEngine, media.videoEngine)
			for _, arg := range media.engineArgs {
				arguments = append(arguments, argVideoEngineArg, arg)
			}
		}
	}
	return append(arguments, settings.passthrough...)
}

// modelHostDeclaration is the one model host declaration the settings and models
// describe: chat and embed for the hosted objects, video for an sd-server
// video, each profile with its own models, and the card its engines load
// into.
func modelHostDeclaration(settings hostSettings, models []hostedModel, runtimePrograms []string) wire.Declaration {
	var contracts, profiles, names []string
	media := settings.media
	if len(models) > 0 {
		contracts, profiles = append(contracts, inference.Contract), append(profiles, router.ProfileChat)
		// The model host evaluates an application's chat prefix ahead of its
		// request (modelhost MODELHOST-W1; inference INF-PL2). preload@1 is no
		// profile: its host is the chat host.
		contracts = append(contracts, inference.PreloadContract)
		if settings.embed {
			contracts, profiles = append(contracts, modelHostEmbed), append(profiles, router.ProfileEmbed)
		}
	}
	for _, m := range models {
		// Beside video, a chat model names its profiles: a bare name would
		// also be served for video (provider add --model, ROUTE-D9).
		if !media.hostVideo() && len(settings.declared.contracts) == 0 {
			names = append(names, m.Name)
			continue
		}
		names = append(names, router.ProfileChat+":"+m.Name)
		if settings.embed {
			names = append(names, router.ProfileEmbed+":"+m.Name)
		}
	}
	if media.hostVideo() {
		contracts, profiles = append(contracts, inference.VideoContract), append(profiles, router.ProfileVideo)
		names = append(names, router.ProfileVideo+":"+media.videoModel)
	}
	return nativeCardDeclaration(modelHostName, settings.program, settings.endpoint, hostArguments(settings, models, runtimePrograms),
		settings.cardNumber(), contracts, profiles, names, settings.declared)
}

// nativeCardDeclaration is a native provider's declaration that names the card its
// engines load weights into beside its profiles, so Declare writes the
// program its card rules through the one card-rules writer (facade
// CONTRACT.md FAC-R3): the provider holds what it loads. What a declaration
// already said that this command does not decide is kept: an attach
// declaration stays attach, a store:* resource stays.
func nativeCardDeclaration(name, program, endpoint string, arguments []string, card string, contracts, profiles, models []string,
	declared declaredFields) wire.Declaration {
	resources := []string{ResourceCard(card)}
	for _, profile := range profiles {
		resources = append(resources, "profile:"+profile)
	}
	activation, transport, guarantees := wire.ActivationOnDemand, wire.DeclarationTransportNative, []string{inference.GuaranteeLocalOnly}
	if declared.present {
		activation, transport, guarantees = declared.activation, declared.transport, slices.Clone(declared.guarantees)
		resources = append(resources, declared.resources...)
		contracts = append(contracts, declared.contracts...)
		models = append(models, declared.models...)
	}
	return wire.Declaration{Name: name, Program: identity.NormalizeSubjectProgram(filepath.Clean(program)),
		Arguments: arguments, Endpoint: endpoint, Transport: transport,
		Contracts: contracts, Guarantees: guarantees, Resources: resources, Models: models,
		Activation: activation, Role: wire.DeclarationRoleProvider}
}

// cardNumber is the card the engines load into, 0 unless one was named.
func (s hostSettings) cardNumber() string { return cmp.Or(s.card, "0") }

// sameHostDeclaration reports whether a declaration already says everything
// the new one would, so declaring it again would change nothing.
func sameHostDeclaration(existing *wire.Declaration, next wire.Declaration) bool {
	if existing == nil {
		return false
	}
	return existing.Program == next.Program && existing.Endpoint == next.Endpoint && existing.Transport == next.Transport &&
		existing.Activation == next.Activation && slices.Equal(existing.Arguments, next.Arguments) &&
		slices.Equal(existing.Contracts, next.Contracts) && slices.Equal(existing.Guarantees, next.Guarantees) &&
		slices.Equal(existing.Resources, next.Resources) && slices.Equal(existing.Models, next.Models)
}

// declareHost writes the declarations the settings and the models describe:
// model residency's and the model host's for the hosted objects and an
// sd-server video, each in place of its existing one. A declaration with
// nothing left to serve is withdrawn, and one that would change nothing is
// not written again. No other provider's declaration is read or written.
func declareHost(w *waiting, registry modelHostRegistryEditor, list wire.DeclarationList, settings hostSettings, models []hostedModel,
	command string, output io.Writer, asJSON bool, said string) error {
	if settings.invalidHold != "" {
		return refusal(command, "invalid", "the declared --resource "+redact.Line(settings.invalidHold, 0)+" is unsupported; name card:0, card:1, ... or explicitly select --card")
	}
	programs, err := modelHostRuntimePrograms()
	if err != nil {
		return fmt.Errorf("%s: runtime program: %w", command, err)
	}
	settings.configs = hostStoreConfigs(list, settings.configs, models)
	// Model residency is declared ahead of the model host, whose serve line
	// names it, and withdrawn with the last provider it lends to.
	steps := []declarationStep{
		{name: residencyName, who: "model residency", existing: existingDeclaration(list, residencyName)},
		{name: modelHostName, who: "the model host", existing: existingDeclaration(list, modelHostName), extensions: settings.declared.extensions, remotePin: settings.declared.remotePin},
	}
	const residencyStep, hostStep = 0, 1
	if len(models) > 0 || settings.media.hostVideo() || len(settings.declared.contracts) > 0 {
		d := modelHostDeclaration(settings, models, programs)
		steps[hostStep].next = &d
		steps[residencyStep].next = residencyDeclaration(settings, residencyBorrowers(list, settings.program))
	} else if len(residencyBorrowers(list, "")) > 0 {
		steps[residencyStep].next = steps[residencyStep].existing
	}
	// Validate the complete plan before generating its typed declaration or
	// making its first edit. Scoped retention must keep the existing field refusal.
	for _, step := range steps {
		if step.next != nil {
			if field := validProviderDeclaration(declarationOf(*step.next)); field != "" {
				return refusal(command, "invalid", step.name+":"+field)
			}
		}
	}
	if steps[hostStep].next != nil {
		file := providerFile{Version: providerFileVersion, Declaration: declarationOf(*steps[hostStep].next)}
		file.Declaration.SupportedExtensions = extensionsOf(settings.declared.extensions)
		_, spec, buildErr := legacyRegistrationSpec(file)
		if buildErr != nil {
			return buildErr
		}
		configured := make([]hostdeclaration.Model, 0, len(models))
		for _, model := range models {
			configured = append(configured, hostdeclaration.Model{Name: model.Name, Store: model.Store, Object: model.Object})
		}
		built, buildErr := hostdeclaration.Build(spec.Program, spec.Providers[0], settings.engine, configured)
		if buildErr != nil {
			return buildErr
		}
		steps[hostStep].spec = &built
	}
	if steps[hostStep].next == nil && steps[hostStep].existing == nil {
		return refusal(command, "invalid", "the model host would serve nothing: host an object, or set --video-model")
	}
	revision := list.Revision
	var last *wire.DeclarationChange
	notes := []string{said}
	waiting := false
	for _, step := range steps {
		change, note, err := step.apply(w, registry, revision, command, last == nil)
		if err != nil && last != nil {
			// The first declaration is written and this one is not: a run
			// again writes what is still missing.
			return fmt.Errorf("%w; %s's declaration is written and %s's is not; run `openabstractions models host` again",
				err, steps[0].who, step.who)
		}
		if err != nil {
			return err
		}
		if change == nil {
			continue
		}
		last, revision = change, change.Revision
		notes = append(notes, note)
		waiting = waiting || change.Reason == approvalPendingReason
	}
	if waiting && !asJSON {
		// The change waits for the person's Keep: every note but "serving",
		// then what starts once the person allows it.
		var kept []string
		for _, note := range notes {
			for _, part := range strings.Split(note, "; ") {
				if part != "" && !strings.HasPrefix(part, "serving video ") {
					kept = append(kept, part)
				}
			}
		}
		_, err := fmt.Fprintf(output, "%s; revision %s\n%s\n", strings.Join(kept, "; "), revision, settings.media.waitingSaid())
		return err
	}
	if last == nil {
		if asJSON {
			return writeJSON(output, map[string]string{"outcome": "unchanged", "revision": revision})
		}
		_, err := fmt.Fprintf(output, "%s; what is declared already says this; revision %s\n", said, revision)
		return err
	}
	return credentialReport(output, asJSON, *last, strings.Join(slices.DeleteFunc(notes, func(n string) bool { return n == "" }), "; ")+
		"; revision "+last.Revision)
}

// inventorySourceContract is the contract a declared storage inventory
// source serves; its store:<name> resources name the stores it reads.
const inventorySourceContract = "abstraction.storage/inventory-source@1"

// hostStoreConfigs is the store configurations the model host's serve line
// carries. modelhostd finds a hosted object with its own reading of this
// machine's stores (the model bridge's local stores, MODELBRIDGE-L1), which
// reads only the stores its configuration names beyond the ones every
// program's own files name. A store an inventory source reads only through
// its own --config, such as Setup's model folder (an extra root of
// Setup's inventoryd), is unknown to it otherwise, and the object `models
// host` found through the runtime's inventory is refused when a call loads
// it (owner's preview, 2026-11-01: native:object:unknown). So each hosted
// model's store contributes the --config of the declared inventory source
// that reads it. A configuration no declared inventory source carries was
// written by hand and is kept; an inventory source's configuration whose
// store no longer holds a hosted model is dropped.
func hostStoreConfigs(list wire.DeclarationList, existing []string, models []hostedModel) []string {
	stores := map[string]bool{}
	for _, m := range models {
		stores[m.Store] = true
	}
	sourced := map[string]bool{}
	var configs []string
	add := func(path string) {
		if path != "" && !slices.Contains(configs, path) {
			configs = append(configs, path)
		}
	}
	var wanted []string
	for _, state := range list.Declarations {
		d := state.Declaration
		if !slices.Contains(d.Contracts, inventorySourceContract) {
			continue
		}
		path := serveConfig(d.Arguments)
		if path == "" {
			continue
		}
		sourced[path] = true
		for _, resource := range d.Resources {
			if store, ok := strings.CutPrefix(resource, "store:"); ok && stores[store] {
				wanted = append(wanted, path)
			}
		}
	}
	for _, path := range existing {
		if !sourced[path] {
			add(path)
		}
	}
	for _, path := range wanted {
		add(path)
	}
	return configs
}

// serveConfig is the last --config a serve line names, as Go's flag
// package reads it; empty when it names none.
func serveConfig(args []string) string {
	config := ""
	walkServeLine(args, map[string]bool{argConfig: false}, "", func(name, value string, _ bool) {
		if name == argConfig {
			config = value
		}
	})
	return config
}

func validHostCardNumber(number string) bool {
	n, err := strconv.Atoi(number)
	return err == nil && n >= 0 && strconv.Itoa(n) == number
}

func readHostHold(value string) (string, string) {
	if card, ok := strings.CutPrefix(value, "card:"); ok && validHostCardNumber(card) {
		return card, ""
	}
	return "", fmt.Sprintf("%q", value)
}

// declarationStep is one provider's declaration as it is and as this command
// would write it; next is nil when the provider would serve nothing.
type declarationStep struct {
	name, who      string
	existing, next *wire.Declaration
	extensions     []wire.DeclarationExtension
	remotePin      string
	spec           *registration.RegistrationSpec
}

// modelHostRegistryEditor is the existing registry edit surface used by one
// declaration step; the resolved client remains its production implementation.
type modelHostRegistryEditor interface {
	DeclarePinned(context.Context, string, wire.PinnedDeclaration) (wire.DeclarationChange, error)
	ReplacePinned(context.Context, string, wire.PinnedDeclaration) (wire.DeclarationChange, error)
	Withdraw(context.Context, string, string) (wire.DeclarationChange, error)
}

// modelHostRegistryWriter captures canonical revisions before reading the
// compatibility declarations. Every typed update retains that conditional fence.
type modelHostRegistryWriter struct {
	modelHostRegistryEditor
	typed   providerRegistrationEditor
	current []registration.Registration
}

func newModelHostRegistryWriter(ctx context.Context, legacy modelHostRegistryEditor, typed providerRegistrationEditor) (*modelHostRegistryWriter, error) {
	w := &modelHostRegistryWriter{modelHostRegistryEditor: legacy, typed: typed}
	cursor := ""
	for {
		page, err := typed.Registrations(ctx, cursor, 64)
		if err != nil {
			return nil, err
		}
		if page.Outcome != registration.OutcomePage {
			return nil, fmt.Errorf("registrations: %s: %s", page.Outcome.String(), page.Reason)
		}
		w.current = append(w.current, page.Registrations...)
		if page.Cursor == "" {
			return w, nil
		}
		if page.Cursor == cursor {
			return nil, errors.New("registry continuation did not advance")
		}
		cursor = page.Cursor
	}
}

func (w *modelHostRegistryWriter) WriteConfigured(ctx context.Context, spec registration.RegistrationSpec) (wire.DeclarationChange, error) {
	var matched *registration.Registration
	for i := range w.current {
		if oasetup.SamePrograms(w.current[i].Spec.Program, spec.Program) {
			if matched != nil {
				return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeInvalid, Reason: "registration:ambiguous:program"}, nil
			}
			matched = &w.current[i]
		}
	}
	var change registration.Change
	var err error
	if matched == nil {
		change, err = w.typed.Register(ctx, spec)
	} else {
		// The generated clone preserves every unrelated typed facet and all
		// program-level fields while replacing this explicitly configured facet.
		before, encodeErr := registrationEncoded(registration.EncodeRegistrationSpec, &matched.Spec)
		if encodeErr != nil {
			return wire.DeclarationChange{}, encodeErr
		}
		copy, decodeErr := registration.DecodeRegistrationSpec(before)
		if decodeErr != nil {
			return wire.DeclarationChange{}, decodeErr
		}
		copy.Providers = mergeProviderFacets(copy.Providers, spec.Providers, func(v registration.ProviderFacet) string { return v.Name })
		after, encodeErr := registrationEncoded(registration.EncodeRegistrationSpec, copy)
		if encodeErr != nil {
			return wire.DeclarationChange{}, encodeErr
		}
		if slices.Equal(after, before) {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: matched.Revision, Reason: "unchanged"}, nil
		}
		change, err = w.typed.Replace(ctx, matched.Revision, *copy)
	}
	if err != nil {
		return wire.DeclarationChange{}, err
	}
	result := wire.DeclarationChange{Revision: change.Revision, Reason: change.Reason}
	switch change.Outcome {
	case registration.OutcomeApplied:
		result.Outcome = wire.DeclarationEditOutcomeApplied
	case registration.OutcomeConflict:
		result.Outcome = wire.DeclarationEditOutcomeConflict
	case registration.OutcomeInvalid:
		result.Outcome = wire.DeclarationEditOutcomeInvalid
	default:
		return result, fmt.Errorf("registration: %s: %s", change.Outcome.String(), change.Reason)
	}
	return result, err
}

// apply makes the registry say step.next at revision: declared when there
// was none, withdrawn and declared again when it differs, withdrawn when next
// is nil. It returns nil when nothing changed. A conflict before anything was
// written is a hostConflict when first is set, so the command reads again.
func (step declarationStep) apply(w *waiting, registry modelHostRegistryEditor, revision, command string, first bool) (*wire.DeclarationChange, string, error) {
	typed, typedWrite := registry.(interface {
		WriteConfigured(context.Context, registration.RegistrationSpec) (wire.DeclarationChange, error)
	})
	typedWrite = typedWrite && step.spec != nil
	if !typedWrite && (step.next == nil && step.existing == nil || step.next != nil && sameHostDeclaration(step.existing, *step.next)) {
		return nil, "", nil
	}
	note := ""
	call, done := w.call()
	defer done()
	var change wire.DeclarationChange
	var err error
	if typedWrite {
		change, err = typed.WriteConfigured(call, *step.spec)
		if err == nil && change.Reason == "unchanged" {
			return nil, "", nil
		}
		note = step.who + " declaration is updated"
	} else if step.next == nil {
		change, err = registry.Withdraw(call, revision, step.name)
		note = step.who + " is withdrawn and its engines stopped"
	} else {
		pinned := wire.PinnedDeclaration{Declaration: *step.next, SupportedExtensions: step.extensions, RemoteServerKeySHA256: step.remotePin}
		if step.existing == nil {
			change, err = registry.DeclarePinned(call, revision, pinned)
		} else {
			change, err = registry.ReplacePinned(call, revision, pinned)
		}
		note = step.who + " declaration is updated"
	}
	if err != nil {
		return nil, "", &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if change.Outcome == wire.DeclarationEditOutcomeConflict && first {
		return nil, "", &hostConflict{refusal(command, change.Outcome.String(), change.Reason)}
	}
	if id, pending := strings.CutPrefix(change.Reason, "pending:"); pending && change.Outcome == wire.DeclarationEditOutcomeForbidden {
		// A declaration without product standing from the command line is a
		// request the person confirms (architect ruling (3) of 2026-11-22).
		return nil, "", &oasetup.ExitError{Code: oasetup.ExitWaiting, Err: fmt.Errorf("%s: pending: confirm it in the OpenAbstractions popup, then run this again; follow it with: openabstractions rights requests --follow %s", command, id)}
	}
	if change.Outcome != wire.DeclarationEditOutcomeApplied {
		return nil, "", refusal(command, change.Outcome.String(), change.Reason)
	}
	return &change, note, nil
}

// hostConflict is a registry that changed between this command's read and
// its first write, before anything was withdrawn; the command reads again
// once (an atomic replace is TODO "Atomic registry replace").
type hostConflict struct{ err error }

func (c *hostConflict) Error() string { return c.err.Error() }
func (c *hostConflict) Unwrap() error { return c.err }

// modelHostRuntimePrograms is the programs a model host line admits as its
// runtime: this program and its runtime siblings. Tests replace it.
var modelHostRuntimePrograms = func() ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	programs := []string{self}
	if runtime.GOOS == "windows" {
		for _, name := range oasetup.OaProgramFiles(oasetup.OaRuntimeProgramStems) {
			sibling := filepath.Join(filepath.Dir(self), name)
			if _, err := os.Stat(sibling); err == nil {
				sibling = identity.CanonicalProgramPath(sibling)
				if !slices.ContainsFunc(programs, func(p string) bool { return oasetup.SamePrograms(p, sibling) }) {
					programs = append(programs, sibling)
				}
			}
		}
	}
	return programs, nil
}

// lookupHostedObject finds the object in the machine's model catalogue, the
// router's model families and the held objects the serving runtime projects
// into them, and returns its name, its manifest id and the
// digest the catalogue states for its content, empty when unhashed. The object may be named by its
// id or the store's name for it; the declaration binds the id, the key the
// runtime's reconciler, catalogue projection and verification share. The
// catalogue read is operator administration: this command reads no storage
// itself, and the path stays with the provider that holds the store.
func lookupHostedObject(w *waiting, options serviceOptions, diagnostics io.Writer, command, store, id string) (string, string, string, error) {
	machine, source, err := options.machine(diagnostics, command, modelsUsage)
	if err != nil {
		return "", "", "", err
	}
	call, done := w.call()
	routes, err := machine.ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
	done()
	if err != nil {
		return "", "", "", notResolved(command, source, err)
	}
	// A catalogue survey that has not yet seen the store's newest object is
	// read once more, fresh.
	for _, fresh := range []bool{false, true} {
		call, done := w.call()
		snapshot, err := routes.WithContext(call).Models(fresh)
		done()
		if err != nil {
			return "", "", "", err
		}
		name, object, digest, ok, err := catalogueObjectNamed(snapshot.Models, store, id)
		if err != nil {
			return "", "", "", &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: %w", command, err)}
		}
		if ok {
			return name, object, digest, nil
		}
	}
	return "", "", "", nil
}

// errAmbiguousObject marks a display name two catalogue objects of one store
// carry.
var errAmbiguousObject = errors.New("several objects carry this name")

// catalogueObjectNamed is the one-object entry of store that id names, among
// the catalogue's families: the object whose id is id, else the one object
// whose store name is id. Two objects of that name return
// errAmbiguousObject with their ids.
func catalogueObjectNamed(families []routerclient.Family, store, id string) (string, string, string, bool, error) {
	type match struct {
		f routerclient.Family
		o routerclient.ModelObject
	}
	var named []match
	for _, f := range families {
		for _, o := range f.Objects {
			if o.Domain != "" || o.Store != store || o.Object == "" {
				continue
			}
			if o.Object == id {
				return catalogueMatch(f, o, id)
			}
			if o.Name == id && !slices.ContainsFunc(named, func(m match) bool { return m.o.Object == o.Object }) {
				named = append(named, match{f, o})
			}
		}
	}
	switch len(named) {
	case 0:
		return "", "", "", false, nil
	case 1:
		return catalogueMatch(named[0].f, named[0].o, id)
	}
	ids := make([]string, 0, len(named))
	for _, m := range named {
		ids = append(ids, m.o.Object)
	}
	return "", "", "", false, fmt.Errorf("%w: %s/%s is the name of %s; name one by its id", errAmbiguousObject, store, id, strings.Join(ids, " and "))
}

func catalogueMatch(f routerclient.Family, o routerclient.ModelObject, id string) (string, string, string, bool, error) {
	name := o.Name
	if name == "" {
		name = id
	}
	return catalogueHostedName(name, f, o), o.Object, o.Digest, true, nil
}

// catalogueHostedName is plainHostedName over what the catalogue states. The
// catalogue carries no size label, so a digest-named object takes the
// family's display title, else its architecture and a short prefix of the
// digest name, and a log line says the size label was missing. A name is
// display data, so any of these serves.
func catalogueHostedName(name string, f routerclient.Family, o routerclient.ModelObject) string {
	plain := plainHostedName(name, map[string]string{"family": f.Family, "architecture": o.Architecture})
	if !digestModelName.MatchString(plain) {
		return plain
	}
	slog.Info("models host: the catalogue states no size label; the hosted name comes from its title or architecture", "store", o.Store, "object", o.Object)
	if f.Title != "" && !digestModelName.MatchString(f.Title) {
		return f.Title
	}
	if o.Architecture != "" {
		if hex := digestModelName.FindString(plain); hex != "" {
			return o.Architecture + "-" + strings.ToLower(hex[:8])
		}
	}
	return plain
}

// digestModelName matches a SHA-256 written out, the shape a content-addressed
// file name or manifest id has. It names no model to a person.
var digestModelName = regexp.MustCompile(`(?i)[0-9a-f]{64}`)

// plainHostedName is the name a hosted model is asked for and listed by when
// the person named none: the store's own name for the content, so the
// router's family and the inventory's held_in are the same model (MODEL-C2).
// A store name that is a file digest (Setup stores its downloads as
// <sha256>.gguf) says nothing about the model, and the router and every
// client listing it would show the digest (owner, 2026-11-01). Such an
// object is named by what its descriptor states: the family, else the
// architecture with its size label. With neither, the digest stays, and
// `models host` refuses it and asks for --as.
func plainHostedName(name string, descriptor map[string]string) string {
	if !digestModelName.MatchString(name) {
		return name
	}
	if family := descriptor["family"]; family != "" && !digestModelName.MatchString(family) {
		return family
	}
	if arch, size := descriptor["architecture"], descriptor["size_label"]; arch != "" && size != "" {
		if plain := arch + "-" + size; !digestModelName.MatchString(plain) {
			return plain
		}
	}
	return name
}

// hostedManifestNamed reports whether id names m: its id, one of its names, or
// one of its entries' locators, the way lend@1 resolves an object (MODELBRIDGE-L1).
func hostedManifestNamed(m content.Manifest, id string) bool {
	if m.ID == id {
		return true
	}
	for _, n := range m.Names {
		if n.Name == id {
			return true
		}
	}
	for _, e := range m.Entries {
		if e.Locator == id {
			return true
		}
	}
	return false
}

func printHosted(output io.Writer, settings hostSettings, models []hostedModel) error {
	if settings.media.hostVideo() {
		if _, err := fmt.Fprintln(output, "serving video "+settings.media.videoModel+" on "+settings.media.videoKindOf()); err != nil {
			return err
		}
	}
	if len(models) == 0 {
		_, err := fmt.Fprintln(output, "no model is hosted")
		return err
	}
	if settings.engine != "" {
		if _, err := fmt.Fprintf(output, "engine: %s\n", settings.engine); err != nil {
			return err
		}
	}
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "MODEL\tSTORE\tOBJECT")
	for _, m := range models {
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\n", m.Name, m.Store, m.Object)
	}
	return table.Flush()
}

// declaredResources is each declared program paired with the resources of
// one kind its declaration names (card:<n>, store:<name>), across every
// declaration source: operator, product and the installation (facade
// CONTRACT.md FAC-R3). A declaration that names none of that kind is absent;
// the pairing is exactly what it declares, never inferred from its contracts
// or models.
func (p *runtimeProviders) declaredResources(kind string) map[string][]string {
	out := map[string][]string{}
	for _, s := range p.sorted() {
		d := s.file.Declaration
		// A refused declaration (an engine package by path, rulings 48.4 and 48a.2)
		// never runs and gets no rule.
		if d.remote() || d.host() || d.Program == "" || s.refusal() != "" {
			continue
		}
		if named := d.resources(kind); len(named) > 0 {
			out[d.Program] = append(slices.Clone(out[d.Program]), named...)
		}
	}
	return out
}

// declaredLenders is each declared native program serving loan@1, with the
// resources it counts its holdings in (lenderResources).
func (p *runtimeProviders) declaredLenders() map[string][]string {
	out := map[string][]string{}
	for _, s := range p.sorted() {
		d := s.file.Declaration
		if held := d.lenderResources(); len(held) > 0 && s.refusal() == "" {
			out[d.Program] = held
		}
	}
	return out
}

// lenderHolds are the resources model residency holds
// abstraction.resource/hold on beyond the card:<n> its declaration names,
// whose hold every card holder's rules carry: memory, which counts each
// model's sections (KIT-MR2, KIT-MR15). Only the declaration named
// residency, whose program is residencyd, holds them (architect ruling R1
// of 2026-11-24); another declaration naming loan@1 gets no hold. Its
// declaration's rule list and the runtime's sweep both read them, so the
// person who answers the declaration sees the rule.
func (d providerDeclaration) lenderHolds() []string {
	if d.remote() || d.host() || d.Program == "" || !slices.Contains(d.Contracts, storageLoan) ||
		d.Name != residencyName || !identity.SamePathName(strings.TrimSuffix(filepath.Base(d.Program), ".exe"), residencyProgram) {
		return nil
	}
	return []string{resourceMemory}
}

// lenderResources are every resource model residency counts its holdings
// in: memory and each card:<n> its declaration names, which counts each
// model's device allocations (KIT-MR9). The runtime's sweep writes
// abstraction.resource/hold and abstraction.resource/lend on each, lend for
// its lease-group calls (KIT-MR14).
func (d providerDeclaration) lenderResources() []string {
	held := d.lenderHolds()
	if len(held) == 0 {
		return nil
	}
	for _, card := range d.resources("card") {
		held = append(held, ResourceCard(card))
	}
	return held
}

// declaredSignature flattens a declaredResources reading into one sorted
// slice, so two readings compare by value.
func declaredSignature(programs map[string][]string) []string {
	var out []string
	for program, named := range programs {
		for _, resource := range named {
			out = append(out, program+"\x00"+resource)
		}
	}
	sort.Strings(out)
	return out
}

// writeDeclaredRules returns a sweep that writes, for each program, the rules
// one resource kind of its declaration needs through that kind's one writer,
// leaving an existing rule as it is. It runs once for the declarations already
// read when the runtime opens, which covers the installation's and a
// product's, and again whenever the set of programs and their resources of
// that kind changes, which covers a live Declare.
func writeDeclaredRules(operator *inferenceOperator, providers *runtimeProviders, kind string,
	write func(by rwire.Subject, program string, resources []string) []error) func() {
	return writeRules(operator, func() map[string][]string { return providers.declaredResources(kind) }, write)
}

// writeRules is writeDeclaredRules over any reading of programs and the
// resources their rules name.
func writeRules(operator *inferenceOperator, read func() map[string][]string,
	write func(by rwire.Subject, program string, resources []string) []error) func() {
	var mu sync.Mutex
	var last []string
	return func() {
		programs := read()
		signature := declaredSignature(programs)
		mu.Lock()
		unchanged := slices.Equal(signature, last)
		last = signature
		mu.Unlock()
		rights := operator.credentials.runtimeRights
		if unchanged {
			rights.flushAutomaticReceipts(context.Background())
			rights.reportAutomaticReceiptFailure()
			return
		}
		by := rights.self()
		var errs []error
		for program, named := range programs {
			errs = append(errs, write(by, program, named)...)
		}
		if err := errors.Join(errs...); err != nil {
			complain("runtime rights:", err)
		}
	}
}

// writeCardHoldRules writes abstraction.resource/hold on each card:<n>
// resource a declaration names, for its own program, with why "provider add"
// (facade CONTRACT.md FAC-R3): the capability that owns the resource kind
// writes the permit rule its contract needs.
func writeCardHoldRules(operator *inferenceOperator, providers *runtimeProviders) func() {
	return writeDeclaredRules(operator, providers, "card", operator.permitCardRules)
}

// writeMemoryHoldRules writes abstraction.resource/hold and
// abstraction.resource/lend on memory and on its card:<n> for model
// residency's program, with why "provider add": residency counts each
// model's sections in memory and its device allocations in the card, and
// groups its borrowers' leases under those holdings (KIT-MR2, KIT-MR9,
// KIT-MR14, KIT-MR15; architect ruling R1 of 2026-11-24). A declaration's
// resources name no memory kind, so the contract names the lender.
func writeMemoryHoldRules(operator *inferenceOperator, providers *runtimeProviders) func() {
	return writeRules(operator, providers.declaredLenders, operator.permitLenderRules)
}

// writeStoreRules writes abstraction.storage/inventory.provide on each
// store:<name> an inventory source's declaration names, for its own program.
// The installation's local-stores declaration never passes through Declare;
// without this sweep the runtime accepts none of its stores and the storage
// inventory is empty on every installed machine.
func writeStoreRules(operator *inferenceOperator, providers *runtimeProviders) func() {
	return writeDeclaredRules(operator, providers, "store", operator.permitStoreRules)
}

// writeHostedApplyRules writes abstraction.credentials/apply on each enabled
// hosted host's saved credential for the runtime's own operator program,
// through ensureHostedApplyRule: the runtime's survey of a hosted host applies
// its saved credential as the runtime's own program, so a start after an
// unsigned update restores that permit. An existing rule, a deny included,
// stays as it is; a permit the person removed stays absent through its
// automatic receipt.
func writeHostedApplyRules(ctx context.Context, operator *inferenceOperator, providers *runtimeProviders) func() {
	var mu sync.Mutex
	var last []string
	report := func(err error) {
		if operator.report != nil {
			operator.report(err)
		} else {
			complain("runtime rights:", err)
		}
	}
	return func() {
		if operator.credentials == nil || operator.credentials.holder == nil {
			return
		}
		records, err := operator.holderRecords()
		if err != nil {
			report(err)
			return
		}
		var hosts []iwire.HostEntry
		for _, file := range providers.hostFiles() {
			if file.Disabled {
				continue
			}
			entry := file.hostEntry()
			if !entry.Hosted || entry.Credential == "" || entry.Kind == router.WireRemote {
				continue
			}
			if record, stored := records[entry.Credential]; !stored || record.State != cwire.StateActive {
				continue
			}
			hosts = append(hosts, entry)
		}
		signature := make([]string, 0, len(hosts))
		for _, entry := range hosts {
			signature = append(signature, entry.Name+"\x00"+entry.Credential+"\x00"+entry.Kind)
		}
		sort.Strings(signature)
		mu.Lock()
		unchanged := slices.Equal(signature, last)
		last = signature
		mu.Unlock()
		rights := operator.credentials.runtimeRights
		if unchanged {
			rights.flushAutomaticReceipts(ctx)
			rights.reportAutomaticReceiptFailure()
			return
		}
		by := rights.self()
		var errs []error
		for _, entry := range hosts {
			errs = append(errs, operator.ensureHostedApplyRule(ctx, by, entry, hostedApplyStartWhy))
		}
		if err := errors.Join(errs...); err != nil {
			report(err)
		}
	}
}

// droppedFlagNames are the flag names of dropped, which holds name and value
// pairs. A log line names the flags and never their values, which may name
// a person's folders.
func droppedFlagNames(dropped []string) []string {
	var names []string
	for i := 0; i < len(dropped); i += 2 {
		if !slices.Contains(names, dropped[i]) {
			names = append(names, dropped[i])
		}
	}
	return names
}

// hostProgramWords are the flags given that named a model host program, its
// engine or its state folder.
func hostProgramWords(engine, program, state string) []string {
	var words []string
	for _, f := range [][2]string{{"--engine", engine}, {"--program", program}, {"--state", state}} {
		if f[1] != "" {
			words = append(words, f[0])
		}
	}
	return words
}

// legacyHostHolds reports whether the model host line an earlier version
// wrote lists store/id. A registry that cannot be read reports false.
func legacyHostHolds(ctx context.Context, registry *wire.RegistryV2Client, store, id string) bool {
	page, err := registry.WithContext(ctx).DeclarationsPinned()
	if err != nil {
		return false
	}
	list := wire.DeclarationList{Outcome: page.Outcome, Revision: page.Revision}
	for _, entry := range page.Declarations {
		list.Declarations = append(list.Declarations, entry.State)
	}
	_, models := readHostDeclaration(list)
	return slices.ContainsFunc(models, func(m hostedModel) bool { return m.Store == store && m.Object == id })
}
