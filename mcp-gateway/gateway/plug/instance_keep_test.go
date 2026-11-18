package plug

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

type holdAnswer func(context.Context) (fwire.ApplicationChange, error)

// keeperFixture scripts Hold answers, runtime generations and counts
// announcements. The renewal clock never ticks.
type keeperFixture struct {
	answers   chan holdAnswer
	held      chan struct{}
	announced chan struct{}
	count     atomic.Int32
	gens      chan uint64
	gen       atomic.Uint64
}

func startKeeper(t *testing.T) (*keeperFixture, context.CancelFunc) {
	f := &keeperFixture{answers: make(chan holdAnswer, 4), held: make(chan struct{}, 4), announced: make(chan struct{}, 4), gens: make(chan uint64, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		keepInstance(ctx, instanceKeeper{
			hold: func(ctx context.Context) (fwire.ApplicationChange, error) {
				f.held <- struct{}{}
				select {
				case answer := <-f.answers:
					return answer(ctx)
				case <-ctx.Done():
					return fwire.ApplicationChange{}, ctx.Err()
				}
			},
			announce:   func(context.Context) error { f.count.Add(1); f.announced <- struct{}{}; return nil },
			generation: f.gen.Load,
			next: func(ctx context.Context, after uint64) (uint64, error) {
				select {
				case g := <-f.gens:
					f.gen.Store(g)
					return g, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			},
			renewal: time.Hour,
			ticks:   make(chan time.Time),
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return f, cancel
}

func (f *keeperFixture) await(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func TestKeepInstanceHeldMakesNoAnnouncement(t *testing.T) {
	f, cancel := startKeeper(t)
	f.await(t, f.held)
	cancel()
	if n := f.count.Load(); n != 0 {
		t.Fatalf("held instance announced %d times", n)
	}
}

// The held connection ends when the runtime exits. The plug announces only
// after the next runtime's ready signal, exactly once, and holds again.
func TestKeepInstanceReadmitsOnRuntimeReadyAfterConnectionEnds(t *testing.T) {
	f, _ := startKeeper(t)
	f.await(t, f.held)
	f.answers <- func(context.Context) (fwire.ApplicationChange, error) { return fwire.ApplicationChange{}, io.EOF }
	select {
	case <-f.announced:
		t.Fatal("announced before the next runtime was ready")
	case <-f.held:
		t.Fatal("held again before the next runtime was ready")
	default:
	}
	f.gens <- 2
	f.await(t, f.announced)
	f.await(t, f.held)
	if n := f.count.Load(); n != 1 {
		t.Fatalf("announced %d times after one runtime start", n)
	}
}

func TestKeepInstanceAnnouncesOnceAfterStale(t *testing.T) {
	f, _ := startKeeper(t)
	f.await(t, f.held)
	f.answers <- func(context.Context) (fwire.ApplicationChange, error) {
		return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeStale}, nil
	}
	f.await(t, f.announced)
	f.await(t, f.held)
	if n := f.count.Load(); n != 1 {
		t.Fatalf("announced %d times after stale", n)
	}
}
