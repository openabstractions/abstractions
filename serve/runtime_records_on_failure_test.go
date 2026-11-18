package main

import (
	"errors"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"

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
		if _, err := os.Stat(out); errors.Is(err, fs.ErrNotExist) {
			t.Logf("runtime records: the runtime wrote none to %s", out)
			return
		}
		sink, err := logstore.OpenTieredFileSink(out, logstore.ResolvedLogsRetention{}, logstore.TierPolicy{})
		if err != nil {
			t.Logf("runtime records %s: %v", out, err)
			return
		}
		defer sink.Close()
		var kept []string
		for cursor := ""; ; {
			page, err := sink.Read(cursor, 1000, 4<<20)
			if err != nil {
				t.Logf("runtime records %s: %v", out, err)
				break
			}
			for _, r := range page.Records {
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
			if page.AtEnd || page.Next == "" || page.Next == cursor {
				break
			}
			cursor = page.Next
		}
		t.Logf("runtime records %s, last %d at info or above:", out, len(kept))
		for _, line := range kept {
			t.Log(line)
		}
	})
}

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
