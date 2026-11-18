package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

// runtimeResidents serves residents@1 for this runtime's hosts. Unload of a
// model OA's model host holds asks, through the lease book and in the
// caller's own name, the model host's own leases of that model to yield.
// The model host answers when the unload's cause lets it, saves
// each conversation and stops it.
type runtimeResidents struct {
	book *resourceservice.Book
	// modelHosts are the programs of the model hosts this runtime
	// supervises and runs.
	modelHosts func() []string
	// gate is the runtime's operatorRoute. The person's unload, on the
	// elevated route or through an Allow, passes the keep switch and holds
	// back new calls; every other caller's, the Panel window's included,
	// stops at it.
	gate func() *rightsChanges
	// subject is the caller's subject as rights names it.
	subject func(*identity.Peer) (resourceservice.Subject, error)
}

func newRuntimeResidents(book *resourceservice.Book, providers *runtimeProviders, rights *runtimeRights) *runtimeResidents {
	return &runtimeResidents{book: book, subject: resourceservice.SubjectFromPeer,
		gate:       func() *rightsChanges { return rights.operatorChanges() },
		modelHosts: func() []string { return supervisedModelHosts(providers) }}
}

// Unloadable is true for the model host an installed engine package runs
// here (keyWrapHosts). A paired PC's hosts and stock servers come with
// their own unload, not built yet.
func (r *runtimeResidents) Unloadable(host string) bool {
	return host == modelHostName && len(r.modelHosts()) > 0
}

// Loadable is false: a request for a model loads it.
func (r *runtimeResidents) Loadable(string) bool { return false }

// supervisedModelHosts are the programs of the model hosts providers
// supervise.
func supervisedModelHosts(providers *runtimeProviders) []string {
	if providers == nil {
		return nil
	}
	var programs []string
	for _, s := range keyWrapHosts(providers) {
		if program := s.file.Declaration.Program; program != "" {
			programs = append(programs, program)
		}
	}
	return programs
}

func (r *runtimeResidents) Unload(ctx context.Context, caller *identity.Peer, host, model string) rwire.ResidentChange {
	if !r.Unloadable(host) {
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnsupported}
	}
	if r.book == nil {
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnavailable}
	}
	// The router never stands in for the caller: the book's request names
	// the caller's program, and the keep switch is decided for it.
	who, err := r.subject(caller)
	if err != nil {
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeForbidden}
	}
	var gate *rightsChanges
	if r.gate != nil {
		gate = r.gate()
	}
	by := rightswire.Subject{Account: who.Account, Program: who.Program}
	programs := r.modelHosts()
	// The model host labels each lease with the model it holds; the label
	// counts only on a lease of the supervised model host's program.
	match := func(program, label string) bool {
		if label != model {
			return false
		}
		for _, host := range programs {
			if identity.SameSubjectProgram(host, program) {
				return true
			}
		}
		return false
	}
	answer := func(ctx context.Context) func(int, []resourceservice.KeptHolding, <-chan resourceservice.Unloaded) (rwire.ResidentChange, []resourceservice.KeptHolding) {
		return func(asked int, kept []resourceservice.KeptHolding, done <-chan resourceservice.Unloaded) (rwire.ResidentChange, []resourceservice.KeptHolding) {
			if asked == 0 && len(kept) > 0 {
				return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeKept, Reason: "The person keeps " + gate.appWords(ctx, kept[0].Program) + "'s memory."}, kept
			}
			if asked == 0 {
				return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeNotLoaded}, nil
			}
			// The requests stand past the caller's wait until the model host
			// answers or the runtime stops.
			select {
			case end := <-done:
				return unloadedChange(end), nil
			case <-ctx.Done():
				return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnloading}, nil
			}
		}
	}
	change, kept := answer(ctx)(r.book.AskUnload(ctx, who, gate.personRoute(ctx, caller, by), match))
	if change.Outcome != rwire.ResidentOutcomeKept {
		return change
	}
	// Past the keep switch only the person acts: the caller is held for one
	// question, and Allow unloads once as the person's.
	// Not now, an expired question and no presenter read kept. The
	// question names the keepers and the size; Allow frees only that set,
	// and a set that changed meanwhile reads kept again.
	keepers, size := keptSet(kept)
	keeper := gate.appWords(ctx, kept[0].Program)
	memory := "the memory"
	if size > 0 {
		memory = "the " + sizeGB(size)
	}
	shown := func(now []resourceservice.KeptHolding) bool {
		programs, total := keptSet(now)
		return total <= size && !slices.ContainsFunc(programs, func(p string) bool {
			return !slices.ContainsFunc(keepers, func(k string) bool { return identity.SameSubjectProgram(p, k) })
		})
	}
	done, err := gate.operatorRoute(ctx, caller, by, heldAct{key: "residents.unload\x00" + host + "\x00" + model + "\x00" + strings.Join(keepers, "\x00") + "\x00" + strconv.FormatInt(size, 10),
		words:  "free " + memory + " " + model + " uses, which you keep for " + keeper,
		detail: "Frees: " + model + " on " + host + ", kept for " + keeper,
		action: routerservice.ActionResidentUnload, resource: routerservice.ResourceResidents, panelAsked: true,
		outcome: func(result any) string {
			if c, ok := result.(rwire.ResidentChange); ok && c.Outcome != rwire.ResidentOutcomeUnloaded && c.Outcome != rwire.ResidentOutcomeUnloading {
				return string(c.Outcome)
			}
			return ""
		}},
		func(ctx context.Context, _ changeRoute) any {
			allowed, _ := answer(ctx)(r.book.AskUnloadAsShown(ctx, who, match, shown))
			return allowed
		})
	switch {
	case err == nil:
		return done.(rwire.ResidentChange)
	case errors.Is(err, errHeldUnavailable) && err != errHeldUnavailable:
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnavailable, Reason: err.Error()}
	case errors.Is(err, errHeldUnavailable):
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnavailable}
	case errors.Is(err, errHeldWithdrawn):
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnavailable, Reason: err.Error()}
	case errors.Is(err, errHeldNoPresenter):
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeKept, Reason: err.Error()}
	}
	return change
}

// keptSet is the sorted programs of kept, one each, and their total bytes.
func keptSet(kept []resourceservice.KeptHolding) ([]string, int64) {
	var programs []string
	var total int64
	for _, holding := range kept {
		total += holding.Amount
		if !slices.ContainsFunc(programs, func(p string) bool { return identity.SameSubjectProgram(p, holding.Program) }) {
			programs = append(programs, holding.Program)
		}
	}
	slices.SortFunc(programs, func(a, b string) int {
		return strings.Compare(identity.NormalizeSubjectProgram(a), identity.NormalizeSubjectProgram(b))
	})
	return programs, total
}

// unloadedChange is the answer of an unload every holder answered.
func unloadedChange(end resourceservice.Unloaded) rwire.ResidentChange {
	yielded := false
	reason := ""
	for _, answer := range end.Answers {
		switch {
		case answer.Answer == resourceservice.AnswerYielded:
			yielded = true
		case reason == "":
			reason = answer.Answer
		}
	}
	if yielded {
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnloaded, Freed: end.Freed}
	}
	return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnavailable, Reason: reason}
}

// Load is not served yet: a request for the model loads it.
func (r *runtimeResidents) Load(context.Context, *identity.Peer, string, string) rwire.ResidentChange {
	return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnsupported}
}
