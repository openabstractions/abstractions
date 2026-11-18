package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

type providerAdmissionError string

func (e providerAdmissionError) Error() string { return string(e) }

type providerConflictError string

func (e providerConflictError) Error() string { return string(e) }

type providerMutation func(string, []byte, any) error

// admitPairedName distinguishes a proven reservation from unavailable facts.
// It waits within ctx for the pairing state, so the caller holds neither p.mu
// nor the registration directory.
func (p *runtimeProviders) admitPairedName(ctx context.Context, name string) error {
	p.mu.Lock()
	admission := p.pairedNameAdmission
	p.mu.Unlock()
	if admission == nil {
		return nil
	}
	return pairedNameOutcome(admission(ctx, name, true))
}

// admitPairedNameLocked is admitPairedName under p.mu, inside a commit's CAS
// lock: it reads the pairing state only when the state is free at once.
func (p *runtimeProviders) admitPairedNameLocked(ctx context.Context, name string) error {
	if p.pairedNameAdmission == nil {
		return nil
	}
	return pairedNameOutcome(p.pairedNameAdmission(ctx, name, false))
}

// pairedNameOutcome classifies the pairing state's answer for an edit.
func pairedNameOutcome(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errPairingConflict) {
		return providerConflictError("paired_binding_name")
	}
	return errors.Join(providerAdmissionError("unavailable"), err)
}

// providerEditAdmission retains the entry point's actual action and caller.
// It runs again after waits, including inside the existing native CAS owner.
func (o *inferenceOperator) providerEditAdmission(ctx context.Context, caller inference.Subject, action string) func() error {
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if word := o.gate(ctx, caller, action); word != "" {
			return providerAdmissionError(word)
		}
		return ctx.Err()
	}
}

func providerAdmit(ctx context.Context, admit func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if admit != nil {
		if err := admit(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// providerMutator binds the observed bytes, including actual absence, under
// the same native CAS lock used by every cooperating configuration writer.
// Its read bound derives from the actual old/new bytes, not a product limit.
func providerMutator(ctx context.Context, admit func() error) providerMutation {
	return func(path string, base []byte, value any) error {
		if value == nil {
			unlock, err := cas.LockContext(ctx, path, false)
			if err != nil {
				return err
			}
			defer unlock()
			cur, err := cas.ReadLimitContext(ctx, path, int64(len(base))+1)
			if err != nil {
				return err
			}
			if !bytes.Equal(cur, base) {
				return cas.ErrMoved
			}
			if err := providerAdmit(ctx, admit); err != nil {
				return err
			}
			return os.Remove(path)
		}
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		limit := max(len(base), len(raw), 1)
		return cas.ChangeLimitContext(ctx, path, int64(limit), func(cur []byte) ([]byte, error) {
			if !bytes.Equal(cur, base) {
				return nil, cas.ErrMoved
			}
			if base == nil {
				if _, err := os.Lstat(path); err == nil {
					return nil, cas.ErrMoved
				} else if !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
			}
			if err := providerAdmit(ctx, admit); err != nil {
				return nil, err
			}
			return raw, nil
		})
	}
}

// commitAdmission is called with p.mu held. Rights reads release their policy
// locks before their post-change callbacks; no child retirement runs here.
func (p *runtimeProviders) commitAdmission(ctx context.Context, expected, name string, paired bool, admit func() error) func() error {
	return p.commitAdmissionWithRevision(ctx, expected, name, paired, admit, func() (string, error) {
		_, revision, _, err := p.readWithDisabled(false)
		return revision, err
	})
}

func (p *runtimeProviders) commitAdmissionWithRevision(ctx context.Context, expected, name string, paired bool, admit func() error, read func() (string, error)) func() error {
	return func() error {
		if err := providerAdmit(ctx, admit); err != nil {
			return err
		}
		if paired {
			if err := p.admitPairedNameLocked(ctx, name); err != nil {
				return err
			}
		}
		revision, err := read()
		if err != nil {
			return err
		}
		if revision != expected {
			return cas.ErrMoved
		}
		return ctx.Err()
	}
}

func providerKnownPrecommit(err error) bool {
	var admission providerAdmissionError
	var conflict providerConflictError
	return errors.As(err, &admission) || errors.As(err, &conflict) ||
		errors.Is(err, cas.ErrMoved) || errors.Is(err, cas.ErrTooLarge) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// editFailureLocked preserves domain refusals and reports a fresh conflict
// revision. A failed read or uncertain write never becomes an empty registry.
func (p *runtimeProviders) editFailureLocked(err error) wire.DeclarationChange {
	var admission providerAdmissionError
	if errors.As(err, &admission) {
		return wire.DeclarationChange{Outcome: declarationEditRefusal(string(admission))}
	}
	var conflict providerConflictError
	if errors.Is(err, cas.ErrMoved) || errors.Is(err, cas.ErrTooLarge) || errors.As(err, &conflict) {
		_, revision, readErr := p.readCached()
		if readErr == nil {
			reason := "revision"
			if conflict != "" {
				reason = string(conflict)
			}
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: reason}
		}
		p.report(readErr)
	}
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
}

func (p *runtimeProviders) beginRetirementLocked(name string) *providerSupervisor {
	old := p.supervisors[name]
	delete(p.supervisors, name)
	// A later projection can discard the staged successor, but the first
	// retirement keeps custody of the launched child until it is confirmed gone.
	if old == nil || p.retiring[name] != nil {
		return nil
	}
	if p.retiring == nil {
		p.retiring = map[string]*providerSupervisor{}
	}
	p.retiring[name] = old
	return old
}

func (p *runtimeProviders) finishRetirement(name string, old, next *providerSupervisor) {
	if old != nil && p.drainRetiring(name, old) {
		return
	}
	if old != nil {
		if err := old.halt(); err != nil {
			if next != nil {
				next.haltBlocked.Store(true)
			}
			p.notify("provider retirement did not halt")
			return
		}
		p.mu.Lock()
		if p.retiring[name] != old {
			p.mu.Unlock()
			return
		}
		delete(p.retiring, name)
		next = p.supervisors[name]
		p.mu.Unlock()
		p.forgetRetiredReading(old, next)
		p.requestProgramReview()
	}
	p.startCurrentSupervisor(name, next)
	if old != nil && next != nil {
		p.notify("provider declaration edited")
	}
}

// drainRetiring hands a retired supervisor whose child serves open calls
// over to draining, and reports whether it did. The successor then starts
// and takes every new call, and the retired child stops when the last call
// selected from its binding ends. The callers' own deadlines bound that
// wait; a caller that hangs up ends its call.
func (p *runtimeProviders) drainRetiring(name string, old *providerSupervisor) bool {
	binding := old.file.bindingID()
	p.mu.Lock()
	await := p.awaitBindingRuns
	p.mu.Unlock()
	if await == nil || old.file.Declaration.remote() || old.liveServerChild() == nil || old.unsignedPackageImageReplaced() {
		return false
	}
	// A context that has already ended asks only whether runs are open now.
	if await(stopContext(endedStop), binding) == nil {
		return false
	}
	p.mu.Lock()
	if p.retiring[name] != old || p.closingLocked() {
		p.mu.Unlock()
		return false
	}
	delete(p.retiring, name)
	if p.draining == nil {
		p.draining = map[*providerSupervisor]bool{}
	}
	if p.drainStop == nil {
		p.drainStop = make(chan struct{})
	}
	p.draining[old] = true
	stop := p.drainStop
	next := p.supervisors[name]
	p.mu.Unlock()
	slog.Info("provider: a retired program finishes its open calls before it stops", "provider", name, "pid", old.pid(), "successor", next != nil)
	p.requestProgramReview()
	p.startCurrentSupervisor(name, next)
	if next != nil {
		p.notify("provider program drains to its successor")
	} else {
		p.notify("provider program drains with no successor")
	}
	go func() {
		//unchecked: a wait Close ended halts the child as the drained one does
		_ = await(stopContext(stop), binding)
		if err := old.halt(); err != nil {
			p.report(err)
		}
		p.mu.Lock()
		delete(p.draining, old)
		current := p.supervisors[name]
		p.mu.Unlock()
		p.forgetRetiredReading(old, current)
		p.requestProgramReview()
	}()
	return true
}

func (p *runtimeProviders) startCurrentSupervisor(name string, next *providerSupervisor) {
	if next == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.supervisors[name] == next && p.retiring[name] == nil && p.serving && !p.closingLocked() {
		next.start()
	}
}

func (p *runtimeProviders) requestProgramReview() {
	if p.programReviewChanged != nil {
		p.programReviewChanged()
	}
}

// stopContext is a context that ends when its channel closes: the
// providers' drainStop, which Close closes. It carries no deadline and no
// values.
type stopContext <-chan struct{}

func (c stopContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c stopContext) Done() <-chan struct{} { return c }

func (c stopContext) Err() error {
	select {
	case <-c:
		return context.Canceled
	default:
		return nil
	}
}

func (c stopContext) Value(any) any { return nil }

// endedStop is a closed channel: stopContext(endedStop) has already ended.
var endedStop = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()
