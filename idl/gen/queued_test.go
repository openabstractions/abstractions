package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// logging.thrift's Sink.Write is the one client = "queued" method, and the
// queued client finds its record and every constant it maps through.
func TestQueuedClientOfProductionLogging(t *testing.T) {
	q, err := queuedOf(productionLogging(t))
	if err != nil {
		t.Fatal(err)
	}
	if q.Service.Name != "Sink" || q.Method.Name != "Write" || q.Record.Name != "Record" {
		t.Fatalf("queued client %s.%s(%s)", q.Service.Name, q.Method.Name, q.Record.Name)
	}
	if q.GapMessage == "" || len(q.Constants) != len(queuedConstantNames) {
		t.Fatalf("queued constants %v, gap message %q", q.Constants, q.GapMessage)
	}
}

func TestQueuedAnnotationShape(t *testing.T) {
	source, err := os.ReadFile(productionFile(t, "abstraction-logging/logging.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parse(strings.Replace(string(source), `client = "queued"`, `client = "batched"`, 1)); err == nil ||
		!strings.Contains(err.Error(), `client takes "queued"`) {
		t.Errorf("client = \"batched\": %v", err)
	}
	sink := func(def *Definition) *Method {
		for i := range def.Services {
			for j := range def.Services[i].Methods {
				if def.Services[i].Methods[j].Client == "queued" {
					return &def.Services[i].Methods[j]
				}
			}
		}
		t.Fatal("no queued method")
		return nil
	}
	for _, c := range []struct {
		name   string
		change func(*Definition)
		want   string
	}{
		{"two-way", func(d *Definition) { sink(d).Oneway = false }, "oneway method of one record"},
		{"two arguments", func(d *Definition) { m := sink(d); m.Args = append(m.Args, m.Args[0]) }, "oneway method of one record"},
		{"field", func(d *Definition) {
			r := d.Struct(sink(d).Args[0].Type)
			r.Fields = r.Fields[:1]
		}, "needs a field"},
		{"none", func(d *Definition) { sink(d).Client = "" }, "found 0"},
		{"two", func(d *Definition) { d.Services[len(d.Services)-1].Methods[0].Client = "queued" }, "found 2"},
	} {
		def := productionLogging(t)
		c.change(def)
		if _, err := queuedOf(def); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// Generation fails, in every language with a queued client emitter, when one
// of the queued constants is absent from the definition.
func TestQueuedClientNeedsEveryConstant(t *testing.T) {
	path := productionFile(t, "abstraction-logging/logging.thrift")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(append([]string{}, queuedConstantNames...), queuedGapMessage) {
		line := regexp.MustCompile(`(?m)^const (?:i32|i64|string) ` + regexp.QuoteMeta(name) + ` = .*$`)
		if len(line.FindAll(source, -1)) != 1 {
			t.Fatalf("logging.thrift declares %s other than once", name)
		}
		dir := t.TempDir()
		definition := filepath.Join(dir, "logging.thrift")
		if err := os.WriteFile(definition, line.ReplaceAll(source, nil), 0o600); err != nil {
			t.Fatal(err)
		}
		def, err := loadDefinition(definition)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := queuedOf(def); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: %v", name, err)
		}
		for _, lang := range queuedLanguages(nil) {
			err := run([]string{definition, filepath.Join(dir, "out-"+lang), lang, "--queued-only"}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s without %s: %v", lang, name, err)
			}
		}
	}
}

// No queued client emitter writes a queue bound, backoff, timeout, jitter or
// level itself (G1): each comes from the definition's constants.
func TestQueuedEmittersHoldNoDefaultLiteral(t *testing.T) {
	if len(queuedEmitters) == 0 {
		t.Skip("no queued client emitter is registered")
	}
	q, err := queuedOf(productionLogging(t))
	if err != nil {
		t.Fatal(err)
	}
	checkNoConstantLiterals(t, q.Constants, "queued_*.go")
	// The close timeout, the message cut and the native recheck are the
	// definition's in every adoption and bridge emitter too (ruling 2026-11-24
	// generated-only 4(a)): the console bridge's cut among them.
	writer := map[string]int64{}
	for _, name := range []string{"default_close_timeout_ms", "max_message_bytes", "native_recheck_interval_ms"} {
		writer[name] = q.Constants[name]
	}
	checkNoConstantLiterals(t, writer, "adopt_*.go", "crash_hook_*.go")
}

// historyBoundServices are the services whose page and wait bounds the
// history_* constants name (rulings 2026-11-24 generated-only 4(a) and
// generated-only-2 6(a)).
var historyBoundServices = []string{
	"abstraction.logging/reader@1", "abstraction.logging/observer@1",
	"abstraction.logging/reader@2", "abstraction.logging/observer@2",
	"abstraction.logging/source-reader@1", "abstraction.logging/view@1",
}

// historyMemoryMethod is the method whose page bound is
// history_memory_max_bytes; every other stated byte bound is
// history_max_bytes.
const historyMemoryMethod = "abstraction.logging/reader@2 ReadMemory"

// The history bounds the method docs and range annotations of reader@1,
// observer@1, reader@2, observer@2, source-reader@1 and view@1 state equal
// the definition's constants: records history_max_records, waits
// history_max_wait_ms, reader@2 ReadMemory's bytes history_memory_max_bytes
// and every other byte bound history_max_bytes (rulings 2026-11-24
// generated-only 4(a) and generated-only-2 6(a)). The method docs keep their
// numbers; this test keeps the numbers and the constants equal.
func TestHistoryBoundsAreTheirConstants(t *testing.T) {
	def := productionLogging(t)
	constant := map[string]int64{}
	for _, c := range def.Consts {
		if len(c.Ints) == 1 && strings.HasPrefix(c.Name, "history_") {
			constant[c.Name] = c.Ints[0]
		}
	}
	for _, name := range []string{"history_max_records", "history_max_bytes", "history_memory_max_bytes", "history_max_wait_ms"} {
		if _, ok := constant[name]; !ok {
			t.Fatalf("logging.thrift declares no %s", name)
		}
	}
	upper := func(text, pattern string) []int64 {
		var out []int64
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
			n, err := strconv.ParseInt(m[1], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	rangeUpper := func(f Field) (int64, bool) {
		r, ok := f.Ann["range"]
		if !ok {
			return 0, false
		}
		_, hi, found := strings.Cut(r, "..")
		n, err := strconv.ParseInt(hi, 10, 64)
		if !found || err != nil {
			t.Fatalf("range %q", r)
		}
		return n, true
	}
	equal := func(where, what string, n int64, name string) {
		t.Helper()
		if n != constant[name] {
			t.Errorf("%s states %d %s, %s is %d", where, n, what, name, constant[name])
		}
	}
	seen := map[string]int{}
	memory := 0
	for _, svc := range def.Services {
		if !contains(historyBoundServices, svc.WireName) {
			continue
		}
		seen[svc.WireName]++
		for _, m := range svc.Methods {
			where := svc.WireName + " " + m.Name
			for _, a := range m.Args {
				hi, ok := rangeUpper(a)
				switch {
				case !ok:
				case a.Name == "max_records" || a.Name == "max_rows":
					seen["records"]++
					equal(where, "records", hi, "history_max_records")
				case a.Name == "wait_ms":
					seen["wait"]++
					equal(where, "ms of wait", hi, "history_max_wait_ms")
				}
			}
			for _, n := range upper(m.Doc, `\b1\.\.(\d+) (?:returned )?(?:records|entries)`) {
				seen["records"]++
				equal(where, "records", n, "history_max_records")
			}
			for _, n := range upper(m.Doc, `\b1\.\.(\d+) encoded`) {
				seen["bytes"]++
				if where == historyMemoryMethod {
					memory++
					equal(where, "bytes", n, "history_memory_max_bytes")
					continue
				}
				equal(where, "bytes", n, "history_max_bytes")
			}
			for _, n := range upper(m.Doc, `\b0\.\.(\d+)\)?(?: ms)?`) {
				seen["wait"]++
				equal(where, "ms of wait", n, "history_max_wait_ms")
			}
		}
	}
	for _, name := range historyBoundServices {
		if seen[name] != 1 {
			t.Errorf("logging.thrift declares %s %d times", name, seen[name])
		}
	}
	if seen["records"] < 6 || seen["bytes"] < 4 || seen["wait"] < 4 || memory != 1 {
		t.Fatalf("the method docs name too few bounds: %v, memory page %d", seen, memory)
	}
}
