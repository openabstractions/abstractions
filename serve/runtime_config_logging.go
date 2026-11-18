package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

func configDuration(value *wire.Value) (time.Duration, error) {
	if value == nil || value.Kind != wire.ValueKindDuration || value.DurationMs < 0 || value.DurationMs > math.MaxInt64/int64(time.Millisecond) {
		return 0, errors.New("config: duration is not representable")
	}
	return time.Duration(value.DurationMs) * time.Millisecond, nil
}

func runtimeLogsRetention(entries []wire.Entry) (logstore.ResolvedLogsRetention, error) {
	var policy logstore.ResolvedLogsRetention
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.Key != "logs_max_use" && entry.Key != "logs_max_retention" {
			continue
		}
		if seen[entry.Key] {
			return policy, errors.New("logging: duplicate config entry")
		}
		seen[entry.Key] = true
		value := entry.Value
		if entry.Key == "logs_max_use" {
			if value == nil {
				return policy, errors.New("logging: resolved size required")
			}
			if value.Kind == wire.ValueKindUnlimited {
				continue
			}
			if value.Kind != wire.ValueKindBytes || value.Bytes < 0 {
				return policy, errors.New("logging: invalid configured size")
			}
			bytes := value.Bytes
			policy.MaxUse = &bytes
		} else {
			// This catalogue key has no default age bound.
			if value == nil || value.Kind == wire.ValueKindUnlimited {
				continue
			}
			duration, err := configDuration(value)
			if err != nil {
				return policy, err
			}
			policy.MaxRetention = &duration
		}
	}
	if !seen["logs_max_use"] || !seen["logs_max_retention"] {
		return policy, errors.New("logging: config keys not admitted")
	}
	return policy, nil
}

// runtimeLogConfigWatchFallback is used when the host has no Config
// notification generation. The armed and rearming paths have no fallback.
var runtimeLogConfigWatchFallback = 30 * time.Second

func equalLogSetting[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// followRuntimeLogSettings uses Config's local invalidation signal only to
// decide when to ask. Every value is read from the authenticated typed service.
// runtimeLogSettingsApplied runs after the follower gives the sink a new
// retention policy.
var runtimeLogSettingsApplied = func() {}

func followRuntimeLogSettings(ctx context.Context, options runtimeFlags, sink *logstore.FileSink,
	invalidated func() <-chan struct{}, onRightsChange func(func()) func(), report func(error)) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		reportFailure := func(err error) {
			if ctx.Err() == nil && report != nil {
				report(fmt.Errorf("logging config: %w", err))
			}
		}
		reader, err := runtimeConfigClient(options)
		if err != nil {
			reportFailure(err)
			return
		}
		rights := make(chan struct{}, 1)
		if onRightsChange != nil {
			defer onRightsChange(func() {
				select {
				case rights <- struct{}{}:
				default:
				}
			})()
		}
		var applied logstore.ResolvedLogsRetention
		var havePolicy, watchReported bool
		var retryDelay time.Duration
		var lastFailure string
		for ctx.Err() == nil {
			// Capture the generation before reading so a change during the read
			// cannot pass unnoticed between the service call and the wait.
			changed := invalidated()
			if changed == nil && !watchReported {
				reportFailure(errors.New("native Config notification unavailable; using a timed fallback"))
				watchReported = true
			}
			values, err := reader.ReadTypedContext(ctx, []string{"logs_max_use", "logs_max_retention"})
			retry := err != nil || values.Outcome == wire.ReadOutcomeUnavailable
			if err == nil && values.Outcome != wire.ReadOutcomeRead {
				err = fmt.Errorf("settings %s", values.Outcome)
			}
			if err == nil {
				var policy logstore.ResolvedLogsRetention
				policy, err = runtimeLogsRetention(values.Entries)
				if err == nil && (!havePolicy || !equalLogSetting(applied.MaxUse, policy.MaxUse) ||
					!equalLogSetting(applied.MaxRetention, policy.MaxRetention)) {
					if err = sink.SetResolvedRetention(policy); err == nil {
						applied, havePolicy = policy, true
						runtimeLogSettingsApplied()
					}
				}
			}
			switch {
			case err == nil:
				lastFailure = ""
			case lastFailure != err.Error():
				lastFailure = err.Error()
				reportFailure(err)
			}
			var wait time.Duration
			if retry {
				retryDelay = min(max(2*retryDelay, 100*time.Millisecond), 5*time.Second)
				wait = retryDelay
			} else {
				retryDelay = 0
			}
			if changed == nil && wait == 0 {
				wait = runtimeLogConfigWatchFallback
			}
			var timer *time.Timer
			var retryAt <-chan time.Time
			if wait > 0 {
				timer = time.NewTimer(wait)
				retryAt = timer.C
			}
			select {
			case <-ctx.Done():
			case <-changed:
			case <-rights:
			case <-retryAt:
			}
			if timer != nil {
				timer.Stop()
			}
		}
	}()
	return func() { <-done }
}
