package agentconn

import (
	"context"
	"encoding/json"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// MCPG-T1 and architect ruling 27 (2026-11-24): the real Claude helper main,
// in its own process on a test home with an isolated runtime endpoint, lists
// the core, keeps its catalogue under the owner's ceiling, adds a group
// through oa_tools_more with the added tools' schemas and a
// tools/list_changed notification, and answers a tool it does not list.
func TestToolDisclosureOnTheRealHelper(t *testing.T) {
	image := helperImage(t, "oa-claude-integration")
	for i, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "state")
			if err := privatedir.Ensure(state); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(image, "--state-dir", state)
			cmd.Env = append(os.Environ(), "OA_AGENT_HELPER_PROCESS_FIXTURE=1", "CLAUDE_CODE_SESSION_ID=local_disclosure",
				fmt.Sprintf(`ABSTRACTION_RUNTIME_ENDPOINT=\\.\pipe\oa-disclosure-%d-%d-absent`, os.Getpid(), i))
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = io.Discard
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = stdin.Close()
				done := make(chan struct{})
				go func() { _ = cmd.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(20 * time.Second):
					_ = cmd.Process.Kill()
					<-done
				}
			})
			changed := make(chan struct{}, 8)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "disclosure-host", Version: "1"}, &mcp.ClientOptions{
				ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
					select {
					case changed <- struct{}{}:
					default:
					}
				}})
			session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, &mcp.ClientSessionOptions{ProtocolVersion: version})
			if err != nil {
				t.Fatal("initialize", err)
			}
			defer session.Close()

			core, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range core.Tools {
				names = append(names, tool.Name)
			}
			slices.Sort(names)
			// No runtime answers the policy reads, so picture and video are
			// listed (a read that gets no answer lists the tool).
			// The Mod's parked background watch is offered to unsigned
			// helpers too (1dfd518c0d).
			want := []string{"oa_applications_describe", claudeSessionEndTool, claudeSessionStartTool, modBackgroundWatchTool, "oa_image_generate",
				"oa_inference_complete", "oa_messages_inbox_open", "oa_messages_inboxes_list", "oa_messages_prepare", gateway.ToolMessagesRead,
				"oa_messages_reply", "oa_messages_request_access", gateway.ToolMessagesRequestFullTools, "oa_messages_send", "oa_messages_wait", gateway.ToolMessagesWatch, "oa_models_list",
				gateway.ToolToolsCall, gateway.ToolToolsMore, "oa_video_generate"}
			slices.Sort(want)
			if !slices.Equal(names, want) {
				t.Fatalf("core = %v\nwant %v", names, want)
			}
			// The core's catalogue is its public tools, as the agent
			// catalogue projects them: the Mod's own session and receiving
			// tools stay out of it. Picture and video count, as listed here.
			var public []*mcp.Tool
			for _, tool := range core.Tools {
				switch tool.Name {
				case claudeSessionStartTool, claudeSessionEndTool, gateway.ToolMessagesWatch:
				default:
					public = append(public, tool)
				}
			}
			catalogue, err := json.Marshal(public)
			if err != nil {
				t.Fatal(err)
			}
			whole, _ := json.Marshal(core.Tools)
			t.Logf("core catalogue: %d public tools, %d bytes (ceiling %d); %d bytes with the host's own tools", len(public), len(catalogue), gateway.CoreCatalogueCeiling, len(whole))
			if len(catalogue) > gateway.CoreCatalogueCeiling {
				t.Fatalf("core catalogue is %d bytes, over the %d-byte ceiling", len(catalogue), gateway.CoreCatalogueCeiling)
			}

			// With no group, oa_tools_more lists the groups and adds nothing.
			listedGroups := toolsMore(ctx, t, session, map[string]any{})
			var groups []string
			for _, group := range listedGroups.Groups {
				groups = append(groups, group.Group)
				if group.Listed || len(group.Tools) == 0 {
					t.Fatalf("group %+v", group)
				}
			}
			if want := []string{"api", "applications", "asks", "claude", "inference", "jobs", "logs", "messages", "models"}; listedGroups.Outcome != "groups" || !slices.Equal(groups, want) {
				t.Fatalf("groups = %s %v, want %v", listedGroups.Outcome, groups, want)
			}
			select {
			case <-changed:
				t.Fatal("listing the groups changed the tool list")
			case <-time.After(200 * time.Millisecond):
			}

			// A group: its tools' schemas in the result, and list_changed.
			added := toolsMore(ctx, t, session, map[string]any{"group": "inference"})
			var addedNames []string
			for _, tool := range added.Tools {
				addedNames = append(addedNames, tool.Name)
				if tool.Description == "" || tool.InputSchema == nil {
					t.Fatalf("added tool without its schema: %+v", tool)
				}
			}
			if added.Outcome != "added" || !slices.Equal(addedNames, []string{"oa_inference_job_cancel", "oa_inference_job_diagnose", "oa_inference_job_status"}) {
				t.Fatalf("inference group = %s %v", added.Outcome, addedNames)
			}
			select {
			case <-changed:
			case <-time.After(10 * time.Second):
				t.Fatal("no notifications/tools/list_changed")
			}
			relisted, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(relisted.Tools) != len(core.Tools)+3 || !slices.ContainsFunc(relisted.Tools, func(tool *mcp.Tool) bool { return tool.Name == "oa_inference_job_status" }) ||
				slices.ContainsFunc(relisted.Tools, func(tool *mcp.Tool) bool { return tool.Name == "oa_inference_job_submit" }) {
				t.Fatal("the list after adding inference", len(relisted.Tools))
			}
			if again := toolsMore(ctx, t, session, map[string]any{"group": "inference"}); again.Outcome != "listed" || len(again.Tools) != 3 {
				t.Fatalf("adding inference again = %+v", again)
			}

			// A tool still unlisted answers by its name. With no runtime it
			// answers the typed connecting refusal every native tool gives.
			out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "oa_asks_list_answerable", Arguments: map[string]any{}})
			if err != nil {
				t.Fatal("unlisted tool", err)
			}
			raw, _ := json.Marshal(out)
			if !strings.Contains(string(raw), chatpresence.Connecting) || strings.Contains(strings.ToLower(string(raw)), "unknown tool") {
				t.Fatalf("unlisted tool answered %s", raw)
			}
		})
	}
}

func toolsMore(ctx context.Context, t *testing.T, session *mcp.ClientSession, args map[string]any) gateway.ToolsMoreOutput {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolToolsMore, Arguments: args})
	if err != nil || result.IsError {
		t.Fatal(gateway.ToolToolsMore, result, err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out gateway.ToolsMoreOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
