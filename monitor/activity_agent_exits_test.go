package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type activityExitImage struct {
	changed        bool
	checks, closed int
}

func TestActivityAgentExitScriptSelectionAndPagination(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	script, _ := json.Marshal(agentExitActivityScript)
	fixture := `const assert=require('node:assert/strict'),vm=require('node:vm');
const elements=new Map(),pending=[];
function element(){return {value:'',hidden:false,children:[],textContent:'',append(x){this.children.push(x)},replaceChildren(...v){this.children=v},querySelector(){return this}}}
function el(id){if(!elements.has(id))elements.set(id,element());return elements.get(id)}
const context={el,document:{createElement:element},URLSearchParams,Date,call:url=>new Promise(resolve=>pending.push({url,resolve})),oaSetStatus:(id,state,text)=>{el(id).textContent=text;el(id).state=state},oaLocalTime:x=>x};
vm.createContext(context);vm.runInContext(SCRIPT,context);
const read=()=>vm.runInContext('readAgentExits()',context);
const more=()=>el('agent-exit-more').onclick();
const show=()=>el('agent-exit-table').children.map(row=>row.children.slice(1).map(cell=>cell.textContent));
const answer=async(suffix,page)=>{for(let i=0;i<20&&!pending.length;i++)await new Promise(r=>setImmediate(r));const entry=pending.shift();assert(entry.url.endsWith(suffix),entry.url);entry.resolve(page)};
const page=(events,next='')=>({outcome:'page',events,next,complete:!next});
(async()=>{
 const combined=read();
 await answer('/activity/agent-exit-agents',{agents:[{name:'claude',title:'Claude'},{name:'codex',title:'Codex'},{name:'claude',title:'Twice'}]});
 assert.deepEqual(el('agent-exit-agent').children.map(o=>[o.value,o.textContent]),[['claude','Claude'],['codex','Codex']]);
 await answer('agent=claude&cursor=',page([{at:1,outcome:'one'}],'claude-sealed'));
 await answer('agent=codex&cursor=',page([{at:2,outcome:'two'}],'codex-sealed'));
 await combined;
 assert.deepEqual(show(),[['Codex','two'],['Claude','one']]);
 const next=more();
 await answer('agent=claude&cursor=claude-sealed',page([{at:3,outcome:'three'}]));
 await answer('agent=codex&cursor=codex-sealed',page([{at:4,outcome:'four'}]));
 await next;
 assert.deepEqual(show(),[['Codex','four'],['Claude','three'],['Codex','two'],['Claude','one']]);
 assert.equal(el('agent-exit-more').hidden,true);

 const stale=read();
 el('agent-exit-agent').value='codex';
 const selected=el('agent-exit-agent').onchange();
 await answer('agent=claude&cursor=',page([{at:5,outcome:'stale'}]));
 await answer('agent=codex&cursor=',page([{at:6,outcome:'also stale'}]));
 await answer('agent=codex&cursor=',page([], 'codex-next'));
 await Promise.all([stale,selected]);
 assert.deepEqual(show(),[]);
 assert.equal(el('agent-exit-more').hidden,false);
 const later=more();
 await answer('agent=codex&cursor=codex-next',{outcome:'not_permitted'});
 await later;
 assert.match(el('agent-exit-status').textContent,/Permission/);
 assert.equal(el('agent-exit-more').hidden,true);

 el('agent-exit-agent').value='all';
 const partial=read();
 await answer('agent=claude&cursor=',{outcome:'not_permitted'});
 await answer('agent=codex&cursor=',page([{at:2,outcome:'readable Codex'}]));
 await partial;
 assert.deepEqual(show(),[['Codex','readable Codex']]);
 assert.equal(el('agent-exit-status').textContent,'Some agent runs could not be read.');
})().catch(e=>{console.error(e);process.exitCode=1});`
	fixture = strings.Replace(fixture, "SCRIPT", string(script), 1)
	if out, err := exec.Command(node, "-e", fixture).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func TestActivityAgentExitAllFollowsSeparateEnrolledPrograms(t *testing.T) {
	oldHold := activityAgentHold
	t.Cleanup(func() { activityAgentHold = oldHold })
	claude, codex, opencode := &activityExitImage{}, &activityExitImage{}, &activityExitImage{}
	activityAgentHold = func(_ context.Context, party setup.AgentParty) (activityAgentImage, error) {
		switch party {
		case setup.AgentParty("claude"):
			return claude, nil
		case setup.AgentParty("codex"):
			return codex, nil
		case setup.AgentParty("opencode"):
			return opencode, nil
		default:
			t.Fatalf("unexpected agent %q", party)
			return nil, errors.New("unexpected agent")
		}
	}
	sources := agentExitActivitySources(context.Background(), "all")
	if len(sources) != 3 || sources[0].name != "exits:claude" || sources[1].name != "exits:codex" || sources[2].name != "exits:opencode" {
		t.Fatalf("all-agent sources: %+v", sources)
	}
	if claude.closed != 1 || codex.closed != 1 || opencode.closed != 1 {
		t.Fatalf("enrolled programs released: Claude %d Codex %d OpenCode %d", claude.closed, codex.closed, opencode.closed)
	}
	sources = agentExitActivitySources(context.Background(), "claude")
	if len(sources) != 1 || sources[0].name != "exits:claude" || codex.closed != 1 {
		t.Fatalf("Claude-only sources: %+v, Codex releases: %d", sources, codex.closed)
	}
}

func (i *activityExitImage) Program() string { return "kept-helper" }
func (i *activityExitImage) Check(context.Context) error {
	i.checks++
	if i.changed {
		return errors.New("enrollment changed")
	}
	return nil
}
func (i *activityExitImage) Close() error { i.closed++; return nil }

type activityExitReader struct {
	t      *testing.T
	page   wire.ApplicationLogPage
	image  *activityExitImage
	change bool
	calls  int
}

func (f *activityExitReader) Read(target wire.ApplicationLogTarget, cursor string, records, bytes int64) (wire.ApplicationLogPage, error) {
	f.calls++
	if target.Selection != wire.ApplicationLogSelectionOneApp || target.Program != "kept-helper" || records != 64 || bytes != 65536 || cursor != strings.Repeat("c", 1024) {
		f.t.Fatal(target, cursor, records, bytes)
	}
	if f.change {
		f.image.changed = true
	}
	return f.page, nil
}
func TestActivityAgentExitsScopedKeptSelectionAndRefusals(t *testing.T) {
	oldHold, oldReader := activityAgentHold, activityAgentReader
	t.Cleanup(func() { activityAgentHold, activityAgentReader = oldHold, oldReader })
	for _, mode := range []string{"page", "not_permitted", "changed", "not_kept", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			image := &activityExitImage{}
			reader := &activityExitReader{t: t, image: image, page: wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, AtEnd: true}, change: mode == "changed"}
			if mode == "not_permitted" {
				reader.page.Outcome = wire.HistoryPageOutcomeNotPermitted
			}
			held := 0
			activityAgentHold = func(_ context.Context, party setup.AgentParty) (activityAgentImage, error) {
				held++
				if party != setup.AgentParty("claude") {
					t.Fatal(party)
				}
				if mode == "not_kept" {
					return nil, errors.New("not kept")
				}
				return image, nil
			}
			activityAgentReader = func(context.Context) (activityAgentHistory, error) { return reader, nil }
			agent := "claude"
			if mode == "invalid" {
				agent = "all_apps"
			}
			response := httptest.NewRecorder()
			(&servicePanel{}).activityAgentExits(response, httptest.NewRequest("GET", "/activity/agent-exits?agent="+agent+"&cursor="+strings.Repeat("c", 1024), nil))
			if mode == "invalid" {
				if held != 0 || reader.calls != 0 || response.Code != 400 {
					t.Fatal(held, reader.calls, response.Code)
				}
				return
			}
			if mode == "not_kept" {
				if reader.calls != 0 {
					t.Fatal("read unkept image")
				}
				return
			}
			if image.closed != 1 {
				t.Fatal("image leaked")
			}
			if mode == "changed" {
				if response.Code == 200 {
					t.Fatal("changed enrollment returned results")
				}
				return
			}
			var page activityPage
			if json.Unmarshal(response.Body.Bytes(), &page) != nil || page.Outcome != mode || reader.calls != 1 || image.checks != 2 {
				t.Fatal(response.Body.String(), reader.calls, image.checks)
			}
		})
	}
}

func TestActivityAgentExitPrivacyProjection(t *testing.T) {
	metadata := `{"schema":"oa.agent.exit@1","provenance":"program_reported","vendor_status":"success","exit_code":0,"duration_ms":2,"stdout_bytes":3,"stderr_bytes":4,"usage":{"input_tokens":5,"output_tokens":6,"secret":7},"estimated_cost_usd":"0.1","truncated":true,"result":"private answer","prompt":"private prompt","tool":"private tool"}`
	record := wire.Record{Time: "2026-10-29T00:00:00Z", Msg: "private message", Attrs: map[string]string{"oa_event": "agent.start.exit", "exit_metadata": metadata, "secret": "private auth"}}
	event, ok := activityAgentExit(record)
	if !ok {
		t.Fatal("valid capture omitted")
	}
	shown := event.What + event.Result
	for _, secret := range []string{"private", "secret", "prompt", "tool", "auth"} {
		if strings.Contains(shown, secret) {
			t.Fatal("private value displayed", shown)
		}
	}
	for _, want := range []string{"Finished; exit 0", "input tokens 5", "output tokens 6", "estimated USD 0.100000", "output truncated"} {
		if !strings.Contains(shown, want) {
			t.Fatal(want, shown)
		}
	}
	record.Attrs["exit_metadata"] = strings.Replace(metadata, `"success"`, `"error_max_turns"`, 1)
	event, ok = activityAgentExit(record)
	if !ok || !strings.HasPrefix(event.Result, "Stopped at its turn limit; ") {
		t.Fatalf("unexpected turn limit result: %+v", event)
	}
	for _, bad := range []string{strings.Replace(metadata, "success", "private status", 1), strings.Replace(metadata, "oa.agent.exit@1", "unknown", 1), strings.Replace(metadata, `"duration_ms":2`, `"duration_ms":-1`, 1), strings.Replace(metadata, `"duration_ms":2`, `"duration_ms":9007199254740993`, 1)} {
		record.Attrs["exit_metadata"] = bad
		if _, ok := activityAgentExit(record); ok {
			t.Fatal("invalid metadata displayed")
		}
	}
}

// "All agents" follows the connector of every integration catalogue entry,
// and a name outside the catalogue follows nothing.
func TestAgentExitSourcesFollowEveryCatalogueEntry(t *testing.T) {
	oldHold := activityAgentHold
	t.Cleanup(func() { activityAgentHold = oldHold })
	var held []string
	activityAgentHold = func(_ context.Context, party setup.AgentParty) (activityAgentImage, error) {
		held = append(held, string(party))
		return nil, errors.New("not connected")
	}
	agentExitActivitySources(t.Context(), "all")
	var want []string
	for _, e := range integrations.All() {
		want = append(want, e.Name)
	}
	if !slices.Equal(held, want) {
		t.Fatalf("all agents held %v, want %v", held, want)
	}
	held = nil
	agentExitActivitySources(t.Context(), "fixture")
	if len(held) != 0 {
		t.Fatalf("a name outside the catalogue held %v", held)
	}
}

type agentListImage struct{ program string }

func (i agentListImage) Program() string             { return i.program }
func (i agentListImage) Check(context.Context) error { return nil }
func (i agentListImage) Close() error                { return nil }

type agentListReader map[string][]wire.ApplicationLogPage

func (r agentListReader) Read(target wire.ApplicationLogTarget, cursor string, _, _ int64) (wire.ApplicationLogPage, error) {
	pages := r[target.Program]
	i := 0
	if cursor != "" {
		i, _ = strconv.Atoi(cursor)
	}
	return pages[i], nil
}

func TestAgentExitPickerListsAgentsWithRecordedRuns(t *testing.T) {
	oldHold, oldReader, oldTitle := activityAgentHold, activityAgentReader, activityAgentTitle
	t.Cleanup(func() { activityAgentHold, activityAgentReader, activityAgentTitle = oldHold, oldReader, oldTitle })
	activityAgentHold = func(_ context.Context, party setup.AgentParty) (activityAgentImage, error) {
		if party == "opencode" {
			return nil, errors.New("not kept")
		}
		return agentListImage{"helper-" + string(party)}, nil
	}
	exit := wire.Record{Attrs: map[string]string{"oa_event": "agent.start.exit"}}
	other := wire.Record{Attrs: map[string]string{"oa_event": "other"}}
	page := wire.HistoryPageOutcomePage
	activityAgentReader = func(context.Context) (activityAgentHistory, error) {
		return agentListReader{
			"helper-claude": {{Outcome: page, Records: []wire.Record{other}, Next: "1"}, {Outcome: page, Records: []wire.Record{exit}, AtEnd: true}},
			"helper-codex":  {{Outcome: page, Records: []wire.Record{other}, AtEnd: true}},
		}, nil
	}
	activityAgentTitle = func(_ context.Context, _ *servicePanel, program string) (string, bool) {
		return map[string]string{"helper-claude": "Registered Claude"}[program], program == "helper-claude"
	}
	response := httptest.NewRecorder()
	(&servicePanel{}).activityAgentExitAgents(response, httptest.NewRequest("GET", "/activity/agent-exit-agents", nil))
	var got struct{ Agents []activityAgentExitAgent }
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || len(got.Agents) != 1 || got.Agents[0] != (activityAgentExitAgent{Name: "claude", Title: "Registered Claude"}) {
		t.Fatalf("%v %s", err, response.Body.String())
	}
}
