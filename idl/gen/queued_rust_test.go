package main

import (
	"strings"
	"testing"
)

// The Rust queued client writes the facade logging crate's root and writer
// from logging.thrift: the sink, reader and observer contracts, the record
// and claim fields, the gap record's level and every default come from the
// definition, and no placeholder is left unfilled.
func TestRustQueuedClientFromProductionLogging(t *testing.T) {
	// A --queued-only run reads the SDK names beside the definition it was
	// given; an earlier test's run may have left a fixture path here.
	defer func(path string) { adoptDefinitionPath = path }(adoptDefinitionPath)
	adoptDefinitionPath = productionFile(t, "abstraction-logging/logging.thrift")
	def := enumCarriers(productionLogging(t))
	q, err := queuedOf(def)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := rsQueuedWriter(def, q)
	if err != nil {
		t.Fatal(err)
	}
	root, err := rsQueuedCrateRoot(def, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ file, text string }{
		{"async_writer.rs", "pub const GAP_MESSAGE: &str = crate::logging::WRITER_GAP_MESSAGE;"},
		{"async_writer.rs", "const BACKOFF_JITTER: f64 = crate::logging::WRITER_BACKOFF_JITTER_PERCENT as f64 / HUNDRED as f64;"},
		{"async_writer.rs", "capacity: crate::logging::DEFAULT_ASYNC_CAPACITY as usize,"},
		{"async_writer.rs", "write_timeout: Some(Duration::from_millis(crate::logging::DEFAULT_WRITE_TIMEOUT_MS as u64)),"},
		{"async_writer.rs", "initial_backoff: Duration::from_millis(crate::logging::DEFAULT_INITIAL_BACKOFF_MS as u64),"},
		{"async_writer.rs", "max_backoff: Duration::from_millis(crate::logging::DEFAULT_MAX_BACKOFF_MS as u64),"},
		{"async_writer.rs", "level: crate::logging::LEVEL_WARN,"},
		{"async_writer.rs", "use crate::logging::{Attestation, Record};"},
		{"async_writer.rs", "pub fn write(&self, mut record: Record) -> bool"},
		{"async_writer.rs", "pub fn instant(at: SystemTime) -> String"},
		{"async_writer.rs", "#[cfg(test)]\nmod tests;\n"},
		{"lib.rs", "pub use abstraction_logging_api as logging;"},
		{"lib.rs", "client: logging::SinkClient<Binding<C>>,"},
		{"lib.rs", "Ok(History(logging::HistoryReaderClient::new(self.resolve_service(LOGGING_READER_CONTRACT, guarantees, scope)?)))"},
		{"lib.rs", "Ok(Observer(logging::HistoryObserverClient::new(self.resolve_service(LOGGING_OBSERVER_CONTRACT, guarantees, scope)?)))"},
		{"lib.rs", `pub const LOGGING_SINK_CONTRACT: &str = "abstraction.logging/sink@1";`},
		{"lib.rs", `"gap" | "unavailable" | "invalid_request" | "record_too_large" | "corrupt"`},
		{"lib.rs", "pub trait LoggingMachine<C: abstraction_facade_service::Connector>"},
		{"lib.rs", "`log-over-abstraction-logging`"},
		{"lib.rs", "pub use adopt::{logger, start_with, Started};"},
	} {
		text := writer
		if c.file == "lib.rs" {
			text = root
		}
		if !strings.Contains(text, c.text) {
			t.Errorf("%s lacks %q", c.file, c.text)
		}
	}
	for name, text := range map[string]string{"async_writer.rs": writer, "lib.rs": root} {
		if left := rsQueuedPlaceholder.FindString(text); left != "" {
			t.Errorf("%s leaves %s unfilled", name, left)
		}
	}
}

// Generation fails when the definition lacks a name the crate root or the
// writer is written against.
func TestRustQueuedClientNeedsItsNames(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*Definition)
		want   string
	}{
		{"observer", func(d *Definition) {
			for i := range d.Services {
				if d.Services[i].Name == "HistoryObserver" {
					d.Services[i].Name = "Elsewhere"
				}
			}
		}, "HistoryObserver"},
		{"claim field", func(d *Definition) {
			st := d.Struct("Attestation")
			for i := range st.Fields {
				if st.Fields[i].Name == "pid" {
					st.Fields[i].Name = "process"
				}
			}
		}, "needs a field pid"},
		{"schema value", func(d *Definition) {
			st := d.Struct("Record")
			for i := range st.Fields {
				if st.Fields[i].Name == "schema" {
					delete(st.Fields[i].Ann, "equals")
				}
			}
		}, "integer equals"},
	} {
		def := enumCarriers(productionLogging(t))
		c.change(def)
		q, err := queuedOf(def)
		if err != nil {
			t.Fatal(err)
		}
		_, werr := rsQueuedWriter(def, q)
		_, rerr := rsQueuedCrateRoot(def, q)
		if (werr == nil || !strings.Contains(werr.Error(), c.want)) && (rerr == nil || !strings.Contains(rerr.Error(), c.want)) {
			t.Errorf("%s: writer %v, crate root %v, want %q", c.name, werr, rerr, c.want)
		}
	}
}

// The Rust log bridge maps log's levels through the definition's level table,
// Trace one step below DEBUG, and refuses a table without equal steps.
func TestRustLogBridgeFromProductionLogging(t *testing.T) {
	def := enumCarriers(productionLogging(t))
	q, err := queuedOf(def)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := rsQueuedLogBridge(def, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		"log::Level::Error => logging::LEVEL_ERROR,",
		"log::Level::Info => logging::LEVEL_INFO,",
		"log::Level::Trace => logging::LEVEL_DEBUG - (logging::LEVEL_INFO - logging::LEVEL_DEBUG),",
		"const FLUSH: Duration = Duration::from_millis(logging::DEFAULT_WRITE_TIMEOUT_MS as u64);",
		"use abstraction_facade_logging::{logger, logging, AsyncWriter, Started};",
		"let started = abstraction_facade_logging::start_with(machine, program)?;",
		`const NOT_INSTALLED: &str = "log bridge not installed";`,
		"log::set_max_level(log::LevelFilter::Info);",
		"abstraction.logging/sink@1",
	} {
		if !strings.Contains(bridge, text) {
			t.Errorf("the bridge lacks %q", text)
		}
	}
	if left := rsQueuedPlaceholder.FindString(bridge); left != "" {
		t.Errorf("the bridge leaves %s unfilled", left)
	}
	q.Constants["level_warn"]++
	if _, err := rsQueuedLogBridge(def, q); err == nil || !strings.Contains(err.Error(), "equal steps") {
		t.Errorf("a level table without equal steps: %v", err)
	}
}
