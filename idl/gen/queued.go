package main

import (
	"fmt"
	"sort"
)

// The queued client (rulings 2026-11-23 lend-nas-logging C1, logging adoption
// L2b). A oneway method of one record annotated client = "queued" gets, in
// each language with an emitter, a writer that never blocks its caller: a
// bounded queue that drops the newest record when full and counts it, one
// delivery loop that keeps a failed record at the head, rebinds and retries
// with jittered doubling backoff, and on recovery delivers one gap record
// naming the records dropped since the last delivery (LOG-S12, LOG-S13). A
// record that can never be delivered, because it does not encode or the
// transport refused it before sending for exceeding a frame, is counted failed
// and leaves the queue instead (ruling 2026-11-24 generated-only 4(b)). Every
// writer cuts a record's message at max_message_bytes on a character boundary
// and marks it truncated (LOG-R8, ruling 4(c)). The
// queue's bounds, backoff, write timeout, jitter and gap message, and the
// levels its bridge to the language's own logger maps through, are the
// definition's constants (queuedConstantNames). No emitter writes these
// numbers itself.
//
// --queued-only emits, for each requested language, that language's queued
// client files and nothing else, for an output root that holds the client
// beside a facade binding. Each language registers its emitter from
// queued_<language>.go.

type queuedEmitter struct {
	// files are the emitted files, each at its place under the output root.
	files []queuedFile
}

// queuedFile is one emitted file of a queued client.
type queuedFile struct {
	path string
	emit func(*Definition, queuedClient) (string, error)
}

var queuedEmitters = map[string]queuedEmitter{}

// queuedClient is the annotated method and the definition's names an emitter
// writes against.
type queuedClient struct {
	// Service declares Method; Method is the oneway method of one record.
	Service Service
	Method  Method
	// Record is the method's one argument's struct.
	Record *Struct
	// Constants are the queued client's integer constants by name.
	Constants map[string]int64
	// GapMessage is writer_gap_message's text.
	GapMessage string
}

// queuedConstantNames are the integer constants every queued client takes its
// bounds, backoff, timeout, jitter and level mapping from. Generation fails
// when one is absent.
var queuedConstantNames = []string{
	"default_async_capacity", "default_initial_backoff_ms", "default_max_backoff_ms",
	"default_write_timeout_ms", "writer_backoff_jitter_percent",
	"level_debug", "level_info", "level_warn", "level_error",
	// Ruling 2026-11-24 generated-only 4(a): the close timeout, the message
	// cut, the native fallback's recheck and the history bounds.
	"default_close_timeout_ms", "max_message_bytes", "native_recheck_interval_ms",
	"history_max_records", "history_max_bytes", "history_max_wait_ms",
}

// queuedTruncated is the attribute a writer sets on a record whose message it
// cut at max_message_bytes, the key the service sets on a record it cuts
// (LOG-R8, LOG-S19, LOG-K6; rulings 2026-11-24 generated-only 4(c) and
// generated-only-2 6(b)).
const queuedTruncated = "logging.truncated"

// queuedGapMessage is the string constant that is the gap record's message.
const queuedGapMessage = "writer_gap_message"

// queuedRecordFields are the record fields the gap record and the bridges
// fill: its level, message, time, provenance chain and attributes (LOG-R1).
var queuedRecordFields = []string{"schema", "time", "level", "msg", "identity", "attrs"}

// queuedLanguages are the requested languages that have a queued emitter, or
// every such language when the run names none.
func queuedLanguages(want []string) []string {
	var langs []string
	for lang := range queuedEmitters {
		if len(want) == 0 || contains(want, lang) {
			langs = append(langs, lang)
		}
	}
	sort.Strings(langs)
	return langs
}

// queuedOf finds the one client = "queued" method and the names its writer
// needs.
func queuedOf(def *Definition) (queuedClient, error) {
	var q queuedClient
	found := 0
	for _, svc := range def.Services {
		for _, m := range svc.Methods {
			if m.Client == "queued" {
				q.Service, q.Method = svc, m
				found++
			}
		}
	}
	if found != 1 {
		return q, fmt.Errorf("a queued client needs exactly one method annotated client = \"queued\"; found %d", found)
	}
	if !q.Method.Oneway || len(q.Method.Args) != 1 {
		return q, fmt.Errorf("%s.%s: client = \"queued\" needs a oneway method of one record", q.Service.Name, q.Method.Name)
	}
	q.Record = def.Struct(q.Method.Args[0].Type)
	if q.Record == nil {
		return q, fmt.Errorf("%s.%s: client = \"queued\" needs a struct argument; %s is not one", q.Service.Name, q.Method.Name, q.Method.Args[0].Type)
	}
	have := map[string]bool{}
	for _, f := range q.Record.Fields {
		have[f.Name] = true
	}
	for _, name := range queuedRecordFields {
		if !have[name] {
			return q, fmt.Errorf("%s.%s: the queued client's record %s needs a field %s", q.Service.Name, q.Method.Name, q.Record.Name, name)
		}
	}
	q.Constants = map[string]int64{}
	gap := false
	for _, c := range def.Consts {
		if len(c.Ints) == 1 && len(c.Strings) == 0 && contains(queuedConstantNames, c.Name) {
			q.Constants[c.Name] = c.Ints[0]
		}
		if c.Name == queuedGapMessage && len(c.Strings) == 1 && len(c.Ints) == 0 {
			q.GapMessage, gap = c.Strings[0], true
		}
	}
	for _, name := range queuedConstantNames {
		if _, ok := q.Constants[name]; !ok {
			return q, fmt.Errorf("a queued client needs the integer constant %s in the definition", name)
		}
	}
	if !gap {
		return q, fmt.Errorf("a queued client needs the string constant %s in the definition", queuedGapMessage)
	}
	return q, nil
}

// levelStep is the distance between neighbouring landmarks of the level
// table. The bridges map a language's levels onto the scale linearly between
// landmarks and name a level below DEBUG by its distance (LOG-R3, LOG-R4), so
// the landmarks rise in equal steps.
func (q queuedClient) levelStep() (int64, error) {
	step := q.Constants["level_info"] - q.Constants["level_debug"]
	if step <= 0 || q.Constants["level_warn"]-q.Constants["level_info"] != step || q.Constants["level_error"]-q.Constants["level_warn"] != step {
		return 0, fmt.Errorf("the queued client's bridges need level_debug, level_info, level_warn and level_error rising in equal steps")
	}
	return step, nil
}

func validateQueued(def *Definition, want []string) error {
	if _, err := queuedOf(def); err != nil {
		return err
	}
	for _, lang := range want {
		if _, ok := queuedEmitters[lang]; !ok {
			return fmt.Errorf("--queued-only: the %s backend has no queued client emitter", lang)
		}
	}
	if len(queuedLanguages(want)) == 0 {
		return fmt.Errorf("--queued-only: no requested language has a queued client emitter")
	}
	return nil
}
