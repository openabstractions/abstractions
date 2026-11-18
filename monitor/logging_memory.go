package main

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The Panel's log view reads retained history through reader@1 and the
// records every application kept in memory only through reader@2 ReadMemory
// (LOG-P11). Records the store persisted are on disk and come from history,
// so the memory half asks for memory-only records and nothing is shown twice.

// maxPanelMemoryCursor bounds the memory continuation the page sends back.
const maxPanelMemoryCursor = 4096

var panelLogMemory = func(ctx context.Context) (*wire.ApplicationHistoryReaderClient, error) {
	return panelMachine().ResolveLoggingReaderV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

var panelAllApps = wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionAllApps}

// memoryHalf is the memory rings' share of one Panel page.
type memoryHalf struct {
	records []wire.Record
	next    string
	atEnd   bool
	missed  bool
}

// readPanelMemory reads one page of memory-only records. A runtime without
// the ring, a refusal or a failure leaves the half empty at its end with the
// cursor unchanged, and writes a log line: the view then shows the disk alone.
func readPanelMemory(ctx context.Context, reader *wire.ApplicationHistoryReaderClient, cursor string, count int64, wait time.Duration) memoryHalf {
	half := memoryHalf{next: cursor, atEnd: true}
	if reader == nil {
		return half
	}
	page, err := reader.WithContext(ctx).ReadMemory(panelAllApps, cursor, min(count, 256), logPageBytes, true, wait.Milliseconds())
	var service *wire.ServiceError
	switch {
	case err != nil && ctx.Err() != nil:
	case errors.As(err, &service) && service.Code == wire.ServiceErrorCodeUnknownMethod:
	case err != nil:
		slog.Warn("memory records unavailable: {cause}", "component", "logging", "cause", err)
	case page.Outcome == wire.HistoryPageOutcomePage:
		half = memoryHalf{records: page.Records, next: page.Next, atEnd: page.AtEnd, missed: page.Missed}
	case page.Outcome == wire.HistoryPageOutcomeUnsupported:
	case page.Outcome == wire.HistoryPageOutcomeGap:
		// A restarted runtime holds a new ring; continue from its end.
		half.next = "end"
		slog.Info("memory records restarted after a runtime restart", "component", "logging")
	default:
		slog.Info("memory records {outcome}", "component", "logging", "outcome", page.Outcome)
	}
	return half
}

// panelMemoryBaseline turns an empty or end memory cursor into a sealed one at
// the ring's current end, so a following wait that is cut short loses nothing.
func panelMemoryBaseline(ctx context.Context, reader *wire.ApplicationHistoryReaderClient, cursor string) string {
	if cursor != "" && cursor != "end" {
		return cursor
	}
	half := readPanelMemory(ctx, reader, "end", 1, 0)
	if half.next == "end" || half.next == "" {
		return "end"
	}
	return half.next
}

// followPanelLogs waits on retained history and on the memory rings at once.
// Whichever answers with records first ends the other's wait; the other keeps
// its cursor.
func followPanelLogs(ctx context.Context, observe func(context.Context) (wire.Page, error), cursor string, memory *wire.ApplicationHistoryReaderClient, memoryCursor string, count int64, wait time.Duration) (wire.Page, memoryHalf, error) {
	race, cancel := context.WithCancel(ctx)
	defer cancel()
	type diskResult struct {
		page wire.Page
		err  error
	}
	diskDone := make(chan diskResult, 1)
	memoryDone := make(chan memoryHalf, 1)
	go func() {
		page, err := observe(race)
		diskDone <- diskResult{page, err}
	}()
	if memory != nil {
		memoryCursor = panelMemoryBaseline(race, memory, memoryCursor)
	}
	go func() { memoryDone <- readPanelMemory(race, memory, memoryCursor, count, wait) }()
	var disk *diskResult
	var half *memoryHalf
	for disk == nil || half == nil {
		select {
		case d := <-diskDone:
			disk = &d
			cancel()
		case m := <-memoryDone:
			half = &m
			if len(m.records) > 0 {
				cancel()
			}
		}
	}
	if disk.err != nil && race.Err() != nil && ctx.Err() == nil {
		// The memory half answered first; history keeps its cursor.
		return wire.Page{Outcome: wire.PageOutcomePage, Records: []wire.Record{}, Next: cursor, AtEnd: true}, *half, nil
	}
	return disk.page, *half, disk.err
}

// mergeMemoryRecords adds the memory half to a view in record time order.
func mergeMemoryRecords(view *logView, half memoryHalf, filter logFilter) {
	view.MemoryNext, view.Missed = half.next, half.missed
	if len(half.records) == 0 {
		return
	}
	for _, record := range half.records {
		presented := presentRecord(record)
		presented.Memory = true
		if filter.keep(presented) {
			view.Records = append(view.Records, presented)
		} else {
			view.Hidden++
		}
	}
	sort.SliceStable(view.Records, func(i, j int) bool {
		a, errA := time.Parse(time.RFC3339Nano, view.Records[i].Time)
		b, errB := time.Parse(time.RFC3339Nano, view.Records[j].Time)
		return errA == nil && errB == nil && a.Before(b)
	})
}
