package main

import (
	"slices"
	"sync"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pinMoves passes each moved image pin to the runtime parts that follow
// pins. Rights calls it on its own goroutine.
type pinMoves struct {
	mu        sync.Mutex
	followers []*func(rights.Subject)
}

func (m *pinMoves) moved(subject rights.Subject, _ string) {
	m.mu.Lock()
	followers := slices.Clone(m.followers)
	m.mu.Unlock()
	for _, follow := range followers {
		(*follow)(subject)
	}
}

// follow adds f for every later pin move and returns its removal.
func (m *pinMoves) follow(f func(rights.Subject)) (remove func()) {
	entry := &f
	m.mu.Lock()
	m.followers = append(m.followers, entry)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.followers = slices.DeleteFunc(slices.Clone(m.followers), func(e *func(rights.Subject)) bool { return e == entry })
		m.mu.Unlock()
	}
}
