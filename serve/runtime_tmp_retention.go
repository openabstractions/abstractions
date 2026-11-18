package main

import (
	"context"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"strconv"
	"strings"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

// jobTmpCollector removes the service-allocated files of finished work: a
// complete result LinkResult gave a name, once no other name is left and
// its result retention and the temporary grace have passed, and a failed or
// cancelled operation's partial
// once the grace has passed. It then retires the journal and record of
// finished work whose files are gone. A result with another name, such as a
// staged model file, stays. Message records, lock files and staged files
// have their own pass (runtime_record_retention.go).
type jobTmpCollector interface {
	CollectJobTmp(context.Context, time.Time, time.Duration) ([]acceptanceprovider.TmpRemoval, error)
	OnJobEnded(func())
}

// minimumTmpGrace is the least temporary grace a pass uses. A shorter
// tmp_max_retention setting is raised to it.
const minimumTmpGrace = 24 * time.Hour

// runtimeJobTmpClock is the time a pass decides by.
var runtimeJobTmpClock = time.Now

// tmpPassNames is how many removed names one pass's log line lists.
const tmpPassNames = 32

// serveRuntimeJobTmp runs a collection pass each time work ends and once a
// day, the least temporary grace, for the runtime's lifetime. A start runs
// none: the finished history waits for the first of the two. Each pass reads
// tmp_max_retention again, and a pass whose policy cannot be read removes
// nothing. The returned function waits for a running pass after ctx ends.
func serveRuntimeJobTmp(ctx context.Context, options runtimeFlags, collector jobTmpCollector, sink logstore.Sink, report func(error)) func() {
	read := func(ctx context.Context, keys []string) (wire.ReadResult, error) {
		reader, err := runtimeConfigClient(options)
		if err != nil {
			return wire.ReadResult{}, err
		}
		return reader.ReadTypedContext(ctx, keys)
	}
	return scheduleRuntimeJobTmp(ctx, runtimeJobTmpClock, time.After, collector, sink, read, report)
}

func scheduleRuntimeJobTmp(ctx context.Context, clock func() time.Time, after func(time.Duration) <-chan time.Time, collector jobTmpCollector, sink logstore.Sink, read func(context.Context, []string) (wire.ReadResult, error), report func(error)) func() {
	ended := make(chan struct{}, 1)
	if collector != nil {
		collector.OnJobEnded(func() {
			select {
			case ended <- struct{}{}:
			default:
			}
		})
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if collector != nil {
			defer collector.OnJobEnded(nil)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ended:
			case <-after(minimumTmpGrace):
			}
			err := collectRuntimeJobTmpWith(ctx, clock(), collector, sink, read)
			if err != nil && ctx.Err() == nil && report != nil {
				report(errors.Join(errors.New("runtime: job temporary collection"), err))
			}
		}
	}()
	return wg.Wait
}

// collectRuntimeJobTmpWith runs one pass with policy read for it and writes
// one log line naming what it removed and the bytes it freed.
func collectRuntimeJobTmpWith(ctx context.Context, now time.Time, collector jobTmpCollector, sink logstore.Sink, read func(context.Context, []string) (wire.ReadResult, error)) error {
	if collector == nil || read == nil {
		return errors.New("runtime: temporary collection owner unavailable")
	}
	duration, level, err := readTmpMaxRetention(ctx, read)
	if err != nil {
		return err
	}
	if sink == nil {
		return errors.New("runtime: temporary removal logging unavailable")
	}
	grace := max(duration, minimumTmpGrace)
	// Every pass reads current policy; unavailable policy never uses a cached
	// answer to authorize deletion.
	removed, collectErr := collector.CollectJobTmp(ctx, now, grace)
	var bytes int64
	var results, partials, journals int
	var names []string
	for _, removal := range removed {
		bytes += removal.Bytes
		switch {
		case removal.Journal:
			journals++
			continue
		case strings.HasPrefix(removal.Name, "results/"):
			results++
		default:
			partials++
		}
		if len(names) < tmpPassNames {
			names = append(names, removal.Name)
		}
	}
	attrs := map[string]string{"class": "tmp", "kind": "download", "level": level, "grace": grace.String(),
		"results": strconv.Itoa(results), "partials": strconv.Itoa(partials), "journals": strconv.Itoa(journals),
		"bytes": strconv.FormatInt(bytes, 10), "names": strings.Join(names, " ")}
	if collectErr != nil {
		attrs["problem"] = collectErr.Error()
	}
	logErr := sink.Write(logstore.Record{Time: logstore.At(now), Level: logstore.LevelInfo, Msg: "abstraction.storage/retention.pass", Attrs: attrs})
	return errors.Join(logErr, collectErr)
}

// readTmpMaxRetention reads the person's tmp_max_retention for one pass and
// the configuration level that set it. An unreadable, refused or non-positive
// value is an error: no cached answer authorizes a removal.
func readTmpMaxRetention(ctx context.Context, read func(context.Context, []string) (wire.ReadResult, error)) (time.Duration, string, error) {
	if read == nil {
		return 0, "", errors.New("runtime: temporary retention setting unavailable")
	}
	answer, err := read(ctx, []string{"tmp_max_retention"})
	if err != nil {
		return 0, "", err
	}
	if answer.Outcome != wire.ReadOutcomeRead || answer.Refusal != nil || len(answer.Refused) != 0 || len(answer.Entries) != 1 || answer.Entries[0].Key != "tmp_max_retention" {
		return 0, "", errors.New("runtime: temporary retention setting unavailable")
	}
	entry := answer.Entries[0]
	duration, err := configDuration(entry.Value)
	if err != nil || duration <= 0 {
		return 0, "", errors.New("runtime: positive temporary retention required")
	}
	return duration, entry.Origin.Location.String(), nil
}
