package main

import (
	"context"
	"errors"
	"fmt"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The Activity timeline's Memory lines (architect rulings 3 and 5,
// 2026-11-12): one line per confirmed yield names the holder, requested
// model and asker. One line per blocked load names the unmanaged holder
// and tells the person how to free that memory.
// The resource service writes both as records of its own program in the
// runtime's log (resource RES-L10, architect ruling 2026-11-27 item 2). This
// Panel reads them through logging reader@2. The programs, leases, labels and
// amounts are private values, which reach the person's own log viewer alone
// (logging LOG-P12). They are display data: a read that fails lists nothing
// and logs one line.

// The oa_event values of the resource service's Memory records (resource
// RES-L10).
const (
	memoryEventLabel   = "resource.label"
	memoryEventFreed   = "resource.freed"
	memoryEventForeign = "resource.foreign"
	memoryEventUnload  = "resource.unloaded"
	// A person's Try again and Delete partial file, which the download
	// operator in the same runtime records.
	downloadEventRestarted = "download.restarted"
	downloadEventDeleted   = "download.partial_deleted"
)

// memoryActivityEvents is the most lines one answer carries, newest kept.
// memoryActivityPages bounds the reader@2 pages one answer reads; each page
// is at most 256 records and 64 KiB. memoryLabelsKept bounds the lease
// labels kept between answers.
const (
	memoryActivityEvents = 512
	memoryActivityPages  = 64
	memoryLabelsKept     = 4096
)

// memoryActivityTarget is the log the Memory lines come from: the records of
// the program serving abstraction.resource/leases@1, which is the runtime.
// The Activity page's /activity/changes waits on logging observer@2 Observe
// with this target. Tests replace it.
var memoryActivityTarget = func(ctx context.Context) (logwire.ApplicationLogTarget, error) {
	binding, err := panelMachine().ResolveService(ctx, facade.ResourceLeasesContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return logwire.ApplicationLogTarget{}, err
	}
	t := binding.Transport()
	if t.Server == nil || t.Server.Program == "" {
		return logwire.ApplicationLogTarget{}, errors.New("the resource program is unknown")
	}
	// The trusted installation expectation names the program, never a record.
	return logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: t.Server.Program}, nil
}

// memoryActivityReader is reader@2's Read, bound to the request's context.
var memoryActivityReader = func(ctx context.Context) (messageHistoryReader, error) {
	reader, err := panelMachine().ResolveLoggingReaderV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return reader.WithContext(ctx), nil
}

// memoryRecord is the part of one Memory record the lines read.
type memoryRecord struct {
	At         int64
	Event      string
	Asker      string
	Holder     string
	Lease      string
	Label      string
	AskerLease string
	Amount     int64
}

// memoryHistory is what this Panel has read of the Memory records: the
// reader@2 cursor, the newest freed and foreign records and the lease
// labels. Each answer reads on from the cursor, so a long log is read once.
type memoryHistory struct {
	mu      sync.Mutex
	program string
	cursor  string
	records []memoryRecord
	labels  map[string]string
}

var memoryLines memoryHistory

// activityMemory answers GET with the retained Memory lines.
func (p *servicePanel) activityMemory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	out := activityPage{Outcome: "page", Events: []activityEvent{}, Complete: true}
	ctx, cancel := panelCall(r)
	defer cancel()
	records, labels, err := memoryLines.read(ctx)
	if err != nil {
		slog.Warn("memory lines unavailable: {cause}", "component", "activity", "cause", err)
		panelJSON(w, out)
		return
	}
	out.Events = memoryActivityLines(records, labels, p.programTitler(ctx))
	panelJSON(w, out)
}

// read reads the runtime's log on from the cursor and returns the retained
// records and labels. A gap starts again from the earliest record.
func (h *memoryHistory) read(ctx context.Context) ([]memoryRecord, map[string]string, error) {
	target, err := memoryActivityTarget(ctx)
	if err != nil {
		return nil, nil, err
	}
	reader, err := memoryActivityReader(ctx)
	if err != nil {
		return nil, nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.program != target.Program || h.labels == nil {
		h.restart(target.Program)
	}
	restarted := false
	for range memoryActivityPages {
		page, err := reader.Read(target, h.cursor, 256, 65536)
		if err != nil {
			return nil, nil, err
		}
		if page.Outcome == logwire.HistoryPageOutcomeGap && !restarted {
			h.restart(target.Program)
			restarted = true
			continue
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return nil, nil, fmt.Errorf("the runtime log read %s", page.Outcome)
		}
		for _, record := range page.Records {
			h.add(record)
		}
		if page.Next == "" || page.Next == h.cursor {
			break
		}
		h.cursor = page.Next
		if page.AtEnd {
			break
		}
	}
	labels := make(map[string]string, len(h.labels))
	for lease, label := range h.labels {
		labels[lease] = label
	}
	return append([]memoryRecord(nil), h.records...), labels, nil
}

// restart forgets what was read, for program's log from its earliest record.
func (h *memoryHistory) restart(program string) {
	h.program, h.cursor, h.records, h.labels = program, "", nil, map[string]string{}
}

// add keeps one record: a label by its lease, and a freed or foreign record
// among the newest memoryActivityEvents. Other records are left out.
func (h *memoryHistory) add(record logwire.Record) {
	a := record.Attrs
	private := func(key string) string { return a[key+".private"] }
	switch a["oa_event"] {
	case memoryEventLabel:
		if lease := a[resourceservice.LeaseAttribute]; lease != "" {
			h.labels[lease] = private("label")
			h.pruneLabels()
		}
		return
	case memoryEventFreed, memoryEventForeign, memoryEventUnload, downloadEventRestarted, downloadEventDeleted:
	default:
		return
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return
	}
	amount, _ := strconv.ParseInt(private("amount"), 10, 64)
	h.records = append(h.records, memoryRecord{At: at.UnixMilli(), Event: a["oa_event"], Asker: private("asker"), Holder: private("holder"),
		Lease: a[resourceservice.LeaseAttribute], Label: private("label"), AskerLease: a[resourceservice.AskerLeaseAttribute], Amount: amount})
	if len(h.records) > 2*memoryActivityEvents {
		h.records = append([]memoryRecord(nil), h.records[len(h.records)-memoryActivityEvents:]...)
	}
}

// pruneLabels keeps the labels of leases the retained records name once more
// than memoryLabelsKept are held.
func (h *memoryHistory) pruneLabels() {
	if len(h.labels) <= memoryLabelsKept {
		return
	}
	named := map[string]bool{}
	for _, record := range h.records {
		named[record.Lease], named[record.AskerLease] = true, true
	}
	for lease := range h.labels {
		if !named[lease] {
			delete(h.labels, lease)
		}
	}
}

// memoryActivityLines words the freed and foreign records, oldest first, at
// most memoryActivityEvents of them, newest kept. A lease's label comes from
// labels, the latest label record for that lease, since an asker labels its
// lease after the yield it asked for; a freed record's own label wins for its
// holder.
func memoryActivityLines(records []memoryRecord, labels map[string]string, names *programTitler) []activityEvent {
	events := []activityEvent{}
	for _, record := range records {
		event := activityEvent{At: record.At, App: "Memory"}
		switch record.Event {
		case memoryEventFreed:
			holderLabel := record.Label
			if holderLabel == "" {
				holderLabel = labels[record.Lease]
			}
			askerLabel := ""
			if record.AskerLease != "" {
				askerLabel = labels[record.AskerLease]
			}
			event.What = freedSentence(names, record.Holder, holderLabel, record.Asker, askerLabel)
			event.Program, event.Also = record.Asker, record.Holder
		case memoryEventForeign:
			event.What = foreignMemorySentence(memoryProgramName(names, record.Holder), record.Amount)
			if event.What == "" {
				continue
			}
			event.Program, event.Also = record.Asker, record.Holder
		case memoryEventUnload:
			app, model := splitLeaseLabel(record.Label)
			if model == "" {
				model = app
			}
			event.What = personActSentence(names, record.Asker, "freed", record.Amount, model)
			event.Program, event.Also = record.Asker, record.Holder
		case downloadEventRestarted:
			event.What = personActSentence(names, record.Asker, "started again", 0, record.Label)
			event.Program = record.Asker
		case downloadEventDeleted:
			event.What = personActSentence(names, record.Asker, "deleted", record.Amount, record.Label)
			event.Program = record.Asker
		default:
			continue
		}
		if record.Event == memoryEventUnload || record.Event == downloadEventRestarted || record.Event == downloadEventDeleted {
			event.App = actorName(names, record.Asker)
		}
		events = append(events, event)
	}
	if len(events) > memoryActivityEvents {
		events = events[len(events)-memoryActivityEvents:]
	}
	return events
}

// freedSentence is one confirmed yield (ruling 3): "OpenAbstractions freed
// memory in <holder app> (<holder model>) for <asker model>, which <asker
// app> asked for." A label is "<app>: <model>" as its lease holder set it,
// split at the first ": ". A missing label names the program. A holder
// with no model part drops the parentheses. An asker with no model part
// is named once as the app the memory was freed for.
func freedSentence(names *programTitler, holder, holderLabel, asker, askerLabel string) string {
	holderApp, holderModel := splitLeaseLabel(holderLabel)
	holderApp = memoryAppName(names, holder, holderApp)
	askerApp, askerModel := splitLeaseLabel(askerLabel)
	askerApp = memoryAppName(names, asker, askerApp)
	in := holderApp
	if holderModel != "" {
		in += " (" + holderModel + ")"
	}
	if askerModel == "" {
		return "OpenAbstractions freed memory in " + in + " for " + askerApp + "."
	}
	return "OpenAbstractions freed memory in " + in + " for " + askerModel + ", which " + askerApp + " asked for."
}

// splitLeaseLabel is a label's app and model parts; a label without ": " is
// all app.
func splitLeaseLabel(label string) (app, model string) {
	label = strings.TrimSpace(label)
	if i := strings.Index(label, ": "); i >= 0 {
		return strings.TrimSpace(label[:i]), strings.TrimSpace(label[i+2:])
	}
	return label, ""
}

// foreignMemorySentence is ruling 5's sentence for memory no lease covers,
// worded and sized as the provider kit's refusal words it
// (abstraction-provider-kit/go/refusal foreignSentence): whole gigabytes of
// 2^30, at least 1. A program with no name to give holds memory the person
// is told about in the first sentence alone. "" for no amount.
func foreignMemorySentence(name string, amount int64) string {
	if amount <= 0 {
		return ""
	}
	gb := (amount + 1<<29) >> 30
	if gb < 1 {
		gb = 1
	}
	if name == "" || name == unknownProgramWords {
		return fmt.Sprintf("A program on this PC holds %d GB that OpenAbstractions doesn't manage.", gb)
	}
	return fmt.Sprintf("%s holds %d GB that OpenAbstractions doesn't manage. Unload it in %s, or close %s.", name, gb, name, name)
}

// unknownProgramWords names a program a record gives no path for.
const unknownProgramWords = "a program on this PC"

// memoryProgramName names a program in a Memory line by the Device page's
// rule (programTitler.deviceName, architect ruling R35 item 5): its
// registered or product title, else its signed FileDescription. The file
// name is the last resort and logs one line per program
// (identity.ProgramFileTitle). An empty program reads unknownProgramWords.
// memoryAppName names a lease's program in a Memory line. A program with a
// registered title or a signed file description is named by it, whatever its
// label says. A program without either is
// named by its label's app part, which passes the same check as a file
// description, so no label reads "OpenAbstractions" or another reserved
// title.
func memoryAppName(names *programTitler, program, labelApp string) string {
	if strings.TrimSpace(program) != "" {
		if name := names.deviceName(program); name != "" {
			return name
		}
	}
	if name := deviceDescription(labelApp); name != "" {
		return name
	}
	return memoryProgramName(names, program)
}

func memoryProgramName(names *programTitler, program string) string {
	if strings.TrimSpace(program) == "" {
		return unknownProgramWords
	}
	if name := names.deviceName(program); name != "" {
		return name
	}
	name := identity.ProgramFileTitle(program)
	if name == "" {
		return unknownProgramWords
	}
	logNameFallback(program)
	return name
}

// namedByFile holds the programs already logged as named by their file, so
// a live page that rereads every few seconds logs each one once.
var (
	namedByFileMu sync.Mutex
	namedByFile   = map[string]bool{}
)

// logNameFallback writes one log line the first time this process names
// program by its file: it has no registered title and no signed
// FileDescription.
func logNameFallback(program string) {
	namedByFileMu.Lock()
	defer namedByFileMu.Unlock()
	if namedByFile[program] {
		return
	}
	if len(namedByFile) >= 512 {
		clear(namedByFile)
	}
	namedByFile[program] = true
	slog.Info("{program} has no registered title or file description; named by its file", "component", "memory", "program", program)
}

// personActSentence is one act in the owner's Activity words: who, what,
// and on which item, as in "<app> freed 22.6 GB: Tiny 35B".
// An unknown amount is left out; an unknown item ends the sentence.
func personActSentence(names *programTitler, program, verb string, amount int64, item string) string {
	what := actorName(names, program) + " " + verb
	if amount > 0 {
		what += " " + activityBytes(amount)
	}
	if item = strings.TrimSpace(item); item != "" {
		return what + ": " + item
	}
	return what + "."
}

// activityBytes words an amount as the Panel's oaBytes does: 1024-based,
// three significant figures.
func activityBytes(n int64) string {
	units := []string{"bytes", "KB", "MB", "GB", "TB", "PB"}
	v, unit := float64(n), 0
	for v >= 999.5 && unit < len(units)-1 {
		v /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d bytes", n)
	}
	text := strconv.FormatFloat(v, 'f', 2, 64)
	if v >= 99.5 {
		text = strconv.FormatFloat(v, 'f', 0, 64)
	} else if v >= 9.995 {
		text = strconv.FormatFloat(v, 'f', 1, 64)
	}
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text + " " + units[unit]
}

// actorName is who pressed: the program's app name, the Panel when none.
func actorName(names *programTitler, program string) string {
	who := memoryProgramName(names, program)
	if who == "" || who == unknownProgramWords {
		return "The Panel"
	}
	return who
}
