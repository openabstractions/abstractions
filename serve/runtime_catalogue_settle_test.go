package main

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

func TestPackingCatalogueSettlementParksAndWakesForOwnerChanges(t *testing.T) {
	policy := modelpack.DefaultPackPolicy()
	policy.ReplacePlain = true
	catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(),
		Dir: filepath.Join(t.TempDir(), "catalogue"), Policy: &policy, Logf: t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		packing := newRuntimePacking(t.Logf)
		providers := &runtimeProviders{}
		passes := make(chan struct{}, 8)
		done := make(chan struct{})
		sources := catalogueSettleSources{
			wake: packing.settleWake, retryAfter: packingSetup{policy: &policy}.settleEvery(),
			readers: func() catalogueReaderEvents { return observeCatalogueReaders(providers, nil) },
		}
		go func() {
			defer close(done)
			settleCatalogue(ctx, catalogue, sources, t.Logf, func() func() {
				return func() { passes <- struct{}{} }
			})
		}()
		synctest.Wait()
		requirePass := func() {
			t.Helper()
			select {
			case <-passes:
			default:
				t.Fatal("an owner event did not wake settlement")
			}
		}
		requirePass()
		idleSpan := 2 * sources.retryAfter
		time.Sleep(idleSpan)
		synctest.Wait()
		if len(passes) != 0 {
			t.Fatal("an empty catalogue kept settling without an event")
		}

		packing.catalogueChanged()
		synctest.Wait()
		requirePass()
		providers.publishPathReaderView(&pathReaderView{})
		synctest.Wait()
		requirePass()
		providers.publishPathReaderView(&pathReaderView{})
		synctest.Wait()
		if len(passes) != 0 {
			t.Fatal("an unchanged reader view looked like an owner change")
		}
		cancel()
		<-done
	})
}
