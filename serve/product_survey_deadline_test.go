package main

import (
	"context"
	"testing"
	"time"
)

// The product survey ends at the caller's deadline or after the reading's
// age, whichever comes first. A survey the caller's end cut short leaves the
// last complete reading in place; one that outlasted the reading's age is
// kept for that age. A reader waiting behind a survey leaves at its own end.
func TestProductSurveyKeepsTheCallersDeadline(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	product := registry3LegacyFile("slow-engine", "product.exe")
	product.Source = declarationSourceProduct
	var surveyed context.Context
	slow := false
	p.products = func(ctx context.Context) []providerFile {
		surveyed = ctx
		if slow {
			// The product answers after the survey's context ends.
			<-ctx.Done()
			return nil
		}
		return []providerFile{product}
	}
	deadline := testWaitDeadline(t)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	if got := p.productDeclarationsContext(ctx); len(got) != 1 {
		t.Fatalf("first survey read %d products", len(got))
	}
	if at, ok := surveyed.Deadline(); !ok || !at.Before(deadline) || at.After(time.Now().Add(productDeclarationAge)) {
		t.Fatalf("the survey ran to %v (%t), past the reading's age within the caller's %v", at, ok, deadline)
	}
	p.forgetProducts()
	slow = true
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	if got := p.productDeclarationsContext(short); len(got) != 1 {
		t.Fatalf("a survey cut short replaced the reading: %d products", len(got))
	}
	shortEnd, _ := short.Deadline()
	if at, ok := surveyed.Deadline(); !ok || !at.Equal(shortEnd) {
		t.Fatalf("the survey ran to %v (%t), not the caller's earlier %v", at, ok, shortEnd)
	}
	p.productsMu.Lock()
	current := p.productHas
	p.productsMu.Unlock()
	if current {
		t.Fatal("a survey cut short was kept as the current reading")
	}
	// A survey that outlasted the reading's age is kept, as a complete one
	// is, so a product that never answers holds up one survey in that age.
	p.productSurveyAge = 50 * time.Millisecond
	p.forgetProducts()
	surveys := 0
	p.products = func(ctx context.Context) []providerFile {
		surveyed = ctx
		surveys++
		<-ctx.Done()
		return nil
	}
	if got := p.productDeclarationsContext(context.Background()); len(got) != 0 {
		t.Fatalf("the aged survey's reading: %d products", len(got))
	}
	if _, ok := surveyed.Deadline(); !ok {
		t.Fatal("an undated caller's survey ran past the reading's age")
	}
	p.productDeclarationsContext(context.Background())
	if surveys != 1 {
		t.Fatalf("a hung product held up %d surveys, not one", surveys)
	}

	// A reader waiting behind a running survey leaves when its own context
	// ends and reads the cached reading.
	p.productSurveyAge = 0
	p.forgetProducts()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.products = func(context.Context) []providerFile {
		close(started)
		<-release
		return []providerFile{product}
	}
	go func() { defer close(done); p.productDeclarationsContext(context.Background()) }()
	<-started
	ended, end := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer end()
	if got := p.productDeclarationsContext(ended); len(got) != 0 {
		t.Fatalf("a reader whose context ended read %d products from the running survey", len(got))
	}
	close(release)
	<-done
	if got := p.productDeclarationsContext(t.Context()); len(got) != 1 {
		t.Fatalf("the finished survey left %d products", len(got))
	}
}

// A reading past half its age is surveyed again by one reader while the
// others keep the current reading without waiting, so evidence a product
// keeps renewing never lapses.
func TestProductSurveyRefreshesAheadOfTheReadingsAge(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	product := registry3LegacyFile("steady-engine", "product.exe")
	product.Source = declarationSourceProduct
	surveys := 0
	p.products = func(context.Context) []providerFile {
		surveys++
		return []providerFile{product}
	}
	if got := p.productDeclarationsContext(t.Context()); len(got) != 1 || surveys != 1 {
		t.Fatalf("first survey: %d products, %d surveys", len(got), surveys)
	}
	if got := p.productDeclarationsContext(t.Context()); len(got) != 1 || surveys != 1 {
		t.Fatalf("a fresh reading was surveyed again: %d products, %d surveys", len(got), surveys)
	}

	// Past half its age, one reader surveys; a concurrent reader reads the
	// current reading at once.
	aged := time.Now().Add(-productDeclarationAge/2 - time.Second)
	p.productsMu.Lock()
	p.productAt = aged
	p.productsMu.Unlock()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.products = func(context.Context) []providerFile {
		surveys++
		close(started)
		<-release
		return []providerFile{product}
	}
	go func() { defer close(done); p.productDeclarationsContext(context.Background()) }()
	<-started
	waited, end := context.WithDeadline(t.Context(), testWaitDeadline(t))
	defer end()
	if got := p.productDeclarationsContext(waited); len(got) != 1 || waited.Err() != nil {
		t.Fatalf("a reader behind the refresh read %d products (%v)", len(got), waited.Err())
	}
	if current, _ := p.productReadingAge(); !current {
		t.Fatal("the reading lapsed while it was refreshed")
	}
	close(release)
	<-done
	p.productsMu.Lock()
	renewed := p.productAt.After(aged)
	p.productsMu.Unlock()
	if surveys != 2 || !renewed {
		t.Fatalf("the refresh ran %d surveys, renewed %t", surveys, renewed)
	}

	// A refresh the caller's end cut short keeps the current reading with
	// its own observation time.
	p.productsMu.Lock()
	p.productAt = aged
	p.productsMu.Unlock()
	p.products = func(ctx context.Context) []providerFile {
		<-ctx.Done()
		return nil
	}
	short, cancelShort := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelShort()
	if got := p.productDeclarationsContext(short); len(got) != 1 {
		t.Fatalf("a refresh cut short replaced the reading: %d products", len(got))
	}
	p.productsMu.Lock()
	kept := p.productAt.Equal(aged)
	p.productsMu.Unlock()
	if !kept {
		t.Fatal("a refresh cut short extended the reading's age")
	}
}
