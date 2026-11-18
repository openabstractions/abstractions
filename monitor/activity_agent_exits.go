package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type activityAgentImage interface {
	Program() string
	Check(context.Context) error
	Close() error
}

// activityAgentHistory is reader@2's Read, bound to the request's context.
type activityAgentHistory interface {
	Read(wire.ApplicationLogTarget, string, int64, int64) (wire.ApplicationLogPage, error)
}

var activityAgentHold = func(ctx context.Context, party setup.AgentParty) (activityAgentImage, error) {
	return setup.HoldEnrolledAgentImage(ctx, panelMachine(), party)
}
var activityAgentReader = func(ctx context.Context) (activityAgentHistory, error) {
	reader, err := panelMachine().ResolveLoggingReaderV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return reader.WithContext(ctx), nil
}

// Read only the selected, currently kept helper through the scoped @2 owner.
// Its persisted native emitter stamp supplies attribution; record text does not.
func (p *servicePanel) activityAgentExits(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	// reader@2 seals native target and caller evidence into its continuation.
	if len(cursor) > 128<<10 || !utf8.ValidString(cursor) {
		http.Error(w, "Invalid history cursor", http.StatusBadRequest)
		return
	}
	party := setup.AgentParty(r.URL.Query().Get("agent"))
	if party != setup.AgentClaude && party != setup.AgentCodex && party != setup.AgentOpenCode {
		http.Error(w, "Choose an agent connection", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	image, err := activityAgentHold(ctx, party)
	if err != nil {
		panelJSON(w, activityPage{Outcome: "unavailable", Events: []activityEvent{}})
		return
	}
	defer image.Close()
	if err := image.Check(ctx); err != nil {
		panelError(w, err)
		return
	}
	reader, err := activityAgentReader(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	page, err := reader.Read(wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionOneApp, Program: image.Program()}, cursor, 64, 65536)
	if err != nil {
		panelError(w, err)
		return
	}
	if err := image.Check(ctx); err != nil {
		panelError(w, err)
		return
	}
	out := activityPage{Outcome: page.Outcome.String(), Events: []activityEvent{}, Next: page.Next, Complete: page.AtEnd}
	if page.Outcome == wire.HistoryPageOutcomePage {
		for _, record := range page.Records {
			if event, ok := activityAgentExit(record); ok {
				out.Events = append(out.Events, event)
			}
		}
	}
	panelJSON(w, out)
}

// This display projection accepts only the capture schema's bounded numeric
// metadata and closed status vocabulary. Raw result, prompt and tool text never
// enter Activity, including unknown fields a writer adds to its record.
func activityAgentExit(record wire.Record) (activityEvent, bool) {
	if record.Attrs["oa_event"] != "agent.start.exit" {
		return activityEvent{}, false
	}
	raw := record.Attrs["exit_metadata"]
	if len(raw) > 4096 {
		return activityEvent{}, false
	}
	var m struct {
		Schema           string            `json:"schema"`
		Provenance       string            `json:"provenance"`
		VendorStatus     string            `json:"vendor_status"`
		ExitCode         *int              `json:"exit_code"`
		DurationMS       uint64            `json:"duration_ms"`
		StdoutBytes      uint64            `json:"stdout_bytes"`
		StderrBytes      uint64            `json:"stderr_bytes"`
		Truncated        bool              `json:"truncated"`
		Usage            map[string]uint64 `json:"usage"`
		EstimatedCostUSD string            `json:"estimated_cost_usd"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil || m.Schema != "oa.agent.exit@1" || m.Provenance != "program_reported" {
		return activityEvent{}, false
	}
	status := map[string]string{
		"success":                             "Finished",
		"error":                               "Program reported error",
		"error_during_execution":              "Program reported execution error",
		"error_max_budget_usd":                "Program reported cost limit",
		"error_max_turns":                     "Stopped at its turn limit",
		"error_max_structured_output_retries": "Program reported output retry limit",
		"unrecognized":                        "Program reported unrecognized status",
	}[m.VendorStatus]
	if status == "" || m.DurationMS > 1<<53 || m.StdoutBytes > 1<<53 || m.StderrBytes > 1<<53 {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	parts := []string{status}
	if m.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit %d", *m.ExitCode))
	}
	parts = append(parts, fmt.Sprintf("%d ms; output %d bytes; errors %d bytes", m.DurationMS, m.StdoutBytes, m.StderrBytes))
	for _, key := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if n, ok := m.Usage[key]; ok && n <= 1<<53 {
			parts = append(parts, strings.ReplaceAll(key, "_", " ")+" "+strconv.FormatUint(n, 10))
		}
	}
	if cost, err := strconv.ParseFloat(m.EstimatedCostUSD, 64); err == nil && cost >= 0 && cost <= 1000000 {
		parts = append(parts, fmt.Sprintf("estimated USD %.6f", cost))
	}
	if m.Truncated {
		parts = append(parts, "output truncated")
	}
	return activityEvent{At: at.UnixMilli(), What: "Background run ended", Result: strings.Join(parts, "; ")}, true
}

var agentExitActivitySection = oaGroup("agent-exits", "Background agent runs", "How each run of Claude or Codex without a window ended, and what it used.",
	`<label>Agent <select id="agent-exit-agent"><option value="all">All agents</option><option value="claude">Claude</option><option value="codex">Codex</option></select></label>`,
	oaStatus("agent-exit-status"),
	`<div id="agent-exit-results" hidden>` + oaTable("agent-exit-table", "Time", "Agent", "Status") + `</div>`,
	`<button id="agent-exit-more" type="button" hidden>Show more</button>`)

const agentExitActivityScript = `
const agentExitNames={claude:'Claude',codex:'Codex'};
let agentExitGeneration=0,agentExitExpanded=false,agentExitPages=new Map();
function agentExitFilter(){return el('agent-exit-agent').value||'all'}
async function agentExitPage(agent,cursor){
 try{return await call('/activity/agent-exits?'+new URLSearchParams({agent,cursor}))}
 catch(e){console.warn('Activity could not read background agent runs');return {outcome:'unavailable'}}
}
function agentExitStatus(filter,pages,hasRuns,hasMore){
 const incomplete=pages.some(page=>page.outcome!=='page');
 if(incomplete){
  if(filter==='all')return hasRuns?'Some agent runs could not be read.':'Agent runs could not be read.';
  if(pages.some(page=>page.outcome==='not_permitted'))return 'Permission to read this agent’s runs is off. Allow it for OpenAbstractions Panel on the Permissions page.';
  return 'This agent’s runs can’t be read right now.';
 }
 if(hasMore)return 'Select Show more to see more runs.';
 return hasRuns?'':'No runs yet.';
}
async function readAgentExits(more=false){
 const filter=agentExitFilter(),generation=++agentExitGeneration,body=el('agent-exit-table').querySelector('tbody'),results=el('agent-exit-results'),next=el('agent-exit-more');
 if(!more){
  agentExitExpanded=false;
  agentExitPages=new Map((filter==='all'?Object.keys(agentExitNames):[filter]).map(agent=>[agent,{events:[],next:''}]));
  body.replaceChildren();
  results.hidden=true;
 }
 const sources=Array.from(agentExitPages).filter(([,page])=>!more||page.next);
 if(!sources.length)return;
 if(more)agentExitExpanded=true;
 next.hidden=true;
 oaSetStatus('agent-exit-status','loading','Reading agent runs…');
 const pages=await Promise.all(sources.map(([agent,prior])=>agentExitPage(agent,prior.next)));
 if(generation!==agentExitGeneration||filter!==agentExitFilter())return;
 sources.forEach(([agent,prior],i)=>{
  const page=pages[i],read=page.outcome==='page';
  agentExitPages.set(agent,{outcome:page.outcome,events:read?prior.events.concat(page.events||[]):[],next:read&&!page.complete?page.next||'':''});
 });
 const runs=[];
 for(const [agent,page] of agentExitPages)for(const event of page.events)runs.push({agent,event});
 runs.sort((a,b)=>b.event.at-a.event.at);
 body.replaceChildren(...runs.map(({agent,event})=>{
  const row=document.createElement('tr');
  for(const text of [oaLocalTime(new Date(event.at).toISOString()),agentExitNames[agent],event.result]){
   const cell=document.createElement('td');
   cell.textContent=text;
   row.append(cell);
  }
  return row;
 }));
 const current=Array.from(agentExitPages.values()),hasMore=current.some(page=>page.next);
 results.hidden=runs.length===0;
 next.hidden=!hasMore;
 oaSetStatus('agent-exit-status','ok',agentExitStatus(filter,current,runs.length>0,hasMore));
}
function refreshAgentExits(){if(!agentExitExpanded)return readAgentExits()}
el('agent-exit-agent').onchange=()=>readAgentExits();el('agent-exit-more').onclick=()=>readAgentExits(true);
`
