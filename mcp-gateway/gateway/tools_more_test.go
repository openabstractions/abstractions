package gateway

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type heldMediaPolicies struct {
	*pictureBackend
	pictureRead chan context.Context
	videoRead   chan context.Context
	picture     chan struct{}
	video       chan struct{}
}

func newHeldMediaPolicies(t *testing.T) *heldMediaPolicies {
	return &heldMediaPolicies{pictureBackend: newPictureBackend(t), pictureRead: make(chan context.Context, 4), videoRead: make(chan context.Context, 4),
		picture: make(chan struct{}, 1), video: make(chan struct{}, 1)}
}

func heldMediaPolicy(ctx context.Context, started chan context.Context, release chan struct{}) error {
	started <- ctx
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *heldMediaPolicies) ServesPictures(ctx context.Context) (bool, error) {
	return false, heldMediaPolicy(ctx, b.pictureRead, b.picture)
}

func (b *heldMediaPolicies) VideoModel(ctx context.Context) (string, string, error) {
	return "", videoNotSetUp, heldMediaPolicy(ctx, b.videoRead, b.video)
}

func toolListed(list *mcp.ListToolsResult, name string) bool {
	return slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == name })
}

func waitForToolVisibility(t *testing.T, cs *mcp.ClientSession, name string, visible bool, ready func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if toolListed(list, name) == visible && (ready == nil || ready()) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("tool %s never reached visibility %t", name, visible)
		case <-tick.C:
		}
	}
}

func TestFirstToolListAnswersWhileMediaPoliciesAreStalled(t *testing.T) {
	b := newHeldMediaPolicies(t)
	_, cs := connected(t, b, "startup-policy-client", "2026-07-28")
	if len(b.pictureRead)+len(b.videoRead) != 0 || cs.InitializeResult().ServerInfo.Name != "openabstractions-mcp" {
		t.Fatal("initialize waited for or started a media policy read")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	list, err := cs.ListTools(ctx, nil)
	cancel()
	if err != nil {
		t.Fatalf("first tools/list waited for optional policy: %v", err)
	}
	for _, name := range []string{ToolModels, ToolToolsMore, ToolImageGenerate, ToolVideoGenerate} {
		index := slices.IndexFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == name })
		if index < 0 || list.Tools[index].InputSchema == nil || list.Tools[index].Annotations == nil {
			t.Fatalf("first tools/list omitted wire metadata for %s: %+v", name, list)
		}
	}
	if toolListed(list, ToolJobSubmit) || toolListed(list, ToolSetupFit) {
		t.Fatal("the unanswered media policies leaked an undisclosed tool")
	}
	// These in-memory reads should enter their blocked backend immediately.
	const policyStartBudget = time.Second
	for name, started := range map[string]chan context.Context{"picture": b.pictureRead, "video": b.videoRead} {
		select {
		case read := <-started:
			if listing, _ := read.Value(listingReadKey{}).(bool); !listing {
				t.Fatalf("%s lookup lacks the read-only listing marker", name)
			}
		case <-time.After(policyStartBudget):
			t.Fatalf("%s policy did not start", name)
		}
	}
	b.video <- struct{}{}
	waitForToolVisibility(t, cs, ToolVideoGenerate, false, nil)
	waitForToolVisibility(t, cs, ToolImageGenerate, true, nil)
	b.picture <- struct{}{}
	waitForToolVisibility(t, cs, ToolImageGenerate, false, nil)
	if len(b.pictureRead)+len(b.videoRead) != 0 || b.awaits.Load() != 0 || b.providerEffects != 0 {
		t.Fatal("listing repeated a policy read, opened a question, or caused a provider effect")
	}
}

func TestToolListPolicyReadsEndWithTheSession(t *testing.T) {
	b := newHeldMediaPolicies(t)
	_, cs := connected(t, b, "closed-policy-client", "2026-07-28")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var reads []context.Context
	for _, started := range []chan context.Context{b.pictureRead, b.videoRead} {
		select {
		case read := <-started:
			reads = append(reads, read)
		case <-ctx.Done():
			t.Fatal("media policy did not start")
		}
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	for _, read := range reads {
		select {
		case <-read.Done():
		case <-ctx.Done():
			t.Fatal("the closed session retained a pending policy read")
		}
	}
}

// listAllTools adds every group through oa_tools_more, as an agent does,
// and answers the session's whole list.
func listAllTools(ctx context.Context, session *mcp.ClientSession) (*mcp.ListToolsResult, error) {
	tools, err := DiscloseAll(ctx, session)
	return &mcp.ListToolsResult{Tools: tools}, err
}

// A tool joins the group its name's area word names; the core, the host's
// own session tools, picture, video and the submit tool join none
// (MCPG-T1, architect ruling 27).
func TestDisclosedGroupIsTheAreaWord(t *testing.T) {
	for name, want := range map[string]string{
		"oa_inference_job_status": "inference", "oa_inference_requests": "inference", "oa_jobs_follow": "jobs",
		"oa_asks_watch": "asks", "oa_messages_watch": "messages", "oa_setup_fit": "setup", "oa_logs_follow": "logs",
		"oa_api_read": "api", "oa_models_connect": "models", "oa_applications_list": "applications", "oa_newarea_thing": "newarea",
		ToolMessagesWait: "", ToolModels: "", ToolComplete: "", ToolApplicationsDescribe: "", ToolToolsMore: "",
		ToolImageGenerate: "", ToolVideoGenerate: "", ToolJobSubmit: "", "oa_claude_session_start": "", "oa_codex_session_start": "",
		"receiver_start": "", "oa_single": "",
	} {
		if got := disclosedGroup(name); got != want {
			t.Errorf("%s joins %q, want %q", name, got, want)
		}
	}
}

// An unknown group adds nothing and names the groups; a session's added
// groups stay out of another session's list.
func TestToolsMoreUnknownGroupAndSessionLifetime(t *testing.T) {
	b := &fixtureBackend{principal: "a", ledger: &fixtureLedger{owner: map[string]string{}, state: map[string]string{}}}
	_, first := connected(t, b, "first", "2025-11-25")
	_, unknown := call[ToolsMoreOutput](t, first, ToolToolsMore, map[string]any{"group": "pictures"})
	if unknown.Outcome != "unknown_group" || len(unknown.Groups) == 0 || len(unknown.Tools) != 0 {
		t.Fatalf("unknown group: %+v", unknown)
	}
	if _, added := call[ToolsMoreOutput](t, first, ToolToolsMore, map[string]any{"group": "setup"}); added.Outcome != "added" || len(added.Tools) != 2 {
		t.Fatalf("setup group: %+v", added)
	}
	_, second := connected(t, b, "second", "2025-11-25")
	listed, err := second.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == ToolSetupFit {
			t.Fatal("a group added in one session is listed in another")
		}
	}
}
