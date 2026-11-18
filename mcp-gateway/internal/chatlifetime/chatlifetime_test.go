package chatlifetime

import (
	"context"
	"testing"
	"testing/synctest"

	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

type cancelFixture struct {
	cancel func(context.Context, string)
}

func (f cancelFixture) Observe(context.Context, string, int64, int64, int64, int64) (wire.ChatPage, error) {
	panic("teardown must never Observe")
}

func (f cancelFixture) Cancel(ctx context.Context, id string) (wire.ChatCancellation, error) {
	f.cancel(ctx, id)
	return wire.ChatCancellation{Outcome: wire.CancelOutcomeCancelled}, nil
}

func TestCloseSealsStartsAndWaitsForTheirResolution(t *testing.T) {
	for _, accept := range []bool{false, true} {
		t.Run(map[bool]string{false: "unresolved delivery", true: "late accepted reply"}[accept], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				scope := make(chan context.Context, 1)
				reply, joined := make(chan struct{}), make(chan struct{})
				cancels := make(chan string, 2)
				client := cancelFixture{cancel: func(ctx context.Context, id string) {
					if ctx.Err() != nil {
						t.Error("cleanup inherited the stopped session")
					}
					cancels <- id
				}}
				go func() {
					defer close(joined)
					_ = Run(t.Context(), func(ctx context.Context) error {
						h := Reserve(ctx)
						if h == nil {
							t.Error("initial reservation refused")
						}
						go func() {
							<-reply
							if accept {
								h.Accept(ctx, client, "late-reply")
							} else {
								h.Finish()
							}
						}()
						scope <- ctx
						return nil
					})
				}()
				ctx := <-scope
				<-ctx.Done()
				if Reserve(ctx) != nil {
					t.Error("teardown left admission open")
				}
				synctest.Wait()
				select {
				case <-joined:
					t.Error("teardown returned before the Start reservation settled")
				default:
				}
				close(reply)
				<-joined
				if !accept {
					if len(cancels) != 0 {
						t.Error("unknown delivery manufactured an operation to cancel")
					}
					return
				}
				select {
				case id := <-cancels:
					if id != "late-reply" || len(cancels) != 0 {
						t.Fatalf("canceled %q with %d further calls", id, len(cancels))
					}
				default:
					t.Fatal("late accepted handle escaped teardown")
				}
			})
		})
	}
}

func TestCloseAndDuplicateCancelJoinOneExistingExchange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		joined, duplicated := make(chan struct{}), make(chan struct{})
		accepted := make(chan *Held, 1)
		client := cancelFixture{cancel: func(_ context.Context, id string) {
			if id != "operation" {
				t.Errorf("unexpected operation %q", id)
			}
			close(entered)
			<-release
		}}
		go func() {
			defer close(joined)
			_ = Run(t.Context(), func(ctx context.Context) error {
				h := Reserve(ctx)
				h.Accept(ctx, client, "operation")
				go h.Cancel(ctx)
				<-entered
				h.Finish()
				accepted <- h
				return nil
			})
		}()
		h := <-accepted
		go func() {
			defer close(duplicated)
			h.Cancel(t.Context())
		}()
		synctest.Wait()
		select {
		case <-joined:
			t.Error("teardown returned before the in-flight Cancel")
		case <-duplicated:
			t.Error("duplicate Cancel returned before its owner")
		default:
		}
		close(release)
		<-joined
		<-duplicated
	})
}
