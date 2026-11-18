package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// An agent app's page lists, under "Urgent messages", one switch per other
// agent: "<sender> can stop <receiver>'s running step". Off by default, an
// urgent message from the sender is an ordinary one. The switch writes the
// sending agent's rule application.message_interrupt on app:<receiver>
// through this Panel's rights operator: only the person sets it, here, and
// no popup ever asks it. Every change is an Activity line.

// messageInterruptLabel is a switch's row text.
func messageInterruptLabel(sender, receiver string) string {
	return sender + " can stop " + receiver + "'s running step"
}

// messageInterruptCaption says what an urgent message then does.
func messageInterruptCaption(sender, receiver string) string {
	return "An urgent message from " + sender + " ends what " + receiver + " is doing, and " + receiver + " reads it next. What " + receiver + " wrote stays."
}

// readMessageInterrupts lists the switches for every ordered pair of
// different agents. A rule counts only when it names the person's account,
// the sender's registered program and the receiver exactly, and allows.
func readMessageInterrupts(ctx context.Context, rules messageToolsRules, account string, agents []messageToolsAgent) (messageToolsView, error) {
	on := map[[2]string]bool{}
	cursor, revision := "", ""
	for range messageToolsPolicyPages {
		page, err := rules.ListPolicyContext(ctx, cursor, 64)
		if err != nil {
			return messageToolsView{}, err
		}
		if page.Outcome != rightsclient.PolicyPageOutcomePage {
			return messageToolsView{Outcome: page.Outcome.String(), Pairs: []messageToolsPair{}}, nil
		}
		revision = page.Revision
		for _, rule := range page.Rules {
			if rule.Action != grants.ApplicationMessageInterruptAction || !rule.Permit || rule.Subject.Account != account {
				continue
			}
			for _, sender := range agents {
				if identity.SameSubjectProgram(sender.Program, rule.Subject.Program) {
					on[[2]string{sender.Name, rule.Resource}] = true
				}
			}
		}
		if page.Complete || page.Next == "" {
			break
		}
		cursor = page.Next
	}
	view := messageToolsView{Outcome: "page", Revision: revision, Pairs: []messageToolsPair{}}
	for _, receiver := range agents {
		if !messageInterruptStops(ctx, receiver.Name) {
			continue
		}
		for _, sender := range agents {
			if sender.Name == receiver.Name {
				continue
			}
			view.Pairs = append(view.Pairs, messageToolsPair{Sender: sender.Title, Receiver: receiver.Title, SenderApp: sender.Name, ReceiverApp: receiver.Name,
				Label: messageInterruptLabel(sender.Title, receiver.Title), Caption: messageInterruptCaption(sender.Title, receiver.Title), On: on[[2]string{sender.Name, applicationResource(receiver.Name)}]})
		}
	}
	return view, nil
}

// rightsMessageInterrupt lists the switches (GET) or turns one (POST).
func (p *servicePanel) rightsMessageInterrupt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	var edit messageToolsEdit
	if r.Method == http.MethodPost {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&edit) != nil || decoder.Decode(&extra) != io.EOF || !rightsText(edit.Revision, 128) || !rightsText(edit.Sender, 64) || !rightsText(edit.Receiver, 64) {
			http.Error(w, "invalid switch edit", http.StatusBadRequest)
			return
		}
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	rules, account, err := messageToolsOperator(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	agents := messageToolsAgents(ctx, p)
	if r.Method == http.MethodGet {
		view, err := readMessageInterrupts(ctx, rules, account, agents)
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, view)
		return
	}
	var sender, receiver *messageToolsAgent
	for i := range agents {
		if agents[i].Name == edit.Sender {
			sender = &agents[i]
		}
		if agents[i].Name == edit.Receiver {
			receiver = &agents[i]
		}
	}
	if sender == nil || receiver == nil || sender.Name == receiver.Name || !messageInterruptStops(ctx, receiver.Name) {
		panelJSON(w, messageToolsView{Outcome: "invalid", Pairs: []messageToolsPair{}, Message: "That agent is no longer set up."})
		return
	}
	subject := rightsclient.Subject{Account: account, Program: sender.Program}
	resource := applicationResource(receiver.Name)
	state := "off"
	if edit.On {
		state = "on"
	}
	p.logAction(ctx, "rights.message_interrupt", map[string]string{"rights.revision": edit.Revision, "rights.sender": sender.Name, "rights.receiver": receiver.Name, "rights.state": state})
	var result rwire.PolicyEdit
	if edit.On {
		result, err = rules.SetRuleContext(ctx, edit.Revision, rightsclient.PolicyRule{Subject: subject, Action: grants.ApplicationMessageInterruptAction, Resource: resource, Permit: true})
	} else {
		result, err = rules.RevokeRuleContext(ctx, edit.Revision, subject, grants.ApplicationMessageInterruptAction, resource)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	view := messageToolsView{Outcome: result.Outcome.String(), Revision: result.Revision, Pairs: []messageToolsPair{}}
	if result.Outcome == rwire.PolicyEditOutcomeApplied {
		what, outcome := "Allowed "+sender.Title+" to stop "+receiver.Title+"'s running step", "Allowed"
		view.Message = "Urgent messages from " + sender.Title + " now stop " + receiver.Title + "'s running step."
		if !edit.On {
			what, outcome = "Turned off "+sender.Title+" stopping "+receiver.Title+"'s running step", "Turned off"
			view.Message = "Urgent messages from " + sender.Title + " are ordinary messages again."
		}
		p.appActivity.add(applicationActivity{App: receiver.Title, Program: receiver.Program, What: what, Outcome: outcome})
	}
	panelJSON(w, view)
}

// messageInterruptStops reports whether the app's Panel manifest declares
// that its integration ends a running turn (wake stops_turn). A switch for an
// app without it would do nothing, so it never shows. Tests replace it.
var messageInterruptStops = func(ctx context.Context, name string) bool {
	door, err := appPanelDoor(ctx)
	if err != nil {
		return false
	}
	reading, err := door.ReadPanel(name)
	if err != nil || reading.Manifest == nil || reading.Manifest.Wake == nil {
		return false
	}
	return reading.Manifest.Wake.StopsTurn
}
