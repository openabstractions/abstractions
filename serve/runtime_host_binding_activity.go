package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	rights "github.com/openabstractions/abstraction-rights/go"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type hostPermitRemovalKey struct{}

type removedHostPermit struct {
	program string
	host    string
}

// hostPermitRemovals belongs to one Rights edit. BeforeRemoval stages its
// evidence under CAS. The caller uses it only after confirming the save.
type hostPermitRemovals struct {
	host    string
	removed map[removedHostPermit]struct{}
	abort   context.CancelCauseFunc
}

func withHostPermitRemovals(ctx context.Context, host string) (context.Context, *hostPermitRemovals) {
	capture := &hostPermitRemovals{host: host, removed: map[removedHostPermit]struct{}{}}
	return context.WithValue(ctx, hostPermitRemovalKey{}, capture), capture
}

func (r *runtimeRights) captureHostPermitRemovals(ctx context.Context, removed []rwire.PolicyRule) {
	capture, _ := ctx.Value(hostPermitRemovalKey{}).(*hostPermitRemovals)
	if capture == nil {
		return
	}
	for _, rule := range removed {
		host, named := strings.CutPrefix(rule.Resource, inference.ResourceHost(""))
		if !named || !inferenceHostName.MatchString(host) || capture.host != "" && capture.host != host ||
			rule.Subject.Account != r.owner || !identity.ValidSubjectProgram(rule.Subject.Program) {
			continue
		}
		capture.removed[removedHostPermit{program: rule.Subject.Program, host: host}] = struct{}{}
	}
}

const retiredHostActivity = "rights.host.removed"

func (r *runtimeRights) recordRetiredHostPermits(capture *hostPermitRemovals, report func(error)) {
	r.elevated.mu.Lock()
	sink := r.elevated.logs
	r.elevated.mu.Unlock()
	if sink == nil || len(capture.removed) == 0 {
		return
	}
	removed := slices.Collect(maps.Keys(capture.removed))
	slices.SortFunc(removed, func(a, b removedHostPermit) int {
		if order := strings.Compare(a.host, b.host); order != 0 {
			return order
		}
		return strings.Compare(a.program, b.program)
	})
	at := logstore.At(time.Now())
	for _, row := range removed {
		err := sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: at, Level: logstore.LevelInfo,
			Msg:   "A model server was removed",
			Attrs: map[string]string{"oa_event": retiredHostActivity, "program": row.program, "host": row.host}})
		if err != nil && report != nil {
			report(err)
		}
	}
}

func (r *runtimeRights) retireHostPermits(ctx context.Context, name, binding string) (*hostPermitRemovals, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ctx, capture := withHostPermitRemovals(ctx, name)
	capture.abort = cancel
	_, err := r.policy.RebindHost(ctx, name, binding, "")
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, err
	}
	return capture, nil
}

// A pre-binding decision file identifies servers only by name. While
// migration waits, remember the intersection of healthy identities across
// reads and restarts. This record can only exclude names from a fresh read.
func (r *runtimeRights) adoptCheckedHosts(ctx context.Context, current map[string]string, damaged bool, report func(error)) error {
	// Already-bound profiles finish here without touching the legacy hold.
	if err := r.policy.AdoptHostBindings(ctx, nil); !errors.Is(err, rights.ErrHostBindingUnavailable) {
		return err
	}
	path := r.path + ".host-adoption-hold"
	raw, err := os.ReadFile(path)
	if err == nil {
		var prior map[string]string
		if err := json.Unmarshal(raw, &prior); err != nil {
			// An unreadable record proves no server: every legacy Allow is asked
			// again, and the healthy servers keep working.
			prior = nil
			report(fmt.Errorf("rights: the host adoption record %s is unreadable: %w", path, err))
		}
		maps.DeleteFunc(current, func(name, id string) bool { return prior[name] != id })
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if damaged {
		if err := writeAtomically(path, current); err != nil {
			return err
		}
		return rights.ErrHostBindingUnavailable
	}
	if err := r.adoptHostPermits(ctx, current, report); err != nil {
		return err
	}
	if raw != nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			report(err)
		}
	}
	return nil
}

func (r *runtimeRights) adoptHostPermits(ctx context.Context, current map[string]string, report func(error)) error {
	ctx, capture := withHostPermitRemovals(ctx, "")
	if err := r.policy.AdoptHostBindings(ctx, current); err != nil {
		return err
	}
	r.recordRetiredHostPermits(capture, report)
	return nil
}
