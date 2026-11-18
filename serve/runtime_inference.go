package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	"github.com/openabstractions/abstraction-inference/adapters/go/realtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	resourceplatform "github.com/openabstractions/abstraction-resource/go/platform"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	resourcewake "github.com/openabstractions/abstraction-resource/go/wake"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// inferenceHostsFile is the runtime's inference settings inside its state
// directory: the per-credential ceilings, the provider's bounds, and whether
// the products on this machine declare hosts (runtime_inference_declared.go).
// Its "local" and "hosted" entries are what the registration build wrote;
// each becomes a registry declaration of role host at the first start on this
// build and leaves the file (registry.go). An absent "declared" is true
// without "local" and false with it.
const inferenceHostsFile = "hosts.json"

// inferenceLocalHost is a model runtime on this machine: its kind and base URL.
type inferenceLocalHost struct {
	Kind string `json:"kind"`
	Base string `json:"base"`
	// Profiles and DeclaredBy are recorded for listing; empty profiles read as
	// the wire's default.
	Profiles   []string `json:"profiles,omitempty"`
	DeclaredBy string   `json:"declared_by,omitempty"`
}

// inferenceHostedHost is a provider endpoint the service reaches with a named
// credential.
type inferenceHostedHost struct {
	Name       string   `json:"name"`
	Base       string   `json:"base"`
	Wire       string   `json:"wire"`
	Credential string   `json:"credential"`
	Profiles   []string `json:"profiles,omitempty"`
	DeclaredBy string   `json:"declared_by,omitempty"`
}

type inferenceHosts struct {
	Local *[]inferenceLocalHost `json:"local"`
	// Declared adds the hosts products declare to Local; see inferenceHostsFile.
	Declared *bool                        `json:"declared,omitempty"`
	Hosted   []inferenceHostedHost        `json:"hosted"`
	Ceilings map[string]inference.Ceiling `json:"ceilings,omitempty"`
	// IdleMS, ResumeIdleMS and RetentionMS override the provider's bounds
	// when positive (inference.Config Idle, ResumeIdle and Retention).
	IdleMS       int64 `json:"idle_ms,omitempty"`
	ResumeIdleMS int64 `json:"resume_idle_ms,omitempty"`
	RetentionMS  int64 `json:"retention_ms,omitempty"`
}

// runtimeInference composes abstraction.inference/chat@1 into the user
// runtime: a router over the configured hosts, decisions from the runtime's
// rights policy, credentials applied by the in-process holder with the
// inference service as a designated consumer, ceilings kept in the state
// directory, and one log record per operation into the runtime's sink.
type runtimeInference struct {
	programReview *shippedProgramReview
	content       *runtimeContent
	provider      *inference.Provider
	// router is the router the provider reaches hosts through; the runtime also
	// publishes it as abstraction.router/router@1.
	router        *router.Router
	hostListing   func(context.Context, *identity.Peer, []router.HostState) ([]router.HostState, error)
	providerSetup bool
	// resources is who holds this machine's scarce resources, published as
	// abstraction.resource/table@1 and read by the router for its residency
	// answer (runtime_resources.go).
	resources      *runtimeResources
	host           *inferenceservice.Host
	remoteHost     *inferenceservice.Host
	endpoint       string
	remoteEndpoint string
	// operator serves operator@1 and owns the host configuration, local keys
	// and audit journal (runtime_inference_operator.go).
	operator *inferenceOperator
	// gateway opens and closes the gateway window from --gateway, the
	// persisted setting and operator@1 (runtime_inference_gateway.go).
	gateway *gatewayControl
	// standardPort holds the standard-port window and the extension origins
	// every window admits (runtime_inference_standard_port.go).
	standardPort *standardPortControl
	// providers is the provider declarations the runtime supervises and offers
	// as candidates and remote hosts (provider.go); nil without them.
	providers *runtimeProviders
	// provenance tells the router what the accepted inventory sources say this
	// machine holds (runtime_inventory.go); nil without providers.
	provenance *inventoryProvenance
	// stopRouterObserver owns the passive renewal observer.
	// It is installed before launch and joined by the one shutdown owner.
	stopRouterObserver      func()
	stopHostBindingRecovery func()
	stopRightsRecovery      func()
	stopResume              func()
	// closing makes Close run once; a second or concurrent Close returns
	// the first one's result.
	closing  sync.Once
	closeErr error
	// mediation owns the declaration-generation-pinned OA endpoints returned
	// by resolution for supported native providers.
	mediation *providerMediation
	// registry serves providers as abstraction.facade/registry@1 on
	// registryEndpoint (registry.go); nil without providers.
	registry         *registryHost
	registryEndpoint string
	// lending serves the declared lending provider as
	// abstraction.storage/lend@1 on lendingEndpoint (runtime_lending.go); nil
	// without providers.
	lending         *lendingHost
	lendingEndpoint string
	// unhookStanding removes the rights change hook that rechecks the
	// provider's running operations (runtime_standing.go).
	unhookStanding func()
	// unhookWindows removes the rights and local-key change hooks that
	// recheck the gateway window's realtime sessions.
	unhookWindows func()
}

// BindChatV3LogicalOwner lets trusted facade composition bind before it
// advertises the local application chat@3 candidate.
func (r *runtimeInference) BindChatV3LogicalOwner(owner string) error {
	if r == nil || r.provider == nil {
		return errors.New("runtime inference: provider unavailable")
	}
	return r.provider.BindChatV3LogicalOwner(owner)
}

// Serve serves chat@1 and operator@1. The gateway window, when open, closes
// when the IPC host stops.
func (r *runtimeInference) Serve(ctx context.Context) error {
	defer r.stopStanding()
	if r.mediation != nil {
		if err := r.mediation.Start(ctx); err != nil {
			if r.stopHostBindingRecovery != nil {
				r.stopHostBindingRecovery()
			}
			return err
		}
		defer func() { r.stopStanding(); r.mediation.Close() }()
	}
	if r.stopHostBindingRecovery != nil {
		defer r.stopHostBindingRecovery()
	}
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The router's model catalogue carries what the stores hold for as long
	// as the runtime serves.
	r.provenance.start(serveCtx)
	served := make(chan error, 2)
	go func() { served <- r.host.Serve(serveCtx) }()
	go func() { served <- r.remoteHost.Serve(serveCtx) }()
	err := <-served
	cancel()
	err = errors.Join(err, <-served)
	r.provenance.stop()
	r.gateway.stop()
	r.standardPort.stop()
	return err
}

// EmbedAvailable publishes embed@1 beside chat@1 on the same endpoint.
func (r *runtimeInference) EmbedAvailable() bool { return true }

// PreloadAvailable publishes preload@1 beside chat@1 on the same endpoint.
// A host whose provider cannot evaluate a prefix answers unsupported_feature.
func (r *runtimeInference) PreloadAvailable() bool { return true }

// TranscriptionAvailable publishes transcription@1 beside chat@1 on the same endpoint.
func (r *runtimeInference) TranscriptionAvailable() bool { return true }

// SpeechAvailable publishes speech@1 beside chat@1 on the same endpoint.
func (r *runtimeInference) SpeechAvailable() bool { return true }

// ImageAvailable publishes image@1 beside chat@1 on the same endpoint.
func (r *runtimeInference) ImageAvailable() bool   { return true }
func (r *runtimeInference) ImageV2Available() bool { return true }

// OperatorAvailable publishes operator@1 beside chat@1 on the same endpoint.
func (r *runtimeInference) OperatorAvailable() bool { return r.operator != nil }

// SpeedsAvailable publishes speeds@1 beside operator@1 on the same endpoint;
// it admits the callers operator@1 admits.
func (r *runtimeInference) SpeedsAvailable() bool { return r.operator != nil }

func (r *runtimeInference) ChatV2Available() bool { return true }

func (r *runtimeInference) SelectionOperatorV2Available() bool { return r.operator != nil }

func (r *runtimeInference) Close() error {
	r.closing.Do(func() { r.closeErr = r.shutdown() })
	return r.closeErr
}

func (r *runtimeInference) shutdown() error {
	if r.stopRightsRecovery != nil {
		r.stopRightsRecovery()
	}
	if r.stopHostBindingRecovery != nil {
		r.stopHostBindingRecovery()
	}
	r.provenance.stop()
	var providersErr error
	if r.providers != nil {
		providersErr = r.providers.Close()
	}
	if r.stopRouterObserver != nil {
		r.stopRouterObserver()
	}
	if r.stopResume != nil {
		r.stopResume()
	}
	r.stopStanding()
	r.gateway.stop()
	r.standardPort.stop()
	var mediationErr, registryErr, lendingErr error
	if r.mediation != nil {
		mediationErr = r.mediation.Close()
	}
	if r.registry != nil {
		registryErr = r.registry.Close()
	}
	if r.lending != nil {
		lendingErr = r.lending.Close()
	}
	r.resources.close()
	return errors.Join(mediationErr, providersErr, registryErr, lendingErr, r.host.Close(), r.remoteHost.Close(), r.provider.Close())
}

func (r *runtimeInference) stopStanding() {
	if r.unhookStanding != nil {
		r.unhookStanding()
	}
	if r.unhookWindows != nil {
		r.unhookWindows()
	}
	r.resources.stopStanding()
}

func inferenceEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("inference-v1", "inference", "inference")
}

func inferenceRemoteEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("inference-remote-v1", "inference-remote", "inference-remote")
}

func loadInferenceHosts(path string) (inferenceHosts, error) {
	var config inferenceHosts
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return config, err
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return config, fmt.Errorf("inference: %s: %w", path, err)
	}
	return config, nil
}

// usesDeclarations reports whether product declarations add local hosts.
func (c inferenceHosts) usesDeclarations() bool {
	if c.Declared != nil {
		return *c.Declared
	}
	return c.Local == nil
}

// routerHosts is every host the router reaches: the registry's declarations
// of role host, the mediated native inference providers, and the remote
// runtimes. Nothing else names a host.
// A paired-discovery error accompanies only the independently validated hosts;
// constructors refuse it, while live refresh withdraws peers and reports it.
// A paired name conflict is an ambiguous known name and returns no hosts.
func routerHosts(providers *runtimeProviders) ([]*router.Host, error) {
	return routerHostsObserved(providers, nil)
}

func routerHostsObserved(providers *runtimeProviders, evidence *providerReadEvidence) ([]*router.Host, error) {
	return routerHostsObservedContext(context.Background(), providers, evidence)
}

// errPairedDiscovery marks a failed read of paired hosts. The local hosts
// read with it stay complete.
var errPairedDiscovery = errors.New("inference: paired discovery")

// Known conflicts publish an empty route set even though the caller
// also receives an error explaining the conflict.
var errAmbiguousHost = errors.New("inference: ambiguous")

func routerHostsObservedContext(ctx context.Context, providers *runtimeProviders, evidence *providerReadEvidence) ([]*router.Host, error) {
	if providers == nil {
		return nil, nil
	}
	hosts := providers.hostRouterHostsObserved(ctx, evidence)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hosts = append(hosts, providers.nativeInferenceHostsObserved(ctx, evidence)...)
	hosts = append(hosts, providers.remoteHostsObserved(ctx, evidence)...)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pairedErr error
	{
		extra, err := providers.readPairedHostsContext(ctx)
		if err != nil && err.Outcome == pairedReadClash {
			// A local declaration holds an active peer's binding name. That
			// name is known and ambiguous, so no host is offered.
			return nil, fmt.Errorf("%w paired host name: %w", errAmbiguousHost, err)
		}
		if err != nil {
			// A failed paired read supplies no peer hosts. Independently read
			// registrations remain useful; the caller must retain this error.
			pairedErr = fmt.Errorf("%w: %w", errPairedDiscovery, err)
		} else {
			hosts = append(hosts, extra...)
		}
	}
	names := map[string]bool{}
	for _, host := range hosts {
		if names[host.Name] {
			return nil, fmt.Errorf("%w host name %q", errAmbiguousHost, host.Name)
		}
		names[host.Name] = true
	}
	return hosts, pairedErr
}

// inferenceRecordContract is the inference contract a record's call came
// through, read from its profile. A job's record names the contract its work
// ran on: image@1 for an image job, video@1 for a video job. Every log record
// of an inference call is named by this one reading; the live walkthrough of
// 2026-10-02 (D12) found image calls logged as chat@1.
func inferenceRecordContract(rec inference.Record) string {
	switch rec.ChatVersion {
	case 3:
		return inference.ChatV3Contract
	case 4:
		return inference.ChatV4Contract
	}
	switch rec.Profile {
	case "preload":
		return inference.PreloadContract
	case router.ProfileEmbed:
		return inference.EmbedContract
	case router.ProfileImage:
		return inference.ImageContract
	case router.ProfileVideo:
		return inference.VideoContract
	case router.ProfileSpeech:
		return inference.SpeechContract
	case router.ProfileTranscription:
		return inference.TranscriptionContract
	case router.ProfileLive:
		return inference.LiveContract
	}
	return inference.Contract
}

// inferenceLogRecord is the runtime log's record of one inference call or
// refusal: names and counts, never content. A call a named
// selection policy routed also names the preferred model and host and the
// selection reason, so a fallback is never read as the preferred route.
func inferenceLogRecord(rec inference.Record, at time.Time) logstore.Record {
	attrs := map[string]string{"profile": rec.Profile, "route": rec.Route, "rung": rec.Rung, "operation": rec.Operation, "account": rec.Account, "program": rec.Program, "host": rec.Host, "domain": remoteAuditLabel(rec.Domain), "claim": remoteAuditLabel(rec.Claim),
		"model": rec.Model, "family": rec.Family, "credential": rec.Credential, "outcome": rec.Outcome, "reason": rec.Reason, "host_reason": rec.HostReason,
		"ceiling": rec.Ceiling, "tokens_in": strconv.FormatInt(rec.TokensIn, 10), "tokens_out": strconv.FormatInt(rec.TokensOut, 10),
		"audio_seconds": strconv.FormatInt(rec.AudioSeconds, 10), "characters": strconv.FormatInt(rec.Characters, 10), "wall_ms": strconv.FormatInt(rec.WallMS, 10),
		"preferred_model": rec.Preferred, "preferred_host": rec.PreferredHost, "selection": rec.Selection}
	if usage := rec.ChatUsage; usage != nil && usage.CacheRead != nil {
		cached := *usage.CacheRead
		attrs["cache_read_tokens"] = strconv.FormatInt(cached, 10)
		attrs["gen_ai.usage.cache_read.input_tokens"] = attrs["cache_read_tokens"]
		total := rec.TokensIn
		if usage.Input != nil {
			total = *usage.Input
		}
		if (rec.ChatVersion < 3 || usage.Input != nil) && cached >= 0 && total >= cached {
			attrs["cache_miss_tokens"] = strconv.FormatInt(total-cached, 10)
		}
	}
	if rec.ChatVersion >= 3 {
		attrs["gen_ai.operation.name"] = "chat"
		attrs["gen_ai.provider.name"] = "openabstractions"
		attrs["gen_ai.request.model"], attrs["gen_ai.response.model"] = rec.Model, rec.Model
		if rec.Preferred != "" {
			attrs["gen_ai.request.model"] = rec.Preferred
		}
		delete(attrs, "tokens_in")
		delete(attrs, "tokens_out")
		if rec.ChatUsage != nil {
			for key, value := range map[string]*int64{"tokens_in": rec.ChatUsage.Input, "tokens_out": rec.ChatUsage.Output, "cache_write_tokens": rec.ChatUsage.CacheWrite, "reasoning_tokens": rec.ChatUsage.Reasoning} {
				if value != nil {
					attrs[key] = strconv.FormatInt(*value, 10)
				}
			}
		}
		attrs["finish_reason"] = rec.FinishReason
		for source, target := range map[string]string{"tokens_in": "gen_ai.usage.input_tokens", "tokens_out": "gen_ai.usage.output_tokens", "cache_write_tokens": "gen_ai.usage.cache_creation.input_tokens", "reasoning_tokens": "gen_ai.usage.reasoning.output_tokens"} {
			if value, present := attrs[source]; present {
				attrs[target] = value
			}
		}
		if rec.FinishReason != "" {
			// The logging owner's attributes are strings. Preserve the semantic
			// convention's array shape as JSON for an exporter's typed conversion.
			finish, _ := json.Marshal([]string{rec.FinishReason}) // string arrays encode
			attrs["gen_ai.response.finish_reasons"] = string(finish)
		}
	}
	if timing := rec.Timing; timing != nil {
		attrs["oa.inference.end_to_end_ms"] = strconv.FormatInt(rec.WallMS, 10)
		for key, value := range map[string]*int64{
			"oa.inference.queue_ms": timing.QueueMS, "oa.inference.load_ms": timing.LoadMS,
			"oa.inference.restore_ms": timing.RestoreMS, "oa.inference.prefill_ms": timing.PrefillMS,
			"oa.inference.decode_ms": timing.DecodeMS, "oa.inference.load_bytes": timing.LoadBytes,
			"oa.inference.prefill_tokens":  timing.PrefillTokens,
			"oa.inference.relay_ms":        timing.RelayMS,
			"oa.inference.cache_evictions": timing.CacheEvictions,
		} {
			if value != nil {
				attrs[key] = strconv.FormatInt(*value, 10)
			}
		}
		if timing.ReusedTokens != nil && attrs["gen_ai.usage.cache_read.input_tokens"] == "" {
			attrs["gen_ai.usage.cache_read.input_tokens"] = strconv.FormatInt(*timing.ReusedTokens, 10)
		}
		if timing.PrefillMS != nil {
			attrs["gen_ai.server.time_to_first_token"] = strconv.FormatFloat(float64(*timing.PrefillMS)/1000, 'f', -1, 64)
		}
		for key, value := range map[string]string{"oa.inference.load": timing.Load, "oa.inference.load_source": timing.LoadSource, "oa.inference.restore": timing.Restore, "oa.inference.restore_cause": timing.RestoreCause} {
			if value != "" {
				attrs[key] = value
			}
		}
		for key, value := range map[string]*float64{"oa.engine.prompt_ms": timing.Engine.PromptMS, "oa.engine.decode_ms": timing.Engine.DecodeMS} {
			if value != nil {
				attrs[key] = strconv.FormatFloat(*value, 'f', -1, 64)
			}
		}
	}
	if delegated := rec.DelegatedTiming; delegated != nil {
		attrs["oa.remote.timing"] = "delegated"
		timing := delegated.Timing
		for key, value := range map[string]*int64{
			"queue_ms": timing.QueueMs, "load_ms": timing.LoadMs, "restore_ms": timing.RestoreMs,
			"prefill_ms": timing.PrefillMs, "decode_ms": timing.DecodeMs,
			"prefill_tokens": timing.PrefillTokens, "reused_tokens": timing.ReusedTokens,
		} {
			if value != nil {
				attrs["oa.remote."+key] = strconv.FormatInt(*value, 10)
			}
		}
		if timing.Load != nil {
			attrs["oa.remote.load"] = string(*timing.Load)
		}
		if timing.LoadSource != nil {
			attrs["oa.remote.load_source"] = string(*timing.LoadSource)
		}
		if served := delegated.ServedBy; served != nil {
			attrs["oa.remote.place"] = string(served.Place)
			attrs["oa.remote.server"] = remoteAuditLabel(served.Server)
			attrs["oa.remote.machine"] = remoteAuditLabel(served.Machine)
		}
	}
	for k, v := range attrs {
		if v == "" {
			delete(attrs, k)
		}
	}
	return logstore.Record{Time: logstore.At(at), Level: logstore.LevelInfo, Msg: inferenceRecordContract(rec), Attrs: attrs}
}

// writeInferenceLog writes the record with its local proven caller as the
// private subject, so ReadAboutCaller returns it to that caller. A
// claim relayed by a paired runtime is not a proven local caller and leaves
// the record unstamped. served names the program of the local host that
// served the call, which links that program's records to the caller's error
// context; "" names none.
func writeInferenceLog(sink logstore.Sink, rec inference.Record, at time.Time, served func(host string) string) error {
	owned, hasCallerAttribution := sink.(runtimeCallerLogWriter)
	if hasCallerAttribution {
		sink = owned.Sink
	}
	record := inferenceLogRecord(rec, at)
	out := sink
	if rec.Claim == "" && identity.ValidSubjectProgram(rec.Program) {
		if about, err := logstore.AboutCaller(sink, rec.Program); err == nil {
			out = about
			if hasCallerAttribution && rec.ChatVersion >= 3 && rec.ChatInputSize != nil {
				// The numeric summary belongs only on the attributed row.
				const maxChatInputSizeBytes = 2048
				if data, err := json.Marshal(rec.ChatInputSize); err == nil && len(data) <= maxChatInputSizeBytes {
					record.Attrs["oa.inference.chat_input_size"] = string(data)
				}
			}
			if program := servedProgram(served, rec.Host); program != "" {
				if by, err := logstore.ServedBy(about, program); err == nil {
					out = by
				}
			}
		}
	}
	return out.Write(record)
}

func servedProgram(served func(string) string, host string) string {
	if served == nil || host == "" {
		return ""
	}
	return served(host)
}

// hostProgram is the declared program of the local provider serving host,
// or "" when no local provider of that name runs. A shared interpreter names
// every program it runs, so it names none here.
func (p *runtimeProviders) hostProgram(host string) string {
	if p == nil {
		return ""
	}
	s := p.lookup(host)
	if s == nil || identity.ScriptHostProgram(s.file.Declaration.Program, identity.Code{}) {
		return ""
	}
	return s.file.Declaration.Program
}

// composeInference needs the composed credentials: its policy decides and its
// holder applies. Without a state directory there is neither, and inference is
// omitted.
// bindHostRights gives Rights the runtime's host binding view: the binding a
// decision reads, a damaged declaration, and the wait for the next
// publication, which also ends at each commit of the rules from the first
// decision on, and whether a routed binding is on its way to the view.
func bindHostRights(policy *rightspolicy.DecisionPolicy, b *runtimeHostBindings) {
	policy.CurrentHostBinding = b.currentHostBinding
	policy.HostDamaged = b.hostDamaged
	policy.HostBindingWait = b.hostBindingWait
	policy.HostBindingComing = b.hostBindingComing
	policy.OnChange(b.signalRules)
}

func composeInference(ctx context.Context, options runtimeFlags, c *runtimeCredentials, sink logstore.Sink, report func(error)) (*runtimeInference, error) {
	if c == nil {
		if options.gateway != "" {
			return nil, errors.New("--gateway needs the runtime's credentials and rights state; give --state-dir")
		}
		return nil, nil
	}
	state, err := credentialsState(options)
	if err != nil || state == "" {
		return nil, err
	}
	dir := filepath.Join(state, "inference")
	content, err := composeContent(options, state, c.runtimeRights)
	if err != nil {
		return nil, err
	}
	if c.holder != nil {
		keys := holderTextKeys{holder: c.holder}
		if c.runtimeRights != nil {
			keys.self = c.runtimeRights.self().Program
		}
		if err := content.enableText(textStoreDir(state), keys); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The state the registration build wrote moves to the registry once.
	if err := migrateProviderState(state, report); err != nil {
		report(fmt.Errorf("runtime providers: migration: %w", err))
	}
	config, err := loadInferenceHosts(filepath.Join(dir, inferenceHostsFile))
	if err != nil {
		return nil, err
	}
	// Declarations are optional: a runtime whose providers directory cannot
	// be read serves inference without them and reports why. It then reaches
	// no host either, because the registry is the one directory of hosts.
	providers, err := openRuntimeProviders(options, state, config, report)
	if err != nil {
		report(fmt.Errorf("runtime providers: %w", err))
		providers = nil
	}
	if rights := c.runtimeRights; rights != nil && rights.policy != nil {
		bindings := &runtimeHostBindings{rights: rights, startedView: make(chan struct{}), startedRights: make(chan struct{}), startupRead: make(chan struct{}), recovery: make(chan struct{}, 1)}
		c.hostBindings = bindings
		bindHostRights(rights.policy, bindings)
		if providers != nil {
			providers.hostBindings = bindings
		}
	}
	if providers != nil && c.runtimeRights != nil {
		// A declaration's recorded declarer resolves to the Panel or the
		// Presenter only while it is that image this runtime admits.
		rights := c.runtimeRights
		rights.sourceRegistrations = providers.sourceRegistrations
		memory := &product.SourceTitleMemory{Path: filepath.Join(dir, product.SourceTitleMemoryFile)}
		listed := func(name string) string {
			exe, err := os.Executable()
			if err != nil {
				return ""
			}
			return product.ListedAppTitle(product.ListedAppsPath(exe), name)
		}
		rights.sourceAppTitles = func(ctx context.Context, unread func(error)) product.AppTitles {
			if rights.applications == nil {
				return product.AppTitles{Listed: listed, Remembered: memory.Title}
			}
			byProgram := func(program string) string {
				title, err := rights.applications.applicationTitleForProgram(ctx, program)
				if err != nil {
					unread(err)
				}
				return title
			}
			return product.AppTitles{ByProgram: byProgram, ByName: rights.applications.applicationTitle, Listed: listed, Remembered: memory.Title}
		}
		rights.sourceTitleMemory = memory
		providers.applicationForProgram = func(ctx context.Context, program string) (string, error) {
			if rights.applications == nil {
				return "", nil
			}
			return rights.applications.applicationNameForProgram(ctx, program, true)
		}
		providers.agentEnrollment = func(ctx context.Context, application string) (string, bool, error) {
			if rights.applications == nil {
				return "", false, nil
			}
			result := rights.applications.currentAgentEnrollment(ctx, application)
			if result.Outcome != applications.OutcomePage || result.Enrollment == nil {
				return "", false, nil
			}
			return result.Enrollment.Program, result.Enrollment.State == applications.AgentEnrollmentStateEnrolled, nil
		}
		providers.takeoverRules = rights.movePackageRules
		providers.takeoverBlocks = rights.movePackageBlocks
		providers.packageWordRules = rights.carryHostRules
		providers.operatorCaller = rights.isOperator
		providers.admittedOperator = func(component, program string) bool {
			switch component {
			case "oa:panel":
				return rights.matchesPanel(context.Background(), fileid.Self, program, fileid.RefuseLinks)
			case "oa:presenter":
				return rights.matchesPresenter(context.Background(), fileid.Self, program, fileid.RefuseLinks)
			}
			return false
		}
	}
	r := router.NewWithHTTPClient(runtimeEngineHTTPClient(providers, 2*time.Second))
	r.SetLifetime(ctx)
	r.ReadingEvery = options.routerReadingEvery
	if providers != nil && providers.hostBindings != nil {
		providers.hostBindings.router = r
	}
	r.SetFamilyTitleLookup(providers.familyTitles(engineFamilyTitles()))
	// Who holds the card is measured once, by the table, and read from there.
	resources := composeResources(state, r, c.runtimeRights, sink, report)
	r.SetResidency(tableResidency{table: resources.table})
	var programReview *shippedProgramReview
	if providers != nil {
		providers.registrationDirectory = providers.readyRegistrationDirectory.Load
		if c.runtimeRights != nil {
			c.runtimeRights.packageImages = providers.admittedPackageImages
			providers.settlePackageImages = c.runtimeRights.settlePackageImages
		}
		r.SetModelOffersSource(providers.routerModelOffers)
		providers.shippedImageUpdated = func() {
			if sink != nil {
				if err := sink.Write(logstore.Record{Time: logstore.At(time.Now()), Level: logstore.LevelInfo, Msg: "OA updated its model service"}); err != nil {
					report(err)
				}
			}
		}
		// The initial adoption can precede Asks composition. Retain its complete
		// snapshot until the existing native question keeper is attached.
		programReview = &shippedProgramReview{report: report}
		providers.stopProgramReview = programReview.closeReview
		providers.shippedImagesUnresolved = programReview.snapshot
		providers.programReviewQuestion = programReview.openQuestion
		providers.programReviewUnavailable = programReview.unavailable
		providers.programReviewProviderQuestion = programReview.providerQuestion
		providers.programReviewNeed = programReview.need
		programReview.lockProviderMask = providers.lockProgramReviewMask
		programReview.lockProviderIntent = providers.lockProgramReviewIntent
		providers.programReviewChanged = programReview.requestRecheck
		providers.routerHostSnapshot = func() ([]router.HostState, time.Time) {
			states, _, _, _, at := r.CommittedResidency()
			return states, at
		}
		providers.routerHostStates = func() []router.HostState {
			states, _, _, _, _ := r.CommittedResidency()
			return states
		}
		// The inventory reports the context one conversation gets on the
		// model host, from this machine's pool and the person's choice.
		catalogue := func(ctx context.Context) modelservice.Catalogue { return chatCatalogue(ctx, providers) }
		providers.conversationContext = planConversationContext(catalogue, tablePool(resources.table), modelContextChoice(func() (typedContextReader, error) {
			return runtimeConfigClient(options)
		}))
		providers.storeLists.useDownloadRoot(options.jobRoot)
		providers.storeRootsSetting = storeRootsSetting(func() (typedContextReader, error) {
			return runtimeConfigClient(options)
		})
		if options.composedProviders != nil {
			options.composedProviders(providers)
		}
	}
	runtimeProgram := c.operators[0]
	c.hostedCredential = func(name string) string {
		for _, h := range r.Hosts() {
			if h.Name == name && h.Hosted && h.Wire != router.WireRemote {
				return h.Credential
			}
		}
		return ""
	}
	// Among hosted servers that could serve one call, the router takes one
	// the caller may already use (hostedStanding).
	r.UseHostedStanding(c.hostedStanding)
	// The router reads hosted listings as the runtime's own program. Its
	// survey asks nobody: OpenAbstractions reading the models of a key the
	// person just entered is no question for them.
	r.UseCredentials(func(ctx context.Context, consumer, name, target string) (map[string]string, error) {
		result := c.applyInferenceCredential(asServing(ctx), cwire.Use{Subject: cwire.Subject{Account: c.owner, Program: runtimeProgram}, Consumer: consumer, Name: name, Target: target}, true)
		if result.Outcome != cwire.ApplyOutcomeApplied {
			return nil, &router.CredentialRefusal{Outcome: result.Outcome.String(), Name: name}
		}
		return result.Headers, nil
	})
	ceilings, err := inference.OpenCeilings(filepath.Join(dir, "ceilings.json"), nil, nil)
	if err != nil {
		return nil, err
	}
	journal, err := inference.OpenJournal(filepath.Join(dir, inferenceJournalFile), 0, nil)
	if err != nil {
		return nil, err
	}
	operator, err := newInferenceOperator(dir, c, r, ceilings, journal, report)
	if err != nil {
		return nil, err
	}
	operator.providers = providers
	operator.cardPool = tablePool(resources.table)
	if providers != nil && providers.hostBindings != nil {
		bindings := providers.hostBindings
		r.OnSourceRead = func(complete bool) {
			if complete {
				bindings.requestSourceRecovery()
			}
		}
	}
	rightsRecovery, stopRightsRecovery := startInferenceRightsRecovery(c.runtimeRights, c.hostBindings)
	if c.runtimeRights != nil {
		c.runtimeRights.rightsRecovery = rightsRecovery
	}
	recoveryOwned := false
	defer func() {
		if !recoveryOwned {
			stopRightsRecovery()
		}
	}()
	var wakeClient *resclient.LeasesClient
	leaseEndpoint, leaseErr := resourceTableEndpoint(options)
	var leaseTransport listen.FrameClient
	if leaseErr == nil {
		leaseTransport, leaseErr = runtimeSelfTransport(leaseEndpoint)
	}
	if leaseErr == nil {
		wakeClient = resclient.NewLeasesClient(leaseTransport)
	} else {
		report(leaseErr)
	}
	resumeEvents, stopResume, resumeErr := resourceplatform.WatchResume(ctx)
	if resumeErr != nil {
		report(resumeErr)
	}
	resumeOwned := false
	defer func() {
		if !resumeOwned && stopResume != nil {
			stopResume()
		}
	}()
	cfg := inference.Config{Router: r, Ceilings: ceilings, SpeedsPath: filepath.Join(dir, "speeds.json"), OnError: report, ResolveContent: content.read, OpenContent: content.open, StoredText: content.storedText(), HoldStoredText: content.holdStoredText(), PrepareContentWrite: content.prepareWrite,
		SingleSend:  true,
		PairedReach: providers.pairedReachFor,
		LocalHTTP:   providers.localInferenceHTTP,
		Power:       requestPower,
		// A model only a declaration waiting for the person's Keep names
		// answers approval:pending, never not-here.
		Waiting:            providers.waitingReason,
		AwaitIntegration:   providers.awaitIntegration,
		ResolveSelectionV2: operator.ResolveSelectionV2,
		// transcription@1 and speech@1 StartByPolicy resolve only a policy
		// the caller's kept declaration names as a chooser.
		DeclaredChooser: providers.declaredChooser,
		LiveDialer:      realtime.Dial,
		// Admit waits for an on-demand declared native provider's readiness
		// once the router has picked it; nil providers admits every
		// host unconditionally.
		Admit: providers.registrationAdmit,
		Decide: func(ctx context.Context, subject inference.Subject, action, resource string) (string, error) {
			providers.offerChatActivation(ctx, action)
			return rightsRecovery.decide(ctx, c, subject, action, resource)
		},
		// A running operation or job is decided again, asking nobody, on
		// each live input, each job poll, each committed rights change and
		// the provider's clock.
		Standing: func(ctx context.Context, subject inference.Subject, host, credential string) (string, error) {
			return rightsRecovery.standing(ctx, c, subject, host, credential)
		},
		// A refused job's cancel reuses its plan's headers once; the
		// credential audit records it.
		CancelledWith: func(_ context.Context, s inference.Subject, consumer, name, target string) {
			c.holder.RecordCancel(cwire.Use{Subject: cwire.Subject{Account: s.Account, Program: s.Program}, Consumer: consumer, Name: name, Target: target})
		},
		// A consuming request refused for want of its input profile admits the
		// paired first-use question. A call or job refused for want of
		// its output profile is asked about by content.prepareWrite, which
		// every generated output passes, so AskOutput stays nil here and the
		// question has one owner.
		AskInput: c.runtimeRights.askInput,
		Apply: func(ctx context.Context, s inference.Subject, consumer, name, target string) (map[string]string, string) {
			result := c.applyInferenceCredential(ctx, cwire.Use{Subject: cwire.Subject{Account: s.Account, Program: s.Program}, Consumer: consumer, Name: name, Target: target}, false)
			return result.Headers, result.Outcome.String()
		},
		Record: func(rec inference.Record) {
			// Terminal operation records follow publication of the ended state.
			if rec.Operation != "" {
				content.retentionChanged(contentHolderChanged)
			}
			if err := journal.Append(rec); err != nil {
				report(err)
			}
			if sink == nil {
				return
			}
			if err := writeInferenceLog(sink, rec, time.Now(), providers.hostProgram); err != nil {
				report(err)
			}
		}}
	if providers != nil && providers.hostBindings != nil {
		cfg.AwaitHostPublication = rightsRecovery.awaitHostPublication
		cfg.AwaitBindingProjection = providers.awaitProjection
	}
	// A chat admitted to wait for Rights holds the first-use questions its
	// later decision raises, as the gateway window holds a refused call.
	// The Asks owner attaches its wait to the rights after this
	// composition; it is read at the call.
	if rights := c.runtimeRights; rights != nil {
		cfg.AwaitQuestions = func(ctx context.Context, s inference.Subject, ids []string) bool {
			if rights.awaitQuestions == nil {
				return false
			}
			return rights.awaitQuestions(ctx, rwire.Subject{Account: s.Account, Program: s.Program}, ids)
		}
	}
	if config.IdleMS > 0 {
		cfg.Idle = time.Duration(config.IdleMS) * time.Millisecond
	}
	if config.ResumeIdleMS > 0 {
		cfg.ResumeIdle = time.Duration(config.ResumeIdleMS) * time.Millisecond
	}
	if config.RetentionMS > 0 {
		cfg.Retention = time.Duration(config.RetentionMS) * time.Millisecond
	}
	cfg.Resume = resumeEvents
	if wakeClient != nil {
		cfg.Wake = inferenceWake(wakeClient, report)
	}
	provider, err := inference.New(cfg)
	if err != nil {
		return nil, err
	}
	if providers != nil {
		providers.mu.Lock()
		providers.awaitBindingRuns = provider.AwaitBindingRuns
		providers.mu.Unlock()
		if err := operator.refreshHostsContext(context.Background(), false); err != nil {
			report(err)
		}
	}
	// A live request holds the request input it names.
	content.sink, content.report = sink, report
	// Generated output is tmp: held for its operation's result
	// retention, then for the person's tmp_max_retention, read on every pass.
	content.outputRetention = cfg.Retention
	content.readTmp = func(ctx context.Context) (time.Duration, string, error) {
		reader, err := runtimeConfigClient(options)
		if err != nil {
			return 0, "", err
		}
		return readTmpMaxRetention(ctx, reader.ReadTypedContext)
	}
	content.readBudget = func(ctx context.Context) (int64, bool, error) {
		reader, err := runtimeConfigClient(options)
		if err != nil {
			return 0, false, err
		}
		return readAppBudget(ctx, reader.ReadTypedContext)
	}
	content.addInputHolder(func() (map[string]bool, error) { return provider.NamedInputs(), nil })
	relayed := func(peer *identity.Peer, digest string) (inference.Subject, bool) {
		return provider.RelayedInput(digest, content.relayedTo(peer))
	}
	content.relayed.Store(&relayed)
	endpoint, err := inferenceEndpoint(options)
	if err != nil {
		//unchecked: tearing down what was already built before returning err, which this call already reports
		provider.Close()
		return nil, err
	}
	// The ordinary endpoint serves on this PC, then on the person's
	// paired runtimes the person allowed; never on a hosted server.
	h, err := inferenceservice.ListenForPlacement(endpoint, provider, inference.ExecutionPersonsComputers)
	if err != nil {
		//unchecked: tearing down what was already built before returning err, which this call already reports
		provider.Close()
		return nil, err
	}
	// Local chat applications resolve chat@3 for visible loading,
	// thinking and per-session conversation labels.
	h.ApplicationChatV3 = true
	h.StoreRequestPiece = content.requestPieces()
	h.OnError = report
	h.AwaitQuestions = c.runtimeRights.awaitNativeQuestions
	h.ConfirmAllowedQuestions = c.runtimeRights.confirmNativeAllowedQuestions
	h.PendingQuestions = c.runtimeRights.pendingNativeQuestions
	h.Operator = operator
	// speeds@1 admits the callers operator@1 admits.
	h.SpeedsAdmit = func(ctx context.Context, caller inference.Subject) string {
		return operator.gate(ctx, caller, inference.ActionHostManage)
	}
	h.SelectionOperatorV2 = operator
	remoteEndpoint, err := inferenceRemoteEndpoint(options)
	if err != nil {
		//unchecked: tearing down what was already built before returning err, which this call already reports
		h.Close()
		//unchecked: tearing down what was already built before returning err, which this call already reports
		provider.Close()
		return nil, err
	}
	remoteHost, err := inferenceservice.ListenForPlacement(remoteEndpoint, provider, inference.ExecutionHosted)
	if err != nil {
		//unchecked: tearing down what was already built before returning err, which this call already reports
		h.Close()
		//unchecked: tearing down what was already built before returning err, which this call already reports
		provider.Close()
		return nil, err
	}
	// Hosted models speak chat@3 and chat@4 under the same hosted
	// admission as chat@1.
	remoteHost.ApplicationChatV3 = true
	remoteHost.StoreRequestPiece = content.requestPieces()
	remoteHost.OnError = report
	remoteHost.AwaitQuestions = c.runtimeRights.awaitNativeQuestions
	remoteHost.ConfirmAllowedQuestions = c.runtimeRights.confirmNativeAllowedQuestions
	remoteHost.PendingQuestions = c.runtimeRights.pendingNativeQuestions
	// The original endpoint remains the concrete local-execution binding.
	composed := &runtimeInference{provider: provider, router: r, resources: resources, host: h, remoteHost: remoteHost, endpoint: endpoint, remoteEndpoint: remoteEndpoint, operator: operator, content: content}
	composed.stopRightsRecovery = stopRightsRecovery
	composed.stopResume = stopResume
	recoveryOwned = true
	resumeOwned = true
	composed.programReview = programReview
	c.runtimeRights.providerSetupGuard = func(ctx context.Context, p asks.PermissionRequest) (func() error, error) {
		return c.providerSetupGuard(ctx, p, r.Hosts, func() []providerFile {
			if providers == nil {
				return nil
			}
			return providers.hostFilesObserved(ctx, nil)
		}, ceilings)
	}
	composed.providerSetup = true
	composed.hostListing = func(ctx context.Context, peer *identity.Peer, hosts []router.HostState) ([]router.HostState, error) {
		view, err := c.callerHostListing(ctx, peer, hosts)
		if err != nil {
			return nil, err
		}
		var files []providerFile
		if providers != nil {
			files = providers.hostFiles()
		}
		return projectCallerHostBindings(view, files), nil
	}
	composed.unhookStanding = recheckInferenceOnChange(c.runtimeRights, provider)
	// Engine check's own runtime opens no gateway window, on the standard
	// port or any other: its operator methods read unavailable, and the check opens no TCP (48.3).
	if !options.engineCheck {
		composeGatewayWindows(ctx, composed, operator, dir, cfg.Record, report)
		composed.unhookWindows = recheckWindowsOnChange(c.runtimeRights, c.holder, composed.gateway.recheck)
	}
	if providers != nil {
		providers.decide = func(ctx context.Context, program, action, resource string) bool {
			return c.runtimeRights.decide(ctx, rwire.Subject{Account: c.owner, Program: program}, action, resource).Outcome == rwire.DecisionOutcomePermitted
		}
		if move, ok := providers.installMove(); ok {
			// Receipts move first; the rules, which read every rule, are
			// carried beside readiness once the start permits are carried.
			c.runtimeRights.carryMovedReceipts(move)
			go func() {
				if c.runtimeRights.awaitStartupCarry(ctx) {
					c.runtimeRights.repairMovedRules(ctx, move, report)
				}
			}()
		}
		providers.remotesChanged = func() error { return operator.refreshHosts(ctx) }
		composed.providers = providers
		c.host.OnStored = operator.credentialStored
		composed.provenance = newInventoryProvenance(providers, r, report)
		if composed.provenance != nil {
			provenance, bindings := composed.provenance, providers.hostBindings
			r.SetListGate(func(ctx context.Context) error {
				if err := provenance.awaitRunning(ctx); err != nil {
					return err
				}
				return bindings.awaitSettled(ctx)
			})
			composed.provenance.rights = rightsRecovery
			if resources != nil && resources.table != nil {
				composed.provenance.busy = resources.holds
			}
		}
		composed.mediation, err = newProviderMediation(endpoint, provider, providers, report, c.runtimeRights.awaitNativeQuestions, c.runtimeRights.pendingNativeQuestions)
		if err != nil {
			//unchecked: tearing down what was already built before returning err, which this call already reports
			composed.Close()
			return nil, err
		}
		providers.watchHostRefresh(func(ctx context.Context, reason string) error {
			err := operator.refreshHostsContext(ctx, true, reason)
			if err != nil && ctx.Err() == nil {
				report(err)
			}
			return err
		})
		registryAt, err := registryEndpoint(options)
		if err == nil {
			composed.registry, err = listenRegistry(registryAt, &runtimeRegistry{providers: providers, operator: operator}, c.owner, report)
		}
		if err != nil {
			//unchecked: tearing down what was already built before returning err, which this call already reports
			composed.Close()
			return nil, fmt.Errorf("runtime registry: %w", err)
		}
		composed.registryEndpoint = registryAt
		// Lending is mediated like every other provider call: an application
		// resolves this runtime, and the runtime decides the engine's rule
		// before it reaches the provider that writes the link.
		lendingAt, err := lendingEndpoint(options)
		if err == nil {
			composed.lending, err = listenLending(lendingAt, &runtimeLending{providers: providers, rights: c.runtimeRights}, c.owner, report)
		}
		if err != nil {
			//unchecked: tearing down what was already built before returning err, which this call already reports
			composed.Close()
			return nil, fmt.Errorf("runtime lending: %w", err)
		}
		composed.lendingEndpoint = lendingAt
	}
	composed.startHostBindingRecovery()
	composed.startRouterObserver()
	return composed, nil
}

// inferenceWake holds the wake lease in the calling app's name through the
// resource service's delegated acquire. The resource service decides the
// app's own hold-awake rule. A program without the rule runs its calls without
// the hold, reported once per program.
func inferenceWake(client *resclient.LeasesClient, report func(error)) func(context.Context, inference.Subject, string) (func(), error) {
	var refused sync.Map
	return func(ctx context.Context, subject inference.Subject, why string) (func(), error) {
		held, err := (resourcewake.Holder{Client: client, Subject: &rwire.Subject{
			Account: subject.Account, Program: subject.Program}}).HoldContext(ctx, filepath.Base(subject.Program), why)
		if errors.Is(err, resourcewake.ErrNotPermitted) {
			if _, told := refused.LoadOrStore(subject, true); !told {
				report(fmt.Errorf("inference: %s runs its model calls without keeping the computer awake: %w", subject.Program, err))
			}
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return func() { _ = held.Release() }, nil
	}
}

// openWindows opens the standard-port window from its setting and the
// gateway window from flag or its setting. The runtime calls it once the
// asks book is composed: a window captures the first-use wait and the
// pending-question names at its open, and a call refused for its first-use
// answer is held on that wait.
func (r *runtimeInference) openWindows(flag string) error {
	if r == nil {
		if flag != "" {
			return fmt.Errorf("--gateway %s: this runtime opens no gateway window", flag)
		}
		return nil
	}
	r.standardPort.start()
	if err := r.gateway.start(flag); err != nil {
		return fmt.Errorf("--gateway %s: %w", flag, err)
	}
	return nil
}

func (r *runtimeInference) startHostBindingRecovery() {
	if r.providers == nil || r.providers.hostBindings == nil {
		return
	}
	b := r.providers.hostBindings
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.stopHostBindingRecovery = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		b.recover(ctx, func(ctx context.Context) {
			if err := r.operator.refreshHostsContext(ctx, true); err != nil && ctx.Err() == nil {
				r.operator.report(err)
			}
		})
	}()
}

func (r *runtimeInference) startRouterObserver() {
	stop, done := make(chan struct{}), make(chan struct{})
	r.stopRouterObserver = func() {
		close(stop)
		<-done
	}
	go r.runRouterObserver(stop, done, r.router.Renewed())
}

func (r *runtimeInference) runRouterObserver(stop <-chan struct{}, done chan<- struct{}, renewed <-chan struct{}) {
	defer close(done)
	select {
	case <-stop:
		return
	default:
	}
	// operator@1 ObserveOperator reads again after each renewal.
	r.operator.followRouter(stop, renewed)
}

// configure publishes chat@1, its router as router@1 and the resource table as
// table@1, and registers the inference rights actions. No rule is granted: an
// application calls complete only under an explicit rule, and reads or routes
// only under one. A program with no table.read rule still reads its own rows,
// which is the rule and not an omission.
func (r *runtimeInference) configure(o *host.Options, routerEndpoint, resourceEndpoint string) {
	if r == nil {
		return
	}
	o.Inference, o.InferenceEndpoint, o.InferenceRemoteEndpoint = r, r.endpoint, r.remoteEndpoint
	r.content.configure(o)
	o.Router, o.RouterEndpoint = r.router, routerEndpoint
	o.RouterHostListing = r.hostListing
	if r.providerSetup && r.hostListing != nil {
		o.RouterGuarantees = []string{router.GuaranteeProviderSetup}
	}
	o.ResourceTable, o.ResourceTableEndpoint = r.resources.table, resourceEndpoint
	o.ResourceLeases = r.resources.book
	o.ResourceEnforcer = runtimeDownloadWakeEnforcer
	o.RightsActions = append(o.RightsActions, iwire.ResourceActions...)
	o.RightsActions = append(o.RightsActions, host.ResourceTableReadAction,
		resourceservice.ActionHold, resourceservice.ActionYield, resourceservice.LendAction)
	if r.providers != nil {
		// residents@1 frees what OA's model host holds.
		o.RouterResidents = newRuntimeResidents(r.resources.book, r.providers, r.content.rights)
		o.RightsActions = append(o.RightsActions, routerservice.ActionResidentLoad, routerservice.ActionResidentUnload)
		o.Providers = r.providers
		o.Registry, o.RegistryEndpoint = r.registry, r.registryEndpoint
		o.RightsActions = append(o.RightsActions, ActionInventoryProvide, ActionProviderManage, inventoryReadAction, storageservice.OperatorReadAction, ActionLend)
		if r.lending != nil {
			o.Lending, o.LendingEndpoint = r.lending, r.lendingEndpoint
		}
		// What the machine holds, composed from every accepted declared source
		// and read by applications under one rule of its own.
		o.StorageInventoryPolicy = host.ContentPolicyFromRights(r.content.rights.decider(), inventoryReadAction)
		// The person's operator programs read every record, and no bytes.
		o.StorageOperatorPolicy = host.ContentPolicyFromRights(r.content.rights.decider(), storageservice.OperatorReadAction)
		// The served inventory also lists the download archive.
		// A read waits for a source that is starting; recipes read what is ready.
		archive := newArchiveInventory()
		o.StorageInventorySources = withArchiveSource(r.providers.servedInventorySources, archive)
		o.ModelRecipes = recipeCatalogue(withArchiveSource(r.providers.inventorySources, archive))
	}
	o.ModelCatalogue = chatCatalogueRead(r.providers)
}

// runtimeRouterEndpoint follows the runtime's endpoint selection for router@1.
func runtimeRouterEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("router-v1", "router", "router")
}

// close releases a composed service the runtime never took over.
func (r *runtimeInference) close() {
	if r != nil {
		//unchecked: close has no return value to report a close failure through
		r.Close()
	}
}

// serveInputRetention removes request input whose lifetime rule has ended
// until ctx ends; the returned function waits for the sweep to stop.
func (r *runtimeInference) serveInputRetention(ctx context.Context, configInvalidated func() <-chan struct{}) func() {
	if r == nil {
		return func() {}
	}
	if r.content != nil && r.content.text != nil {
		go r.content.text.serveSweep(ctx)
	}
	return r.content.serveInputRetention(ctx, configInvalidated)
}

// serveContentScrub rehashes the content store on the collector's daily
// cadence until ctx ends; the returned function waits for a pass.
func (r *runtimeInference) serveContentScrub(ctx context.Context) func() {
	if r == nil {
		return func() {}
	}
	return r.content.serveContentScrub(ctx)
}

// LiveAvailable publishes the live profile on the shared inference endpoint.
func (r *runtimeInference) LiveAvailable() bool { return true }

// composeGatewayWindows composes the inference gateway window and the
// standard-port window over composed; start opens either from its flag or
// setting.
func composeGatewayWindows(ctx context.Context, composed *runtimeInference, operator *inferenceOperator, dir string, record func(inference.Record), report func(error)) {
	composed.gateway = &gatewayControl{path: filepath.Join(dir, inferenceGatewayFile), report: report,
		open: func(address string) (*gateway.Window, error) {
			return openGateway(address, composed, record, report, false)
		}}
	operator.gateway = composed.gateway
	// The standard port: the standard-port window
	// answers the /api routes alone, and while OA holds the port the router
	// reads its built-in host at that address as this runtime's own window.
	composed.standardPort = &standardPortControl{path: filepath.Join(dir, inferenceStandardPortFile), report: report,
		open: func(address string) (*gateway.Window, error) {
			return openGateway(address, composed, record, report, true)
		},
		changed: func() {
			if err := operator.refreshHosts(ctx); err != nil {
				report(err)
			}
		}}
	operator.standardPort = composed.standardPort
	operator.router.SetSelf(composed.standardPort.self)
	operator.providers.setOwnWindows(composed.standardPort.self)
}

// requestPower is the machine's power source as the platform reports it
// when a request ends; empty where the platform reports none.
func requestPower() speeds.Power {
	power, err := resourceplatform.ReadPower()
	switch {
	case err != nil:
		return ""
	case power.OnBattery:
		return speeds.PowerBattery
	}
	return speeds.PowerMains
}
