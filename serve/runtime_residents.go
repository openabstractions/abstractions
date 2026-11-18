package main

import (
	"context"

	identity "github.com/openabstractions/abstraction-identity"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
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
	// person reports whether a caller is on the person's route, the Panel
	// window: its unload passes the keep switch and holds back new calls.
	// The elevated route and an Allow through operatorRoute join it once
	// that route is on this base.
	person func(context.Context, *identity.Peer) bool
	// subject is the caller's subject as rights names it.
	subject func(*identity.Peer) (resourceservice.Subject, error)
}

func newRuntimeResidents(book *resourceservice.Book, providers *runtimeProviders, rights *runtimeRights) *runtimeResidents {
	return &runtimeResidents{book: book, person: rights.panelWindow, subject: resourceservice.SubjectFromPeer,
		modelHosts: func() []string { return supervisedModelHosts(providers) }}
}

// Unloadable is true for OA's model host while its supervisor runs it here.
// A paired computer's hosts and stock servers come with their own unload,
// not built yet.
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
	person := r.person != nil && r.person(ctx, caller)
	programs := r.modelHosts()
	// The model host labels each lease with the model it holds; the label
	// counts only on a lease of the supervised model host's program.
	asked, kept, done := r.book.AskUnload(ctx, who, person, func(program, label string) bool {
		if label != model {
			return false
		}
		for _, host := range programs {
			if samePrograms(host, program) {
				return true
			}
		}
		return false
	})
	switch {
	case asked == 0 && len(kept) > 0:
		// Past the keep switch only the person acts; until operatorRoute
		// asks the person for another caller, that is the Panel window
		// alone.
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeForbidden, Reason: usePanel}
	case asked == 0:
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeNotLoaded}
	}
	// The requests stand past the caller's wait until the model host
	// answers or the runtime stops.
	select {
	case end := <-done:
		return unloadedChange(end)
	case <-ctx.Done():
		return rwire.ResidentChange{Outcome: rwire.ResidentOutcomeUnloading}
	}
}

// usePanel is the reason an act only the person may do reads for another
// caller until operatorRoute asks the person for it.
const usePanel = "Use the OpenAbstractions Panel for this."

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
