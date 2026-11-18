package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// runtimeRecordsShown is how many of a failed test's last runtime records
// the test log shows.
const runtimeRecordsShown = 300

// showRuntimeRecordsOnFailure keeps the fixture runtime's info records on disk
// and, when the test has failed, prints the last runtimeRecordsShown records
// at info or above that the runtime at o.out wrote. It reads them after the
// runtime has stopped. The records carry no secrets: the logging service
// redacts them before it writes.
func showRuntimeRecordsOnFailure(t *testing.T, o *runtimeFlags) {
	t.Helper()
	if o.logKeep == "" {
		o.logKeep = "info"
	}
	out := o.out
	if out == "" {
		return
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// A tiered store keeps its records in out's history folder.
		_, plain := os.Stat(out)
		if _, err := os.Stat(out + ".history"); errors.Is(err, fs.ErrNotExist) && errors.Is(plain, fs.ErrNotExist) {
			t.Logf("runtime records: the runtime wrote none to %s", out)
			return
		}
		records, err := stoppedRuntimeRecords(out)
		if err != nil {
			t.Logf("runtime records %s: %v", out, err)
		}
		var kept []string
		for _, r := range records {
			if r.Level < 0 {
				continue
			}
			attrs := make([]string, 0, len(r.Attrs))
			for k, v := range r.Attrs {
				attrs = append(attrs, k+"="+v)
			}
			sort.Strings(attrs)
			kept = append(kept, strings.TrimSpace(r.Time+" "+levelName(r.Level)+" "+r.Msg+" "+strings.Join(attrs, " ")))
			if len(kept) > runtimeRecordsShown {
				kept = kept[1:]
			}
		}
		t.Logf("runtime records %s, last %d at info or above:", out, len(kept))
		for _, line := range kept {
			t.Log(line)
		}
	})
}

// stoppedRuntimeRecords is every record the stopped runtime with log file
// out kept, oldest first. The runtime's tiered store keeps them in out's
// history folder, records.jsonl.history, and answers at most
// logReadRecords records and logReadBytes bytes a page.
func stoppedRuntimeRecords(out string) ([]logwire.Record, error) {
	sink, err := logstore.OpenTieredFileSink(out, logstore.ResolvedLogsRetention{}, logstore.TierPolicy{})
	if err != nil {
		return nil, err
	}
	defer sink.Close()
	var records []logwire.Record
	for cursor := ""; ; {
		page, err := sink.Read(cursor, logReadRecords, logReadBytes)
		if err != nil {
			return records, err
		}
		if page.Outcome != logwire.PageOutcomePage {
			return records, fmt.Errorf("history read: %s", page.Outcome)
		}
		records = append(records, page.Records...)
		if page.AtEnd || page.Next == "" || page.Next == cursor {
			return records, nil
		}
		cursor = page.Next
	}
}

// logReadRecords and logReadBytes are the largest page a history read takes.
const (
	logReadRecords = 256
	logReadBytes   = 64 << 10
)

func levelName(level int64) string {
	switch {
	case level >= 8:
		return "ERROR"
	case level >= 4:
		return "WARN"
	default:
		return "INFO"
	}
}
