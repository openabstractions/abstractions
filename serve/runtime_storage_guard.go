package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"sync"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstractions/serve/internal/downloadspace"
)

// The write guard on the runtime's content (storage STO-W14, STO-W15;
// rulings 2026-11-22, STORAGE-HOLDS-AND-QUOTA). Every app's writes keep the
// disk's floor, the smaller of 1 GiB and 2% of the volume, as a managed
// download does (download DL-R45). The person's per-app budget,
// storage_app_budget, is off by default; it is read live and kept for a few
// seconds, since every Begin asks.

// budgetCacheFor is how long one reading of storage_app_budget answers.
const budgetCacheFor = 5 * time.Second

// contentFloor answers a folder's volume's free bytes and its floor. A
// volume whose space cannot be read answers false, and the write goes ahead.
func contentFloor(folder string) (free, floor int64, ok bool) {
	freeBytes, total, err := localDownloadDiskSpace(folder)
	if err != nil {
		return 0, 0, false
	}
	return int64(min(freeBytes, math.MaxInt64)), int64(downloadspace.Floor(total)), true
}

// readAppBudget reads storage_app_budget: a byte count is on, unlimited or
// an absent value is off. A reading that fails is an error.
func readAppBudget(ctx context.Context, read func(context.Context, []string) (wire.ReadResult, error)) (int64, bool, error) {
	answer, err := read(ctx, []string{"storage_app_budget"})
	if err != nil {
		return 0, false, err
	}
	if answer.Outcome != wire.ReadOutcomeRead || answer.Refusal != nil || len(answer.Refused) != 0 || len(answer.Entries) != 1 ||
		answer.Entries[0].Key != "storage_app_budget" {
		return 0, false, errors.New("runtime: the per-app storage budget is unavailable")
	}
	value := answer.Entries[0].Value
	switch {
	case value == nil || value.Kind == wire.ValueKindUnlimited:
		return 0, false, nil
	case value.Kind == wire.ValueKindBytes && value.Bytes > 0:
		return value.Bytes, true, nil
	}
	return 0, false, errors.New("runtime: the per-app storage budget is not a size")
}

// appBudget keeps the last reading of the budget for budgetCacheFor. A
// reading that fails keeps the budget off and writes one log line: the
// budget bounds accounting, and the floor still protects the disk.
type appBudget struct {
	read   func(context.Context) (int64, bool, error)
	now    func() time.Time
	mu     sync.Mutex
	at     time.Time
	budget int64
	on     bool
	failed bool
}

func (b *appBudget) get(ctx context.Context) (int64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !b.at.IsZero() && now.Sub(b.at) < budgetCacheFor {
		return b.budget, b.on
	}
	// The reading answers every app for a few seconds, so it outlives the
	// caller that happened to start it.
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	budget, on, err := b.read(read)
	if err != nil {
		if !b.failed {
			slog.Warn("The per-app storage budget could not be read; apps write without it", "error", err)
		}
		b.failed = true
		budget, on = 0, false
	} else {
		b.failed = false
	}
	b.at, b.budget, b.on = now, budget, on
	return budget, on
}

// configureWriterGuard adds the guard to the runtime's writer.
func (c *runtimeContent) configureWriterGuard(o *host.Options) {
	if c == nil || c.readBudget == nil || o.StorageWritePolicy == nil {
		return
	}
	root := c.store.Root()
	budget := &appBudget{read: c.readBudget, now: time.Now}
	o.StorageWriterGuard = &storageservice.WriterGuard{
		Space:      func() (int64, int64, bool) { return contentFloor(root) },
		Budget:     budget.get,
		Ledger:     casapi.BoundedFileStore{MaxBytes: storageservice.MaxRecordFileBytes},
		LedgerPath: filepath.Join(root, "writer-ledger.json"),
		Logf: func(format string, args ...any) {
			slog.Warn(fmt.Sprintf(format, args...))
		},
	}
}
