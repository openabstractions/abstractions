//go:build windows

package main

import (
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// receiverWordRun is a sender with an owned source chat on the real
// registry, and an administrator-only integrations folder.
type receiverWordRun struct {
	f        *messagesObserveRun
	instance string
	machine  string
	admin    map[string]bool
	kept     map[string]applicationV3ManifestFile
	// inMachineFolder places each admin image directly in the integrations
	// folder of its name, where the registry's own verdict honours it.
	inMachineFolder bool
}

func newReceiverWordRun(t *testing.T) *receiverWordRun {
	t.Helper()
	w := newReceiverWordRunOwnVerdict(t)
	w.inMachineFolder = false
	// An image installed in the administrator-only folder of its name has
	// an honoured host; the registry's own folder rule is tested on its
	// own.
	honoured := agentHostHonoured
	agentHostHonoured = func(name string, _ applicationV3Source) bool { return w.admin[name] }
	t.Cleanup(func() { agentHostHonoured = honoured })
	return w
}

// newReceiverWordRunOwnVerdict is the run with the registry's own agent_host
// verdict: an admin image lies in the integrations folder of its name, a
// temporary folder whose administrator-only check the test answers.
func newReceiverWordRunOwnVerdict(t *testing.T) *receiverWordRun {
	t.Helper()
	machine := t.TempDir()
	root, check := oasetup.IntegrationMachineRoot, integrationMachineCheck
	oasetup.IntegrationMachineRoot = func() string { return machine }
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, integrationMachineCheck = root, check })
	f := messagesDiscoveryFixture(t)
	instance := messages1608Presence(t, f.run, f.reader.call, "", "source")
	if out, err := f.reader.InboxOpenChat(instance, "source", "", msg.ChatBinding{}); err != nil || out.Outcome != msg.OutcomeOpened {
		t.Fatal(out, err)
	}
	w := &receiverWordRun{f: f, instance: instance, machine: machine, admin: map[string]bool{}, kept: map[string]applicationV3ManifestFile{}, inMachineFolder: true}
	// The fixture registry keeps no store of manifest files: the run keeps
	// each agent's file.
	f.run.d.mu.Lock()
	f.run.d.keptManifestFile = func(name string) (applicationV3ManifestFile, bool) {
		kept, ok := w.kept[name]
		return kept, ok
	}
	f.run.d.mu.Unlock()
	return w
}

// agent registers and enrolls name with title. With a host, its image keeps
// a Panel manifest declaring that agent_host, from the administrator-only
// folder when admin is set and from an account folder otherwise.
func (w *receiverWordRun) agent(t *testing.T, name, title string, host map[string]any, admin bool) {
	t.Helper()
	var panel []byte
	if host != nil {
		host["program"] = "Programs/" + name + "/" + name + ".exe"
		host["signer"] = "authenticode-dn-sha256:" + strings.Repeat("ab", 32)
		var err error
		panel, err = json.Marshal(map[string]any{"name": name, "agent_host": host,
			"panel": map[string]any{"sections": []any{map[string]any{"id": "assistant", "title": "Assistant", "kind": "agent"}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	w.agentKeeping(t, name, title, panel, admin, true)
}

// agentKeeping registers and enrolls name with title and, with a panel,
// keeps it for the image. With read, the agent_host verdict is read as at
// Keep; without it the verdict stays unread.
func (w *receiverWordRun) agentKeeping(t *testing.T, name, title string, panel []byte, admin, read bool) {
	t.Helper()
	program := filepath.Join(t.TempDir(), name, name+".exe")
	if admin && w.inMachineFolder {
		program = filepath.Join(w.machine, name, name+".exe")
	}
	messagesDiscoveryAgentAt(t, w.f, name, title, true, program)
	if admin {
		w.admin[name] = true
	}
	if panel != nil {
		file := applicationV3ManifestFile{Panel: panel, Digest: "fixture-" + name, Source: applicationV3Source{Program: program, FileKey: "fixture:" + name}}
		d := w.f.run.d
		w.kept[name] = file
		if read {
			d.readAgentHostVerdict(name, file)
		}
	}
	if err := w.f.run.d.refreshMessageParties(w.f.run.ctx); err != nil {
		t.Fatal(err)
	}
}

// builtInPanel is the Panel manifest an integration OpenAbstractions ships
// keeps, read from its source.
func builtInPanel(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// prepare asks Prepare for word as the helper sends it, app:<word> after
// trimming, and returns its outcome and reason. No message right is set, so
// a resolved receiver answers forbidden with access:<the app it resolved
// to>.
func (w *receiverWordRun) prepare(t *testing.T, word string) (msg.Outcome, string) {
	t.Helper()
	receiver := strings.TrimSpace(word)
	if !strings.HasPrefix(receiver, "app:") {
		receiver = "app:" + receiver
	}
	out, err := w.f.reader.Prepare(w.instance, "source", msg.PrepareRequest{Receiver: receiver, Body: "the person's message"})
	if err != nil || out.SendRequest != nil {
		t.Fatal(word, out, err)
	}
	return out.Outcome, out.Reason
}

func (w *receiverWordRun) wantReaches(t *testing.T, word, app string) {
	t.Helper()
	if outcome, reason := w.prepare(t, word); outcome != msg.OutcomeForbidden || reason != "access:"+app {
		t.Fatalf("%q answered %v %s, want it to reach %s", word, outcome, reason, app)
	}
}

func (w *receiverWordRun) wantAnswer(t *testing.T, word string, outcome msg.Outcome, reason string) {
	t.Helper()
	if gotOutcome, gotReason := w.prepare(t, word); gotOutcome != outcome || gotReason != reason {
		t.Fatalf("%q answered %v %s, want %v %s", word, gotOutcome, gotReason, outcome, reason)
	}
}

func TestAWordReachesTheAgentByTitleOrProgram(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agent(t, "pixel-agent", "Pixel Pal", map[string]any{"programs": []string{"pixel.exe"}}, true)
	for _, word := range []string{"pixel pal", " PIXEL ", "pixel.exe", "app:Pixel Pal"} {
		w.wantReaches(t, word, "pixel-agent")
	}

	// A registration named claude without an agent enrollment never receives.
	messagesDiscoveryAgent(t, w.f, "claude", "Claude desktop", false)
	w.agent(t, "claude-helper", "Claude", map[string]any{"programs": []string{"claude"}}, true)
	for _, word := range []string{"claude", "Claude", "app:claude"} {
		w.wantReaches(t, word, "claude-helper")
	}

	w.agent(t, "twin-one", "Twin", nil, false)
	w.agent(t, "twin-two", "Twin", nil, false)
	w.wantAnswer(t, "Twin", msg.OutcomeConflict, "ambiguous_receiver")
	w.wantReaches(t, "app:twin-one", "twin-one")

	w.wantAnswer(t, "nobody", msg.OutcomeUnavailable, "not_found")
}

func TestAnOtherNameReachesTheAppAfterTitles(t *testing.T) {
	w := newReceiverWordRun(t)
	// An unsigned helper in the administrator-only folder: its host is
	// honoured, so its program and other names count.
	w.agent(t, "claude-helper", "Claude", map[string]any{"programs": []string{"claude"}, "other_names": []string{"Claude Code"}}, true)
	w.wantReaches(t, "claude code", "claude-helper")
	w.wantReaches(t, "claude", "claude-helper")

	// A title outside the administrator-only folder never takes an
	// honoured other name.
	w.agent(t, "code-app", "Claude Code", nil, false)
	w.wantReaches(t, "Claude Code", "claude-helper")

	w.agent(t, "helper-a", "Helper A", map[string]any{"other_names": []string{"Helper"}}, true)
	w.agent(t, "helper-b", "Helper B", map[string]any{"other_names": []string{"Helper"}}, true)
	w.wantAnswer(t, "Helper", msg.OutcomeConflict, "ambiguous_receiver")

	// An unsigned helper outside the administrator-only folder declares no
	// host, so its other name does not count.
	w.agent(t, "loose-agent", "Loose agent", map[string]any{"other_names": []string{"Loose"}}, false)
	w.wantAnswer(t, "Loose", msg.OutcomeUnavailable, "not_found")
}

func TestTheBuiltInIntegrationsAnswerToTheirWords(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agentKeeping(t, "oa-claude-integration", "Claude integration", builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), true, true)
	w.agentKeeping(t, "oa-codex-integration", "Codex integration", builtInPanel(t, privateInput(t, "..", "adopters", "codex", "manifest", "panel-manifest.json")), true, true)
	w.agentKeeping(t, "oa-opencode-integration", "OpenCode integration", builtInPanel(t, privateInput(t, "..", "adopters", "opencode", "integration", "manifest", "panel-manifest.json")), true, true)
	for word, app := range map[string]string{
		"claude": "oa-claude-integration", "Claude": "oa-claude-integration", "Claude Code": "oa-claude-integration", "app:claude": "oa-claude-integration",
		"Codex": "oa-codex-integration", "codex": "oa-codex-integration",
		"OpenCode": "oa-opencode-integration", "opencode": "oa-opencode-integration",
		"oa-claude-integration": "oa-claude-integration",
	} {
		w.wantReaches(t, word, app)
	}
}

func TestAProtectedWordStaysWithItsApp(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agentKeeping(t, "oa-claude-integration", "Claude integration", builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), true, true)
	w.agent(t, "allowed-claude", "Claude", nil, false)
	w.agent(t, "allowed-code", "Claude Code", nil, false)
	for _, word := range []string{"CLAUDE", "claude code", "Claude"} {
		w.wantReaches(t, word, "oa-claude-integration")
	}

	// An honoured receiver's title wins over a title outside the
	// administrator-only folder; two honoured ones share it.
	w.agent(t, "twin-honoured", "Twin", map[string]any{}, true)
	w.agent(t, "twin-loose", "Twin", map[string]any{}, false)
	w.wantReaches(t, "Twin", "twin-honoured")
	w.agent(t, "twin-second", "Twin", map[string]any{}, true)
	w.wantAnswer(t, "Twin", msg.OutcomeConflict, "ambiguous_receiver")
}

func TestAWordAnUnreadDeclarationHoldsIsTakenByNoTitle(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agentKeeping(t, "oa-claude-integration", "Claude integration", builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), true, false)
	w.agent(t, "allowed-claude", "Claude", nil, false)
	w.wantAnswer(t, "Claude", msg.OutcomeUnavailable, "receiver_unavailable")
}

// A new image whose registration has not committed keeps the old verdict's
// bytes apart: its declared words stay guarded and no title takes them.
func TestAWordOfAnUncommittedNewImageIsTakenByNoTitle(t *testing.T) {
	w := newReceiverWordRun(t)
	w.agentKeeping(t, "oa-claude-integration", "Claude integration", builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), true, true)
	w.agent(t, "allowed-claude", "Claude", nil, false)
	w.wantReaches(t, "claude", "oa-claude-integration")
	file := w.kept["oa-claude-integration"]
	file.Digest += "-new-image"
	w.kept["oa-claude-integration"] = file
	w.wantAnswer(t, "claude", msg.OutcomeUnavailable, "receiver_unavailable")
}

// An unenrolled desktop app titled Pixel leaves Pixel to the enrolled helper
// with that title.
func TestAnUnenrolledTitleLeavesTheWordToAnEnrolledHelper(t *testing.T) {
	w := newReceiverWordRun(t)
	messagesDiscoveryAgent(t, w.f, "pixel-desktop", "Pixel", false)
	w.agent(t, "pixel-helper", "Pixel", nil, false)
	w.wantReaches(t, "Pixel", "pixel-helper")
}

// The registry's own verdict honours a helper in the integrations folder of
// its name: the built-in Claude manifest's host program answers claude (H1)
// and its other name answers Claude Code (H2), ahead of a title outside the
// folder.
func TestAHelperInTheIntegrationsFolderAnswersToItsDeclaredWords(t *testing.T) {
	w := newReceiverWordRunOwnVerdict(t)
	w.agentKeeping(t, "oa-claude-integration", "Claude integration", builtInPanel(t, privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")), true, true)
	w.agent(t, "allowed-claude", "Claude", nil, false)
	w.agent(t, "allowed-code", "Claude Code", nil, false)
	w.wantReaches(t, "CLAUDE", "oa-claude-integration")
	w.wantReaches(t, "claude code", "oa-claude-integration")

	// The same helper outside the folder is honoured by nothing: its words
	// fall to the titles.
	w.inMachineFolder = false
	w.agent(t, "loose-helper", "Loose helper", map[string]any{"other_names": []string{"Loose"}}, true)
	w.wantAnswer(t, "Loose", msg.OutcomeUnavailable, "not_found")
}
