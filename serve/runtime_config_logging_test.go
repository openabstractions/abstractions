package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

type unavailableLogConfigStore struct {
	casapi.Store
	unavailable atomic.Bool
	failedReads atomic.Uint64
	failed      chan struct{}
}

func (s *unavailableLogConfigStore) Read(path string) (casapi.Value, error) {
	if s.unavailable.Load() {
		s.failedReads.Add(1)
		select {
		case s.failed <- struct{}{}:
		default:
		}
		return casapi.Value{}, errors.New("inert config read outage")
	}
	return s.Store.Read(path)
}

// watchLogSettingsApplied returns a channel that receives after each policy
// the follower applies to its sink.
func watchLogSettingsApplied(t *testing.T) <-chan struct{} {
	applied := make(chan struct{}, 1)
	previous := runtimeLogSettingsApplied
	runtimeLogSettingsApplied = func() {
		select {
		case applied <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { runtimeLogSettingsApplied = previous })
	return applied
}

func TestConfigNativeLoggingContinuesAfterStableUnavailable(t *testing.T) {
	options := runtimeFlags{stateDir: t.TempDir(), configEndpoint: listen.Endpoint(fmt.Sprintf("log-config-outage-%d-%d", os.Getpid(), runtimeConfigFixtureSerial.Add(1)))}
	path := filepath.Join(t.TempDir(), "config.json")
	write := func(size int) {
		t.Helper()
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"logs_max_use":%d}`, size)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(64)
	store := &unavailableLogConfigStore{Store: casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, failed: make(chan struct{}, 1)}
	host, err := configservice.ListenWithStore(options.configEndpoint, store, path)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		t.Skip("Darwin Unix refused Program proof; this native Config fixture needs a Program-capable endpoint")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := host.OmitMachineRung(); err != nil {
		host.Close()
		t.Fatal(err)
	}
	var forbidSize atomic.Bool
	if err := host.EnableTypedConfig(configservice.TypedOptions{ReadPolicy: func(_ context.Context, _ *identity.Peer, key string) error {
		if key == "logs_max_retention" || key == "logs_max_use" && !forbidSize.Load() {
			return nil
		}
		return errors.New("outside logging grant")
	}}); err != nil {
		host.Close()
		t.Fatal(err)
	}
	if err := host.EnableObservation(configservice.FileObservation(path)); err != nil {
		host.Close()
		t.Fatal(err)
	}
	if !host.PrepareObservation() {
		host.Close()
		t.Fatal("could not arm native Config observation")
	}
	served := make(chan error, 1)
	go func() { served <- host.Serve(context.Background()) }()
	t.Cleanup(func() {
		host.Close()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	sink, err := logstore.OpenResolvedRetainedFileSink(filepath.Join(t.TempDir(), "records"), logstore.ResolvedLogsRetention{})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errorsSeen := make(chan error, 8)
	rights := make(chan func(), 1)
	onRightsChange := func(changed func()) func() {
		rights <- changed
		return func() {}
	}
	applied := watchLogSettingsApplied(t)
	join := followRuntimeLogSettings(ctx, options, sink, host.Invalidated, onRightsChange, func(err error) { errorsSeen <- err })
	defer func() { cancel(); join() }()
	waitPolicy := func(size int64) {
		t.Helper()
		for {
			usage, err := sink.Usage()
			if err != nil {
				t.Fatal(err)
			}
			if usage.Usage != nil && usage.Usage.MaxUse != nil && *usage.Usage.MaxUse == size {
				return
			}
			select {
			case <-applied:
			case <-testWait(t):
				t.Fatal("logging detached after config outage", usage)
			}
		}
	}
	waitPolicy(64)
	store.unavailable.Store(true)
	write(512)
	select {
	case <-errorsSeen:
	case <-testWait(t):
		t.Fatal("initial outage not observed")
	}
	// Retry is confined to the actual transient outage. The fixture repairs
	// it after the second failed read, with no second file notification.
	for store.failedReads.Load() < 2 {
		select {
		case <-store.failed:
		case <-testWait(t):
			t.Fatal("the real transient Config read did not retry")
		}
	}
	store.unavailable.Store(false)
	waitPolicy(512)

	// A refused typed read cannot replace the retained limit. A rights
	// notification asks again with no further edit to the Config file.
	var notifyRights func()
	select {
	case notifyRights = <-rights:
	case <-testWait(t):
		t.Fatal("notification callback was not installed")
	}
	forbidSize.Store(true)
	write(2048)
	select {
	case err := <-errorsSeen:
		if err.Error() != "logging config: logging: config keys not admitted" {
			t.Fatal("expected current authentication followed by an exact key refusal", err)
		}
	case <-testWait(t):
		t.Fatal("typed read ignored the refused key")
	}
	usage, err := sink.Usage()
	if err != nil || usage.Usage == nil || usage.Usage.MaxUse == nil || *usage.Usage.MaxUse != 512 {
		t.Fatal("refusal changed the last applied settings", usage, err)
	}
	forbidSize.Store(false)
	notifyRights()
	waitPolicy(2048)
}

func TestConfigNativeRetentionDurationChecksBeforeConversion(t *testing.T) {
	max := int64(math.MaxInt64) / int64(time.Millisecond)
	for _, milliseconds := range []int64{0, 1, max} {
		value, err := configDuration(&wire.Value{Kind: wire.ValueKindDuration, DurationMs: milliseconds})
		if err != nil || value.Milliseconds() != milliseconds {
			t.Fatal(milliseconds, value, err)
		}
	}
	for _, value := range []*wire.Value{nil, {Kind: wire.ValueKindUnlimited}, {Kind: wire.ValueKindDuration, DurationMs: -1}, {Kind: wire.ValueKindDuration, DurationMs: max + 1}} {
		if _, err := configDuration(value); err == nil {
			t.Fatal("unrepresentable duration accepted", value)
		}
	}
	zero, err := runtimeLogsRetention([]wire.Entry{{Key: "logs_max_use", Value: &wire.Value{Kind: wire.ValueKindBytes}}, {Key: "logs_max_retention", Value: &wire.Value{Kind: wire.ValueKindDuration}}})
	if err != nil || zero.MaxUse == nil || *zero.MaxUse != 0 || zero.MaxRetention == nil || *zero.MaxRetention != 0 {
		t.Fatal(zero, err)
	}
	unlimited, err := runtimeLogsRetention([]wire.Entry{{Key: "logs_max_use", Value: &wire.Value{Kind: wire.ValueKindUnlimited}}, {Key: "logs_max_retention", Value: &wire.Value{Kind: wire.ValueKindUnlimited}}})
	if err != nil || unlimited.MaxUse != nil || unlimited.MaxRetention != nil {
		t.Fatal(unlimited, err)
	}
}

func TestConfigNativeLoggingFollowsZeroUnlimitedAndCorruptRepair(t *testing.T) {
	options := runtimeFlags{stateDir: t.TempDir()}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"logs_max_use":1048576}`), 0600); err != nil {
		t.Fatal(err)
	}
	host := serveRuntimeConfigFixture(t, &options, path)
	if !host.PrepareObservation() {
		t.Fatal("could not arm native Config observation")
	}
	sink, err := logstore.OpenResolvedRetainedFileSink(filepath.Join(t.TempDir(), "records"), logstore.ResolvedLogsRetention{})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errorsSeen := make(chan error, 8)
	applied := watchLogSettingsApplied(t)
	join := followRuntimeLogSettings(ctx, options, sink, host.Invalidated, nil, func(err error) { errorsSeen <- err })
	defer func() { cancel(); join() }()
	wait := func(unlimited bool, max int64) {
		t.Helper()
		for {
			usage, err := sink.Usage()
			if err != nil {
				t.Fatal(err)
			}
			if usage.Usage != nil && ((unlimited && usage.Usage.MaxUse == nil) || (!unlimited && usage.Usage.MaxUse != nil && *usage.Usage.MaxUse == max)) {
				return
			}
			select {
			case <-applied:
				continue
			case <-testWait(t):
			}
			if usage.Usage != nil && usage.Usage.MaxUse != nil {
				t.Log("current size limit", *usage.Usage.MaxUse)
			}
			for len(errorsSeen) != 0 {
				t.Log("config follower error", <-errorsSeen)
			}
			t.Fatal("policy did not follow native Config", usage)
		}
	}
	wait(false, 1048576)
	if err := os.WriteFile(path, []byte("!"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-errorsSeen:
	case <-testWait(t):
		t.Fatal("corruption not reported")
	}
	if err := os.WriteFile(path, []byte(`{"logs_max_use":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	wait(false, 0)
	record := logstore.Record{Schema: 1, Time: logstore.Timestamp{Time: time.Now().UTC()}, Msg: "bounded"}
	if err := sink.Write(record); err != nil {
		t.Fatal("zero retention refused a write", err)
	}
	usage, err := sink.Usage()
	if err != nil || usage.Usage == nil || usage.Usage.RetainedBytes != 0 {
		t.Fatal("zero retention kept a write", usage, err)
	}
	if err := os.WriteFile(path, []byte(`{"logs_max_use":1,"logs_max_retention":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	wait(false, 1)
	if err := sink.Write(record); err != nil {
		t.Fatal("zero age with positive size refused a write", err)
	}
	usage, err = sink.Usage()
	if err != nil || usage.Usage == nil || usage.Usage.MaxRetentionMs == nil || *usage.Usage.MaxRetentionMs != 0 || usage.Usage.RetainedBytes != 0 {
		t.Fatal("mixed limits did not retain nothing", usage, err)
	}
	if err := os.WriteFile(path, []byte(`{"logs_max_use":{"kind":"unlimited"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	wait(true, 0)
	if err := sink.Write(record); err != nil {
		t.Fatal(err)
	}
}
