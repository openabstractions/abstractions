package main

import (
	"context"
	"log"
	"os"
	"sync"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// chatKeepCarry is one app's carry of its kept chats in a runtime's life.
// passedOver holds each file the carry could not read and its state then;
// when one of them changes, the carry runs again.
type chatKeepCarry struct {
	mu         sync.Mutex
	done       bool
	passedOver map[string]chatCarryFileState
}

// chatCarryFileState is a file's size and time, or its absence.
type chatCarryFileState struct {
	size, modified int64
	absent         bool
}

func chatCarryFileStateOf(path string) chatCarryFileState {
	info, err := os.Stat(path)
	if err != nil {
		return chatCarryFileState{absent: true}
	}
	return chatCarryFileState{size: info.Size(), modified: info.ModTime().UnixNano()}
}

// currentLocked reports whether the carry is done and no file it passed over
// has changed since. The caller holds c.mu.
func (c *chatKeepCarry) currentLocked() bool {
	if !c.done {
		return false
	}
	for path, state := range c.passedOver {
		if chatCarryFileStateOf(path) != state {
			c.done = false
			return false
		}
	}
	return true
}

// carryKeptChats runs, once per app, program and Keep identity in a
// runtime's life, the carry of every retained chat whose receipt names the
// app's current Keep identity to the app's current program. Readers of the
// app's chats wait for it. A file the carry could not read leaves the chats
// it holds in place, and the carry runs again once that file changes. A
// carry that cannot list the store answers its cause and runs again at the
// next read.
func (d *applicationDirectory) carryKeptChats(ctx context.Context, name, program, keptIdentity string, registered map[string]bool) error {
	if d.chatKeepCarry == nil || program == "" || keptIdentity == "" {
		return nil
	}
	v, _ := d.chatKeepCarried.LoadOrStore(name+"\x00"+program+"\x00"+keptIdentity, &chatKeepCarry{})
	once := v.(*chatKeepCarry)
	once.mu.Lock()
	defer once.mu.Unlock()
	if once.currentLocked() {
		return nil
	}
	passedOver, err := d.chatKeepCarry(ctx, d.owner, program, keptIdentity, func(p string) bool { return registered[p] })
	if err != nil {
		log.Printf("applications: %s's kept chats wait for the next read: %v", name, err)
		return err
	}
	once.passedOver = map[string]chatCarryFileState{}
	for _, path := range passedOver {
		once.passedOver[path] = chatCarryFileStateOf(path)
	}
	once.done = true
	return nil
}

// chatKeepCarryDue reports whether app name at program still needs its
// kept-chats carry in this runtime's life.
func (d *applicationDirectory) chatKeepCarryDue(name, program, keptIdentity string) bool {
	if d.chatKeepCarry == nil || program == "" || keptIdentity == "" {
		return false
	}
	v, ok := d.chatKeepCarried.Load(name + "\x00" + program + "\x00" + keptIdentity)
	if !ok {
		return true
	}
	once := v.(*chatKeepCarry)
	once.mu.Lock()
	defer once.mu.Unlock()
	return !once.currentLocked()
}

// registeredProgramsLocked is the set of programs the registry names for any
// app, legacy entries included. The caller holds the directory lock.
func (d *applicationDirectory) registeredProgramsLocked(legacy map[string]wire.ApplicationDescriptor) map[string]bool {
	out := map[string]bool{}
	add := func(program string) {
		if program != "" {
			out[identity.NormalizeSubjectProgram(program)] = true
		}
	}
	for _, v := range legacy {
		add(v.Program)
	}
	if d.v3 != nil {
		for _, f := range d.v3.files {
			add(f.Source.Program)
		}
	}
	return out
}
