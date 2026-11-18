package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	config "github.com/openabstractions/abstraction-config/go"
	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-provider-kit/go/configwatch"
)

// appSettingKeySpelling matches the setting half of an app's own key,
// <application>.<setting> (ruling 2026-11-27 panel-declarations, ruling 1).
var appSettingKeySpelling = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// appSettingKeySpelled reports a key spelled as an app's own setting outside
// the constant catalogue. It reads no registration, so a caller holding the
// directory lock may ask it.
func appSettingKeySpelled(key string, catalogue func(string) bool) bool {
	application, setting, dotted := strings.Cut(key, ".")
	return dotted && len(key) <= 64 && manifest.ValidName(application) && appSettingKeySpelling.MatchString(setting) && !catalogue(key)
}

// configureRuntimeTypedConfig uses the existing registration and logging
// owners. It creates no designation table and enables no agent start profile.
func configureRuntimeTypedConfig(options *host.Options, applications *applicationsHost, rights *runtimeRights, logOutput string) {
	knownKey := func(key string) bool {
		for _, d := range wire.ConfigKeyDescriptors() {
			if d.Key == key {
				return true
			}
		}
		return false
	}
	// operatorKey is a key the operator's independent read covers: a
	// catalogue key, or a key spelled as an app's own setting.
	operatorKey := func(key string) bool { return knownKey(key) || appSettingKeySpelled(key, knownKey) }
	// declared reports a key a kept, enabled registration declares as its own
	// setting.
	declared := func(context.Context, string) bool { return false }
	var providerProof configservice.KeyReadPolicy
	var providerProofKeys configservice.KeyReadSetPolicy
	if applications != nil && applications.directory != nil {
		directory := applications.directory
		// A provider facet designates catalogue keys alone.
		directory.programConfigKeyKnown = knownKey
		providerProof = directory.providerConfigReadProof
		providerProofKeys = directory.providerConfigReadProofKeys
		// Config serves an app's own declared settings by name.
		options.ConfigTyped.KeyLookup = directory.appSettingDescriptor
		declared = func(ctx context.Context, key string) bool {
			_, ok := directory.appSettingDescriptor(ctx, key)
			return ok
		}
	}
	// The operators' exact key.read rule for an app's own key is an
	// installation rule, written the first time an operator's read names the
	// key that a kept registration declares. The installation marker keeps a
	// rule the person revoked from being written again. Rights decides every
	// read after it.
	var installed, failed sync.Map
	installOperatorRead := func(ctx context.Context, keys []string) {
		if rights == nil || rights.policy == nil {
			return
		}
		var rules []installationRule
		for _, key := range keys {
			if _, done := installed.Load(key); !done && appSettingKeySpelled(key, knownKey) && declared(ctx, key) {
				rules = append(rules, installationRule{host.ConfigKeyReadAction, key})
			}
		}
		if len(rules) == 0 {
			return
		}
		if err := rights.installFor(ctx, rights.operators, rules); err != nil {
			if _, logged := failed.LoadOrStore(rules[0].Resource, true); !logged {
				runtimeWarning(fmt.Sprintf("config: the operators' read rule for %s was not written: %v", rules[0].Resource, err))
			}
			return
		}
		for _, rule := range rules {
			installed.Store(rule.Resource, true)
		}
	}
	// Operators receive independent exact key-read rules from the existing
	// installation owner. A write grant is never used as a read grant. An
	// operator is admitted before the registry is read: either proof admits.
	operator := func(ctx context.Context, peer *identity.Peer) bool {
		return rights != nil && rights.authorizeOperator(ctx, peer) == nil
	}
	undesignated := fmt.Errorf("%w: native key-read designation required", configservice.ErrKeyNotDesignated)
	proof := func(ctx context.Context, peer *identity.Peer, key string) error {
		if operator(ctx, peer) {
			installOperatorRead(ctx, []string{key})
			return nil
		}
		if providerProof != nil {
			return providerProof(ctx, peer, key)
		}
		return undesignated
	}
	proofKeys := func(ctx context.Context, peer *identity.Peer, keys []string) map[string]error {
		out := make(map[string]error, len(keys))
		if operator(ctx, peer) {
			installOperatorRead(ctx, keys)
			for _, key := range keys {
				out[key] = nil
			}
			return out
		}
		if providerProofKeys != nil {
			return providerProofKeys(ctx, peer, keys)
		}
		for _, key := range keys {
			out[key] = undesignated
		}
		return out
	}
	options.ConfigTyped.ReadPolicy = host.ConfigKeyReadPolicyFromRights(rights.decider(), proof)
	options.ConfigTyped.ReadPolicyKeys = host.ConfigKeyReadSetPolicyFromRights(rights.decider(), proofKeys)
	if rights != nil {
		// This is an independent current-owner claim, not a cached permit.
		// Provider retirement must not withdraw a settings client's defaults.
		// It covers app keys by their spelling: it runs while the directory
		// lock is held, so it reads no registration.
		rights.configReadDefault = func(program, key string) bool { return rights.isOperator(program) && operatorKey(key) }
	}
	path, pathErr := runtimeLogPath(logOutput)
	options.ConfigTyped.DynamicDefault = func(key string) (*wire.Value, error) {
		if key != "logs_max_use" {
			return nil, errors.New("config: dynamic default owner unavailable")
		}
		if pathErr != nil {
			return nil, pathErr
		}
		retention, err := logstore.DefaultLogsRetention(path)
		if err != nil {
			return nil, err
		}
		return &wire.Value{Kind: wire.ValueKindBytes, Bytes: retention.MaxUse}, nil
	}
}

func runtimeConfigClient(options runtimeFlags) (*configwatch.Settings, error) {
	transport, err := runtimeConfigTransport(options)
	if err != nil {
		return nil, err
	}
	return configwatch.New(transport), nil
}

func runtimeConfigTransport(options runtimeFlags) (listen.FrameClient, error) {
	endpoint := options.configEndpoint
	if endpoint == "" {
		var err error
		endpoint, err = options.companionEndpoint("config-v1", "", "config")
		if err != nil {
			return listen.FrameClient{}, err
		}
	}
	return runtimeSelfTransport(endpoint)
}

// runtimeSelfTransport reaches one of this runtime's own services at
// endpoint, expecting this process, running this program under this account,
// as the server. The program is named as the system reports it, with every
// link resolved, and the process pins this instance, so the runtime still
// reaches itself after a package update replaced its file. An XPC endpoint
// answers only a client that names its server.
func runtimeSelfTransport(endpoint string) (listen.FrameClient, error) {
	who, _, err := principal()
	if err != nil {
		return listen.FrameClient{}, err
	}
	program, err := os.Executable()
	if err != nil {
		return listen.FrameClient{}, err
	}
	program = filepath.Clean(program)
	if runtime.GOOS != "windows" {
		if resolved, err := filepath.EvalSymlinks(program); err == nil {
			program = resolved
		} else {
			slog.Warn("runtime: own program links could not be resolved; expecting it as written", "program", program, "error", err)
		}
	}
	self, err := identity.SelfProcess()
	if err != nil {
		return listen.FrameClient{}, err
	}
	expected := listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(program), Process: &self}
	return listen.FrameClient{Endpoint: endpoint, Server: &expected}, nil
}

func runtimeMessageStartSettings(ctx context.Context, options runtimeFlags) (messageStartSettings, error) {
	reader, err := runtimeConfigClient(options)
	if err != nil {
		return messageStartSettings{}, err
	}
	names := []string{"messages_start_questions", "messages_start_notes", "messages_start_per_hour", "messages_start_open_app"}
	result, err := reader.ReadTypedContext(ctx, names)
	if err != nil {
		return messageStartSettings{}, err
	}
	if result.Outcome != wire.ReadOutcomeRead || len(result.Refused) != 0 || len(result.Entries) != len(names) {
		return messageStartSettings{}, fmt.Errorf("messages: start settings unavailable: %s", result.Outcome)
	}
	values := map[string]*wire.Value{}
	for _, entry := range result.Entries {
		values[entry.Key] = entry.Value
	}
	settings := defaultMessageStartSettings()
	for key, target := range map[string]*bool{"messages_start_questions": &settings.Questions, "messages_start_notes": &settings.Notes, "messages_start_open_app": &settings.OpenApp} {
		value := values[key]
		if value == nil || value.Kind != wire.ValueKindBoolean {
			return messageStartSettings{}, fmt.Errorf("messages: invalid start setting: %s", key)
		}
		*target = value.Boolean
	}
	if settings.PerHour, err = messageStartRateValue(values["messages_start_per_hour"]); err != nil {
		return messageStartSettings{}, err
	}
	return settings, nil
}

// messageStartRateValue reads the stored hourly start setting.
func messageStartRateValue(rate *wire.Value) (int, error) {
	if rate == nil || rate.Kind != wire.ValueKindChoice {
		return 0, errors.New("messages: invalid start rate")
	}
	if rate.Choice == messageStartNoLimitChoice {
		return messageStartNoLimit, nil
	}
	perHour, err := strconv.Atoi(rate.Choice)
	if err != nil || !validMessageStartRate(perHour) {
		return 0, errors.New("messages: invalid start rate")
	}
	return perHour, nil
}

func configureRuntimeMessageStartSettings(applications *applicationsHost, options runtimeFlags) {
	if applications != nil {
		applications.messageStartSettings = func(ctx context.Context, _ string) (messageStartSettings, error) {
			return runtimeMessageStartSettings(ctx, options)
		}
		_, path := isolatedConfigStore(options.stateDir)
		applications.messageStartConfig = func(ctx context.Context) (messageStartConfigSubscription, error) {
			if err := ctx.Err(); err != nil {
				return messageStartConfigSubscription{}, err
			}
			watchSettings := config.WatchInvalidations
			if path != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					return messageStartConfigSubscription{}, err
				}
				watchSettings = func() (*config.InvalidationSubscription, error) { return config.WatchFile(path) }
			}
			subscription, err := watchSettings()
			if err != nil {
				return messageStartConfigSubscription{}, err
			}
			return messageStartConfigSubscription{
				changes: subscription.Changes(),
				cause:   subscription.Err,
				stop:    func() { _ = subscription.Close() },
			}, nil
		}
	}
}
