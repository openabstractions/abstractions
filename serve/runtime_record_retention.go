package main

import (
	"context"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"path/filepath"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
)

// messageRetainer runs one message-store retention pass with the grace it is
// given.
type messageRetainer interface {
	collectRetained(ctx context.Context, now time.Time, grace time.Duration) ([]recordRemoval, error)
}

// jobRecordFolders are the job store folders whose records CAS writes. A
// pass sweeps the staged replacements killed writers left there; job records
// themselves keep their history (abstraction-job JOB-A5).
var jobRecordFolders = []string{"jobs", filepath.Join("acceptance", "requests"), filepath.Join("acceptance", "sets"), filepath.Join("acceptance", "groups")}

// Record retention runs one pass this long after start, then once a day.
var (
	runtimeRecordFirstPass = 15 * time.Minute
	runtimeRecordInterval  = 24 * time.Hour
	runtimeRecordClock     = time.Now
)

// serveRuntimeRecordRetention schedules message, lock-file and staged-file
// retention for the runtime's lifetime. Each pass reads tmp_max_retention
// again, and a pass whose policy cannot be read removes nothing. The
// returned function waits for a running pass after ctx ends.
func serveRuntimeRecordRetention(ctx context.Context, options runtimeFlags, applications *applicationsHost, sink logstore.Sink, report func(error)) func() {
	read := func(ctx context.Context, keys []string) (wire.ReadResult, error) {
		reader, err := runtimeConfigClient(options)
		if err != nil {
			return wire.ReadResult{}, err
		}
		return reader.ReadTypedContext(ctx, keys)
	}
	var messages messageRetainer
	if applications != nil && applications.messages != nil {
		messages = applications.messages
	}
	return scheduleRuntimeRecordRetention(ctx, runtimeRecordFirstPass, runtimeRecordInterval, runtimeRecordClock, messages, options.jobRoot, sink, read, report)
}

func scheduleRuntimeRecordRetention(ctx context.Context, first, interval time.Duration, clock func() time.Time, messages messageRetainer, jobRoot string, sink logstore.Sink, read func(context.Context, []string) (wire.ReadResult, error), report func(error)) func() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTimer(first)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			// A pass ends before the next one is due.
			pass, cancel := context.WithTimeout(ctx, interval)
			err := collectRuntimeRecordsWith(pass, clock(), messages, jobRoot, sink, read)
			cancel()
			if err != nil && ctx.Err() == nil && report != nil {
				report(errors.Join(errors.New("runtime: record retention"), err))
			}
			timer.Reset(interval)
		}
	}()
	return wg.Wait
}

// collectRuntimeRecordsWith runs one record retention pass with policy read
// for it. Every removal writes one log record naming its class, key and the
// configuration level that set the grace (STO-T6).
func collectRuntimeRecordsWith(ctx context.Context, now time.Time, messages messageRetainer, jobRoot string, sink logstore.Sink, read func(context.Context, []string) (wire.ReadResult, error)) error {
	if sink == nil {
		return errors.New("runtime: record removal logging unavailable")
	}
	grace, level, err := readTmpMaxRetention(ctx, read)
	if err != nil {
		return err
	}
	var removed []recordRemoval
	var problems []error
	if messages != nil {
		found, err := messages.collectRetained(ctx, now, grace)
		removed = append(removed, found...)
		if err != nil {
			problems = append(problems, err)
		}
	}
	if jobRoot != "" {
		for _, name := range jobRecordFolders {
			folder, err := recordFolder(ctx, filepath.Join(jobRoot, name))
			if err != nil {
				problems = append(problems, fmt.Errorf("job retention: %s: %w", name, err))
				continue
			}
			if folder == "" {
				continue
			}
			swept, err := sweepStagedRecords(ctx, folder, now, grace, false)
			for _, target := range sortedKeys(swept) {
				removed = append(removed, recordRemoval{Kind: "job_staged", Key: target, Name: filepath.Join(name, target)})
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("job retention: %s: %w", name, err))
			}
		}
	}
	for _, removal := range removed {
		if err := sink.Write(logstore.Record{Time: logstore.At(now), Level: logstore.LevelInfo, Msg: "abstraction.storage/retention.removed", Attrs: map[string]string{
			"class": "tmp", "key": removal.Key, "name": removal.Name, "level": level, "kind": removal.Kind,
			"reason": recordRemovalReason(removal.Kind), "age": grace.String(),
		}}); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

func recordRemovalReason(kind string) string {
	switch kind {
	case "message":
		return "expired message settled and past retention"
	case "message_expiry_page":
		return "expiry page no longer reached and settled"
	case "lock":
		return "lock file of a removed record"
	default:
		return "staged replacement of a killed writer"
	}
}
