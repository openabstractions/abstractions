//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// agentHelperProcess is an agent's helper running from its installed file:
// a copy of the test binary carrying the helper's two documents, which
// talks to the runtime through applications@3, the presence service and
// messages.
type agentHelperProcess struct {
	program  string
	register *applications.ApplicationsClient
	presence *wire.ApplicationsClient
	messages *msg.MessagesClient
}

// serveAgentHelpers serves run's directory on a listener with applications@3
// and a message store, as the runtime serves its helpers.
func serveAgentHelpers(t *testing.T, run *unsignedRun) string {
	t.Helper()
	store, err := openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, _ := openChatServe(t, "", run.d, store, run.f.a.rights, func(h *applicationsHost) {
		h.v3 = &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	})
	return endpoint
}

// placeAgentHelper writes helper's runnable image and panel document at its
// installed place below root; suffix, when given, makes the bytes of a new
// release.
func placeAgentHelper(t *testing.T, root, helper, suffix string) string {
	t.Helper()
	folder := filepath.Join(root, helper)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, helper+".exe")
	panel := writeAgentHelperImage(t, helper, program, suffix)
	if err := os.WriteFile(filepath.Join(folder, helper+".panel-manifest.json"), panel, 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

// writeAgentHelperImage writes helper's runnable image at path in one write,
// as a package writes its file, and returns the helper's panel document.
func writeAgentHelperImage(t *testing.T, helper, path, suffix string) []byte {
	t.Helper()
	source := integrationUpdateSources(t)[helper]
	raw, err := os.ReadFile(filepath.Join(source, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.ReadFile(filepath.Join(source, "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(t.TempDir(), helper+".exe")
	writeRunnableImage(t, build, raw, panel)
	data, err := os.ReadFile(build)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, suffix...), 0o700); err != nil {
		t.Fatal(err)
	}
	return panel
}

// startAgentHelper starts a process from the file at program.
func startAgentHelper(t *testing.T, endpoint, program string) *agentHelperProcess {
	t.Helper()
	bridge := messagesReceiverBridge(t, program, endpoint)
	return &agentHelperProcess{program: program, register: applications.NewApplicationsClient(bridge),
		presence: wire.NewApplicationsClient(bridge), messages: msg.NewMessagesClient(bridge)}
}

// registerSelf is the helper's own applications@3 Register of its file.
func (p *agentHelperProcess) registerSelf(t *testing.T) applications.Change {
	t.Helper()
	change, err := p.register.Register(applications.RegisterRequest{Program: p.program})
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// announce is the helper's presence for name with chat.
func (p *agentHelperProcess) announce(t *testing.T, name, chat string) wire.ApplicationChange {
	t.Helper()
	change, err := p.presence.Announce(wire.ApplicationPresence{Application: name, LeaseMs: 60000,
		Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: chat}}})
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// holdChat announces name with chat and opens its inbox.
func (p *agentHelperProcess) holdChat(t *testing.T, name, chat string) string {
	t.Helper()
	change := p.announce(t, name, chat)
	if change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("%s's helper did not announce: %+v", name, change)
	}
	opened, err := p.messages.InboxOpen(change.Instance, chat, "")
	if err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatalf("%s's helper did not open its chat: %+v %v", name, opened, err)
	}
	return change.Instance
}

// replaceAgentHelper replaces the running helper's file as an integration
// package does: the new image is written beside it, the running file is
// moved aside and the new one is renamed into its place.
func replaceAgentHelper(t *testing.T, root, helper, suffix string) {
	t.Helper()
	program := filepath.Join(root, helper, helper+".exe")
	writeAgentHelperImage(t, helper, program+".new", suffix)
	if err := movedHelperRename(t, program, program+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, program+".new", program); err != nil {
		t.Fatal(err)
	}
}
