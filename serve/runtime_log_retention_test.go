package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

func TestRuntimeLogSinkUsesRetainedProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "records.jsonl")
	sink, closer, err := runtimeLogSink(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	fileSink, ok := sink.(*logstore.FileSink)
	if !ok {
		t.Fatalf("runtime selected %T", sink)
	}
	// The runtime default must select the retained constructor. Native policy
	// replacement is unavailable on the shared append-only provider. The bound
	// counts the private sink instant every retained row carries (LOG-P9).
	if err := fileSink.SetRetention(logstore.LogsRetention{MaxUse: 150}); err != nil {
		t.Fatal(err)
	}
	record := logstore.Record{Schema: 1, Time: logstore.Timestamp{Time: time.Now().UTC()}, Msg: "small"}
	if err := sink.Write(record); err != nil {
		t.Fatal(err)
	}
	record.Msg = "a record that does not fit within the configured byte limit after encoding"
	if err := sink.Write(record); !errors.Is(err, logstore.ErrRetentionRecord) {
		t.Fatalf("runtime retained sink ignored small bound: %v", err)
	}
}
