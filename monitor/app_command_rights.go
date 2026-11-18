package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func (p *servicePanel) appCommandCallers(ctx context.Context) ([]fwire.ApplicationEntry, error) {
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		return nil, err
	}
	page, err := apps.Observe(ctx, "", 0)
	if err != nil || page.Outcome != fwire.ApplicationOutcomePage {
		return nil, errors.Join(err, errors.New("the local app list could not be read"))
	}
	callers := make([]fwire.ApplicationEntry, 0, len(page.Applications))
	for _, entry := range page.Applications {
		if entry.Scope == fwire.ScopeLocal && validApplicationName(entry.Descriptor.Name) {
			callers = append(callers, entry)
		}
	}
	return callers, nil
}

// integrationConnectionKind is the kind of the integration contract's
// connection commands, connection.update and connection.remove. The runtime alone calls them, so
// another app gets no permission row for them.
const integrationConnectionKind = "connection"

// appCommandsOthersCall is the manifest's commands another app may be
// allowed to call: every command outside the kind integrationConnectionKind.
func appCommandsOthersCall(manifest *registration.Manifest) []appmodel.DeclaredCommand {
	if manifest == nil {
		return nil
	}
	commands := make([]appmodel.DeclaredCommand, 0, len(manifest.Offers.Commands))
	for _, command := range manifest.Offers.Commands {
		if kind, _, _ := strings.Cut(command.Name, "."); kind != integrationConnectionKind {
			commands = append(commands, command)
		}
	}
	return commands
}

func (p *servicePanel) appCommandRightsGroup(ctx context.Context, native *nativeApplications) string {
	commands := appCommandsOthersCall(native.manifest)
	if len(commands) == 0 {
		return ""
	}
	callers, err := p.appCommandCallers(ctx)
	if err != nil || len(callers) == 0 {
		return ""
	}
	e := html.EscapeString
	options := strings.Builder{}
	options.WriteString(`<option value="">Choose an app</option>`)
	for _, caller := range callers {
		options.WriteString(`<option value="` + e(caller.Descriptor.Name) + `">` + e(appEntryTitle(caller)) + `</option>`)
	}
	rows := make([]string, 0, len(commands))
	for _, command := range commands {
		words, valid := grants.ApplicationCommandSentence(command.Class.String(), shownAppTitle(native.manifest.Name, native.manifest.Title, ""))
		if !valid {
			continue
		}
		controls := `<div class="app-command-rights" data-command="` + e(command.Name) + `"><select aria-label="` + e("Choose an app for "+command.Name) + `">` +
			options.String() + `</select><button data-edit="allow" hidden>Allow</button><button data-edit="block" hidden>Block</button><button data-edit="remove" hidden>Remove</button>` +
			`<a data-class-block hidden>View the class Block</a><p role="status" aria-live="polite"></p></div>`
		rows = append(rows, oaRow("Who can use "+command.Name, words, controls, ""))
	}
	if len(rows) == 0 {
		return ""
	}
	return oaGroup("app-command-rights", "Command permissions", "", rows...)
}

type appCommandRightsEdit struct {
	Caller, Command, TargetRevision, CallerDigest, Revision, Edit string
	ConfirmWarning                                                bool
}

type appCommandRightsView struct {
	Outcome, TargetRevision, CallerDigest, Revision string
	Rule, ClassBlock, Warning, Message              string
	StarterOnly                                     bool
}

func (p *servicePanel) appCommandRights(w http.ResponseWriter, r *http.Request, name, key string) {
	request := appCommandRightsEdit{Caller: r.URL.Query().Get("caller"), Command: r.URL.Query().Get("command")}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&request) != nil || decoder.Decode(&extra) != io.EOF ||
			(request.Edit != "allow" && request.Edit != "block" && request.Edit != "remove") {
			http.Error(w, "choose a permission edit", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	if !validApplicationName(request.Caller) || !rightsText(request.Command, 128) {
		http.Error(w, "choose a caller and a command", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	apps, entry, _, err := p.appPageApplications(ctx, name)
	if err != nil {
		panelError(w, err)
		return
	}
	native, ok := apps.(*nativeApplications)
	if !ok || entry == nil || native.manifest == nil || native.revision == "" {
		http.Error(w, "the current app declaration could not be read", http.StatusConflict)
		return
	}
	commands := native.manifest.Offers.Commands
	i := slices.IndexFunc(commands, func(c appmodel.DeclaredCommand) bool { return c.Name == request.Command })
	if i < 0 {
		http.Error(w, "the current app declaration does not offer that command", http.StatusConflict)
		return
	}
	callers, err := p.appCommandCallers(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	j := slices.IndexFunc(callers, func(c fwire.ApplicationEntry) bool { return c.Descriptor.Name == request.Caller })
	if j < 0 {
		http.Error(w, "the selected caller's registration changed", http.StatusConflict)
		return
	}
	caller := callers[j]
	subject := appsRegistrationSubject(panelAccount(ctx), caller.Descriptor.Program)
	if subject == nil {
		http.Error(w, "the selected caller has no local program", http.StatusConflict)
		return
	}
	command := commands[i]
	action, _ := grants.ApplicationCommandAction(command.Class.String(), "app:"+name)
	selection, err := grants.AppCommandSelection(action, grants.AppCommandTarget{App: name, Command: command.Name})
	if err != nil {
		panelError(w, err)
		return
	}
	view := appCommandRightsView{
		Outcome: "page", TargetRevision: native.revision, CallerDigest: applicationDigest(&caller.Descriptor),
		StarterOnly: slices.ContainsFunc(native.manifest.Requests, func(req registration.RequestedPermission) bool {
			named, ok := grants.DecodeStarterCommandResource([]byte(req.Resource))
			return ok && req.Action == action && named == command.Name
		}),
	}
	switch command.Class {
	case appmodel.CommandClassDestroy:
		view.Warning = appEntryTitle(caller) + " can delete in " + appEntryTitle(*entry) + " with " + command.Name + " without asking you."
	case appmodel.CommandClassSend:
		view.Warning = appEntryTitle(caller) + " can send data off this PC in " + appEntryTitle(*entry) + " with " + command.Name + " without asking you."
	}
	need := facade.Requirements{Scope: facade.ScopeLocal}
	op, err := panelMachine().ResolveRightsOperatorV2(ctx, need)
	if err != nil {
		panelError(w, err)
		return
	}
	if request.Edit != "" {
		if request.TargetRevision != view.TargetRevision || request.CallerDigest != view.CallerDigest {
			http.Error(w, "the caller or command changed. Read the current permission again.", http.StatusConflict)
			return
		}
		if request.Edit == "allow" && (view.StarterOnly || view.Warning != "" && !request.ConfirmWarning) {
			http.Error(w, "the command's Allow needs your confirmation", http.StatusBadRequest)
			return
		}
		var result rwire.SelectorEdit
		if request.Edit == "remove" {
			result, err = op.RemoveSelectorRuleContext(ctx, request.Revision, *subject, selection)
		} else {
			rule := rwire.SelectorRule{Subject: *subject, Selection: selection, Permit: request.Edit == "allow"}
			result, err = op.SetSelectorRuleContext(ctx, request.Revision, rule, 0, "")
		}
		if err != nil {
			panelError(w, err)
			return
		}
		view.Outcome = result.Outcome.String()
		view.Message = "The command permission changed."
		if result.Outcome != rwire.PolicyEditOutcomeApplied {
			view.Message = "Could not change the command permission. Read it again."
		}
		panelJSON(w, view)
		return
	}
	exact, err := op.ReadSelectorRuleContext(ctx, *subject, selection)
	if err != nil || exact.Revision == "" {
		panelError(w, errors.Join(err, errors.New("the command permission could not be read")))
		return
	}
	view.Revision = exact.Revision
	if exact.Outcome == rwire.RuleReadOutcomeFound && exact.Record != nil {
		view.Rule = "block"
		if exact.Record.Rule.Permit {
			view.Rule = "allow"
		}
	}
	legacy, err := panelMachine().ResolveRightsOperator(ctx, need)
	if err != nil {
		panelError(w, err)
		return
	}
	class, err := legacy.ExplainForContext(ctx, *subject, action, "app:"+name)
	if err != nil || class.PolicyRevision != view.Revision {
		http.Error(w, "The permissions changed. Read the command again.", http.StatusConflict)
		return
	}
	if class.Outcome == rwire.DecisionOutcomeDenied {
		query := url.Values{"program": {subject.Program}, "account": {subject.Account}, "k": {key}}
		view.ClassBlock = "/rights?" + query.Encode() + "#rights-section"
	}
	panelJSON(w, view)
}

const appCommandRightsScript = `
for(const row of document.querySelectorAll('.app-command-rights')){
 const caller=row.querySelector('select'),line=row.querySelector('[role=status]'),classBlock=row.querySelector('a');
 const buttons=Array.from(row.querySelectorAll('button'));
 const allow=buttons.find(b=>b.dataset.edit==='allow');
 let current=null,armed=false,read=0;
 const endpoint=appPath+'/command-rights';
 const hide=()=>{for(const button of buttons)button.hidden=true;classBlock.hidden=true};
 async function refresh(message){
  const seq=++read,selected=caller.value;
  current=null;armed=false;hide();allow.textContent='Allow';line.textContent=message||'';
  if(!selected)return;
  try{
   const params=new URLSearchParams({caller:selected,command:row.dataset.command});
   const state=await call(endpoint+'?'+params);
   if(seq!==read)return;
   current=state;
   for(const button of buttons)button.hidden=button.dataset.edit==='allow'?state.StarterOnly:button.dataset.edit==='remove'?!state.Rule:false;
   if(state.ClassBlock){classBlock.href=state.ClassBlock;classBlock.hidden=false}
   if(state.ClassBlock&&state.Rule==='allow')line.textContent='The class Block overrides this Allow.';
   else if(state.StarterOnly)line.textContent='Only the app’s starter may call this command.';
   else if(!message)line.textContent=state.Rule==='allow'?'Allowed':state.Rule==='block'?'Blocked':'';
  }catch(error){if(seq===read)line.textContent=error.message}
 }
 caller.addEventListener('change',()=>refresh());
 for(const button of buttons)button.addEventListener('click',async()=>{
  if(!current)return;
  const edit=button.dataset.edit;
  if(edit==='allow'&&current.Warning&&!armed){
   armed=true;line.textContent=current.Warning;allow.textContent='Confirm Allow';return;
  }
  const state=current,seq=read;
  for(const control of buttons)control.disabled=true;
  try{
   const answer=await call(endpoint,{Caller:caller.value,Command:row.dataset.command,Edit:edit,
    TargetRevision:state.TargetRevision,CallerDigest:state.CallerDigest,Revision:state.Revision,
    ConfirmWarning:edit==='allow'&&armed});
   if(seq===read)await refresh(answer.Message);
  }catch(error){if(seq===read)await refresh(error.message)}
  finally{for(const control of buttons)control.disabled=false}
 });
}
`
