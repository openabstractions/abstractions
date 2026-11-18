package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolToolsMore adds a group of tools to this MCP session's list (MCPG-T1,
// architect ruling 27 of 2026-11-24).
const ToolToolsMore = "oa_tools_more"

// coreTools are listed from a session's first tools/list: the seven
// Messages tools the server instructions name, models, text inference,
// application description and oa_tools_more. The host's own session tools
// and the picture and video tools under their policy join them
// (disclosedGroup).
var coreTools = map[string]bool{
	ToolMessagesInboxOpen:        true,
	ToolMessagesInboxesList:      true,
	ToolMessagesPrepare:          true,
	ToolMessagesSend:             true,
	ToolMessagesReply:            true,
	ToolMessagesWait:             true,
	ToolMessagesRead:             true,
	"oa_messages_request_access": true,
	ToolMessagesRequestFullTools: true,
	ToolModels:                   true,
	ToolComplete:                 true,
	ToolApplicationsDescribe:     true,
	ToolToolsMore:                true,
	ToolToolsCall:                true,
	// A turn started for an action approval may call only these two, so
	// they are listed from the start.
	"oa_asks_list_action_approvals":  true,
	"oa_asks_answer_action_approval": true,
}

// CoreCatalogueCeiling is the most bytes the core's catalogue JSON may hold:
// the owner's measure of one agent host's default helper tools (30.5 KB)
// before disclosure.
const CoreCatalogueCeiling = 30500

// disclosedGroup names the group a tool joins: the area word of its name,
// oa_<area>_…. A core tool, the host's own session tool, a tool outside the
// oa_ names and the picture and video tools join none and are listed as
// before. oa_inference_job_submit joins none and is never listed.
func disclosedGroup(name string) string {
	switch {
	case coreTools[name], name == ToolImageGenerate, name == ToolVideoGenerate, name == ToolJobSubmit:
		return ""
	case strings.HasSuffix(name, "_session_start"), strings.HasSuffix(name, "_session_end"):
		return ""
	}
	area, rest, ok := strings.Cut(strings.TrimPrefix(name, "oa_"), "_")
	if !ok || !strings.HasPrefix(name, "oa_") || area == "" || rest == "" {
		return ""
	}
	return area
}

type toolsMoreInput struct {
	Group string `json:"group,omitempty" jsonschema:"a group name; omit it to list the groups"`
}

// toolsMoreTool is one tool as tools/list describes it.
type toolsMoreTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"inputSchema"`
}

type toolsMoreGroup struct {
	Group string   `json:"group"`
	Tools []string `json:"tools"`
	// Listed says the group is on this session's list.
	Listed bool `json:"listed"`
}

type ToolsMoreOutput struct {
	// Outcome is added, listed (the group was already on the list), groups
	// (no group was named) or unknown_group.
	Outcome string           `json:"outcome"`
	Group   string           `json:"group,omitempty"`
	Tools   []toolsMoreTool  `json:"tools,omitempty"`
	Groups  []toolsMoreGroup `json:"groups,omitempty"`
	Message string           `json:"message,omitempty"`
}

const toolsMoreDescription = "Add a group of OpenAbstractions tools to this chat's tool list; the result gives each added tool's description and input schema. Every tool can be called by its name, listed or not. Omit group to list the groups and their tools."

// disclosure keeps each MCP session's listed set: the core, the tools a
// policy lists, and the groups oa_tools_more added. It lasts for the
// session; a new session starts with the core.
type disclosure struct {
	pictures       picturesBackend
	servesPictures bool
	videos         videoModelBackend
	servesVideos   bool
	sessions       sync.Map

	server *mcp.Server
	tool   *mcp.Tool

	hostMu sync.Mutex
	host   map[string]bool
	// direct are the tools DirectOnly keeps out of oa_tools_call.
	direct map[string]bool
	// registered are the tools the server held at its last tools/list.
	registered map[string]bool
}

// disclosures finds a server's disclosure for its host composition.
var disclosures sync.Map

// ListHostTool keeps a tool listed in every session of s: a host adapter
// that reaches OA only through the host's own tool list names the tools it
// calls (the host's own session tools, ruling 27), as a host extension that
// calls an MCP tool its host resolves through tools/list. The tool stays a
// member of its group.
func ListHostTool(s *mcp.Server, names ...string) {
	value, ok := disclosures.Load(s)
	if !ok {
		return
	}
	d := value.(*disclosure)
	d.hostMu.Lock()
	defer d.hostMu.Unlock()
	for _, name := range names {
		d.host[name] = true
	}
}

func (d *disclosure) hostTool(name string) bool {
	d.hostMu.Lock()
	defer d.hostMu.Unlock()
	return d.host[name]
}

type toolSession struct {
	policyReads sync.Once
	lifetime    context.Context
	openHandles openHandles

	mu     sync.Mutex
	hidden map[string]bool
	added  map[string]bool
	// shown are the tools the session's last tools/list answer held.
	shown map[string]bool
}

func newDisclosure(backend Backend) *disclosure {
	d := &disclosure{host: map[string]bool{}}
	d.pictures, d.servesPictures = backend.(picturesBackend)
	d.videos, d.servesVideos = backend.(videoModelBackend)
	return d
}

func (d *disclosure) session(session mcp.Session) *toolSession {
	if state, ok := d.sessions.Load(session); ok {
		return state.(*toolSession)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	state, loaded := d.sessions.LoadOrStore(session, &toolSession{lifetime: lifetime, hidden: map[string]bool{}, added: map[string]bool{}})
	if loaded {
		cancel()
	} else if server, ok := session.(*mcp.ServerSession); ok {
		go func() {
			_ = server.Wait()
			cancel()
			d.sessions.Delete(session)
		}()
	} else {
		cancel()
	}
	return state.(*toolSession)
}

// Read the quiet media policies once. While a read has no answer the
// catalogue uses its existing fail-open listing. Each answer can shape a
// later tools/list without waiting for the other media policy.
func (d *disclosure) startMediaPolicyReads(ctx context.Context, state *toolSession) {
	state.policyReads.Do(func() {
		deadline := time.Now().Add(5 * time.Second)
		if request, ok := ctx.Deadline(); ok && request.Before(deadline) {
			deadline = request
		}
		// The first list can finish while these reads are in flight. The
		// session owns their cancellation after that response.
		listing := context.WithValue(context.WithoutCancel(ctx), listingReadKey{}, true)
		if d.servesPictures {
			go state.readMediaPolicy(listing, deadline, ToolImageGenerate, func(read context.Context) bool {
				served, err := d.pictures.ServesPictures(read)
				return err == nil && !served
			})
		}
		if d.servesVideos {
			go state.readMediaPolicy(listing, deadline, ToolVideoGenerate, func(read context.Context) bool {
				_, refusal, err := d.videos.VideoModel(read)
				return err == nil && refusal != ""
			})
		}
	})
}

func (s *toolSession) readMediaPolicy(ctx context.Context, deadline time.Time, name string, hidden func(context.Context) bool) {
	// The request guard cannot recover a panic in a detached read. A failed
	// read retains the unanswered listing and leaves the connection usable.
	defer func() {
		if recover() != nil {
			log.Printf("gateway: optional policy read failed for %s", name)
		}
	}()
	read, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stop := context.AfterFunc(s.lifetime, cancel)
	defer stop()
	if s.lifetime.Err() != nil || read.Err() != nil || !hidden(read) || read.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hidden[name] = true
}

func (s *toolSession) listed(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name == ToolJobSubmit || s.hidden[name] {
		return false
	}
	group := disclosedGroup(name)
	return group == "" || s.added[group]
}

// groups names each group of tools by its area word, with its tools in
// name order. A new tool joins its group by its name.
func groups(tools []*mcp.Tool) (map[string][]*mcp.Tool, []string) {
	members := map[string][]*mcp.Tool{}
	for _, tool := range tools {
		if group := disclosedGroup(tool.Name); group != "" {
			members[group] = append(members[group], tool)
		}
	}
	names := make([]string, 0, len(members))
	for group, tools := range members {
		sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		names = append(names, group)
	}
	sort.Strings(names)
	return members, names
}

type toolsMoreListKey struct{}

// middleware shapes tools/list for the session and hands oa_tools_more the
// session's full tool list.
func (d *disclosure) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		if method == "tools/call" {
			if params, ok := request.GetParams().(*mcp.CallToolParamsRaw); ok && params.Name == ToolToolsMore {
				if session, ok := request.GetSession().(*mcp.ServerSession); ok {
					full, err := fullToolList(ctx, next, session)
					if err != nil {
						return nil, err
					}
					ctx = context.WithValue(ctx, toolsMoreListKey{}, full)
				}
			}
			return next(ctx, method, request)
		}
		result, err := next(ctx, method, request)
		listed, isList := result.(*mcp.ListToolsResult)
		if method != "tools/list" || err != nil || !isList {
			return result, err
		}
		held := make(map[string]bool, len(listed.Tools))
		for _, tool := range listed.Tools {
			held[tool.Name] = true
		}
		d.hostMu.Lock()
		d.registered = held
		d.hostMu.Unlock()
		state := d.session(request.GetSession())
		_, names := groups(listed.Tools)
		copy := *listed
		copy.Tools = nil
		for _, tool := range listed.Tools {
			if !d.hostTool(tool.Name) && !state.listed(tool.Name) {
				continue
			}
			if tool.Name == ToolToolsMore && len(names) != 0 {
				described := *tool
				described.Description = toolsMoreDescription + " Groups: " + strings.Join(names, ", ") + "."
				tool = &described
			}
			copy.Tools = append(copy.Tools, tool)
		}
		state.mu.Lock()
		if params, ok := request.GetParams().(*mcp.ListToolsParams); !ok || params == nil || params.Cursor == "" || state.shown == nil {
			state.shown = map[string]bool{}
		}
		for _, tool := range copy.Tools {
			state.shown[tool.Name] = true
		}
		state.mu.Unlock()
		d.startMediaPolicyReads(ctx, state)
		return &copy, nil
	}
}

// fullToolList is every tool the server holds, read through the inner
// tools/list.
func fullToolList(ctx context.Context, next mcp.MethodHandler, session *mcp.ServerSession) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for range 64 {
		result, err := next(ctx, "tools/list", &mcp.ListToolsRequest{Session: session, Params: params})
		if err != nil {
			return nil, err
		}
		page, ok := result.(*mcp.ListToolsResult)
		if !ok {
			return nil, errors.New("gateway: tools/list answered no tool list")
		}
		tools = append(tools, page.Tools...)
		if page.NextCursor == "" {
			return tools, nil
		}
		params = &mcp.ListToolsParams{Cursor: page.NextCursor}
	}
	return nil, errors.New("gateway: tools/list did not end")
}

func (d *disclosure) addTool(s *mcp.Server) {
	d.server = s
	disclosures.Store(s, d)
	d.tool = &mcp.Tool{Name: ToolToolsMore, Description: toolsMoreDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: boolp(false)}}
	mcp.AddTool(s, d.tool, d.call)
}

func (d *disclosure) call(ctx context.Context, request *mcp.CallToolRequest, in toolsMoreInput) (*mcp.CallToolResult, ToolsMoreOutput, error) {
	full, _ := ctx.Value(toolsMoreListKey{}).([]*mcp.Tool)
	state := d.session(request.Session)
	members, names := groups(full)
	listing := func() []toolsMoreGroup {
		out := make([]toolsMoreGroup, 0, len(names))
		state.mu.Lock()
		defer state.mu.Unlock()
		for _, group := range names {
			entry := toolsMoreGroup{Group: group, Listed: state.added[group]}
			for _, tool := range members[group] {
				entry.Tools = append(entry.Tools, tool.Name)
			}
			out = append(out, entry)
		}
		return out
	}
	group := strings.TrimSpace(in.Group)
	if group == "" {
		return nil, ToolsMoreOutput{Outcome: "groups", Groups: listing()}, nil
	}
	if !slices.Contains(names, group) {
		return nil, ToolsMoreOutput{Outcome: "unknown_group", Group: group, Groups: listing(),
			Message: "There is no group " + group + "; the groups are " + strings.Join(names, ", ") + "."}, nil
	}
	state.mu.Lock()
	already := state.added[group]
	state.added[group] = true
	state.mu.Unlock()
	out := ToolsMoreOutput{Outcome: "added", Group: group, Message: toolsMorePointer}
	if already {
		out.Outcome = "listed"
	}
	for _, tool := range members[group] {
		out.Tools = append(out.Tools, toolsMoreTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	if !already {
		// The SDK sends notifications/tools/list_changed when a tool is
		// added; adding this same tool again sends it to every session, and
		// each reads its own list.
		mcp.AddTool(d.server, d.tool, d.call)
	}
	return nil, out, nil
}

// DiscloseAll adds every group to a client session's list through
// oa_tools_more and returns the session's whole tool list. Catalogue
// producers, journeys and inventory checks read the full set this way.
func DiscloseAll(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsMore, Arguments: map[string]any{}})
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []toolsMoreGroup `json:"groups"`
	}
	raw, err := json.Marshal(listed.StructuredContent)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	for _, group := range out.Groups {
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsMore, Arguments: map[string]any{"group": group.Group}}); err != nil {
			return nil, err
		}
	}
	var tools []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for range 64 {
		page, err := session.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		tools = append(tools, page.Tools...)
		if page.NextCursor == "" {
			return tools, nil
		}
		params = &mcp.ListToolsParams{Cursor: page.NextCursor}
	}
	return nil, errors.New("gateway: tools/list did not end")
}
