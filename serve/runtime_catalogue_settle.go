package main

import (
	"context"
	"time"

	"github.com/openabstractions/abstraction-storage/go/modelpack"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (p *runtimePacking) catalogueChanged() {
	select {
	case p.settleWake <- struct{}{}:
	default:
	}
}

// Explicit Storage removal and automatic settlement each take a fresh
// reader pass before the catalogue lock. This keeps the cached application
// and link readings tied to that pass even while the worker is parked.
func (p *runtimePacking) prepareCatalogueReaders(ctx context.Context) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case p.readerPass <- struct{}{}:
	}
	release := func() { <-p.readerPass }
	p.links.reset()
	p.published.refresh(ctx)
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

type catalogueReaderEvents struct {
	folders, declarations, applications <-chan struct{}
	unobserved                          bool
}

func observeCatalogueReaders(providers *runtimeProviders, apps *applicationV3Gateway) catalogueReaderEvents {
	var events catalogueReaderEvents
	if providers == nil {
		events.unobserved = true
	} else {
		events.folders = providers.pathReaderGeneration()
		events.declarations = providers.inventoryGeneration()
		view, err := providers.pathReaderFolders()
		// Registry/Inventory notify their own decisions. A raw link
		// under a declared folder or behind the separate lending ledger
		// can change without either decision changing.
		events.unobserved = err != nil || len(view.folders)+len(view.setup) != 0 || providers.lendingSupervisor() != nil
	}
	if apps != nil {
		events.applications = apps.directoryChanged(context.Background())
		apps.mu.Lock()
		// Directory events cover admission and liveness. An owned app
		// can change model_folders entities without another admission.
		events.unobserved = events.unobserved || events.applications == nil || len(apps.owned) != 0
		apps.mu.Unlock()
	}
	return events
}

type catalogueSettleSources struct {
	dirs       [2]string
	wake       <-chan struct{}
	readers    func() catalogueReaderEvents
	retryAfter time.Duration
	// afterPass runs after each settle pass; nil runs nothing.
	afterPass func()
}

// settleCatalogue takes one initial pass with the owners armed. A directory
// change, observed path-reader change, or linked name then wakes a fresh
// pass. Only an unobserved needed input or a failed check arms a retry.
func settleCatalogue(ctx context.Context, c *modelpack.Catalogue, sources catalogueSettleSources, logf func(string, ...any), prepare func() func()) {
	var packageWatches [2]*watch.DirSource
	defer func() {
		for _, source := range packageWatches {
			if source != nil {
				_ = source.Close()
			}
		}
	}()
	canSettle := c.MaySettle()
	for ctx.Err() == nil {
		var changes [2]<-chan struct{}
		events := catalogueReaderEvents{unobserved: true}
		sourceRetry := false
		if canSettle {
			changes, sourceRetry = armInventoryPackageWatches(sources.dirs, &packageWatches)
			if sources.readers != nil {
				events = sources.readers()
			}
		}
		release := prepare()
		if release == nil {
			return
		}
		_, pending, err := c.SettleObserved()
		release()
		if err != nil {
			logf("runtime: model packing: the catalogue was not settled: %v", err)
		}
		if sources.afterPass != nil {
			sources.afterPass()
		}
		if !canSettle {
			return
		}
		var timer *time.Timer
		var retry <-chan time.Time
		if sources.retryAfter > 0 && (sourceRetry || err != nil || pending.Retry || pending.Readers && events.unobserved) {
			timer = time.NewTimer(sources.retryAfter)
			retry = timer.C
		}
		select {
		case <-ctx.Done():
		case <-sources.wake:
		case <-events.folders:
		case <-events.declarations:
		case <-events.applications:
		case _, open := <-changes[0]:
			if !open {
				_ = packageWatches[0].Close()
				packageWatches[0] = nil
			}
		case _, open := <-changes[1]:
			if !open {
				_ = packageWatches[1].Close()
				packageWatches[1] = nil
			}
		case <-retry:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}
