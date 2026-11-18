package main

import (
	"strings"

	"github.com/openabstractions/abstraction-facade/go/grants"
)

// ruleRef is one more stored rule a merged Panel row stands for. The row's
// switch and Remove write the same edit to each.
type ruleRef struct {
	Action   string
	Resource string
}

// modelHostWords is the row label and caption for using the models on
// host:<name> (architect ruling 2026-12-06, permission rows): the kinds of
// models its declaration serves, no caption for a host OpenAbstractions
// shipped, "Through <title>" for one another app or service declared, and
// "Not installed" when no declaration names it.
func (t *programTitler) modelHostWords(host string) (label, caption string) {
	if t != nil {
		for _, state := range t.providers {
			if state.Declaration.Name != host {
				continue
			}
			var profiles []string
			for _, resource := range state.Declaration.Resources {
				if profile, ok := strings.CutPrefix(resource, "profile:"); ok {
					profiles = append(profiles, profile)
				}
			}
			label = grants.ModelUseWords(profiles)
			if shippedProvider(state) {
				return label, ""
			}
			return label, "Through " + t.modelHostOwner(state)
		}
	}
	return grants.ModelUseWords(nil), "Not installed"
}

// modelHostOwner is the title of the app or service that declared a host
// OpenAbstractions did not ship.
func (t *programTitler) modelHostOwner(state providerState) string {
	if title, ok := t.title(state.Declaration.Program); ok && !reservedTitle(title) {
		return title
	}
	title, _ := providerDisplay(state.Declaration.Name, false)
	return title
}

// appWords is the title of the app a rule names by its registered name, or
// "another app" when this PC knows no title for it.
func (t *programTitler) appWords(name string) string {
	if title, ok := t.applicationTitle(name); ok && title != "" {
		return title
	}
	return "another app"
}

// outputKindWords names what an output:<kind> resource holds.
var outputKindWords = map[string]string{"image": "pictures", "video": "videos", "speech": "speech"}

// ruleRowWords fills Label and Caption for the rules whose row words come
// from shared definitions: using models on a host, saving or sending
// content, sending messages and tasks to another app, and the name an app
// receives messages as. Every other rule reads as the set question's words. Every other rule keeps
// the Panel's own words.
func ruleRowWords(names *programTitler, rule policyRuleView) (label, caption string) {
	if rule.Selector != nil {
		return "", ""
	}
	switch rule.Action {
	case grants.CompleteAction:
		if host, ok := strings.CutPrefix(rule.Resource, "host:"); ok {
			return names.modelHostWords(host)
		}
	case grants.ContentWriteAction:
		if verb, _, ok := grants.FirstUseWords(rule.Action, rule.Resource); ok {
			return strings.ToUpper(verb[:1]) + verb[1:], ""
		}
	case grants.ApplicationReceiveAction:
		if name, ok := strings.CutPrefix(rule.Resource, "app:"); ok && name != "" {
			return "Receive messages as " + names.appWords(name), ""
		}
	case grants.ApplicationMessageAction:
		if name, ok := strings.CutPrefix(rule.Resource, "app:"); ok && name != "" && !strings.Contains(name, "/") {
			return "Send messages to " + names.appWords(name), ""
		}
	case grants.ApplicationMessageFullToolsAction:
		if sender, _, ok := grants.MessageFullToolsResource(rule.Resource); ok {
			return "Work on tasks from " + names.appWords(sender) + " with all its tools", ""
		}
	case grants.ApplicationMessageStartAction:
		if name, ok := grants.MessageStartResource(rule.Resource); ok {
			title := names.appWords(name)
			return "Give " + title + " tasks in " + title + " chats", ""
		}
	case grants.ContentReadAction:
		if kind, ok := strings.CutPrefix(rule.Resource, "output:"); ok && outputKindWords[kind] != "" {
			return "Read the " + outputKindWords[kind] + " it made", ""
		}
	}
	// Every other rule reads as the set question's words for it.
	if words, ok := grants.PersonWordsTitled(rule.Action, rule.Resource, names.titleOf); ok && words != "" {
		return strings.ToUpper(words[:1]) + words[1:], ""
	}
	return "", ""
}

// titleOf is the title of the app registered under name, or "" when this
// computer knows none.
func (t *programTitler) titleOf(name string) string {
	title, _ := t.applicationTitle(strings.TrimPrefix(name, "app:"))
	return title
}

// presentRuleRows words each rule and folds rules of one app that read the
// same into one row: a content.write and content.read on one output:<kind>,
// and model rules with the same label and caption. The folded rules ride on
// the row as Also.
func presentRuleRows(names *programTitler, rules []policyRuleView) []policyRuleView {
	out := make([]policyRuleView, 0, len(rules))
	for _, rule := range rules {
		rule.Label, rule.Caption = ruleRowWords(names, rule)
		if rule.Label == "" {
			out = append(out, rule)
			continue
		}
		merged := false
		for i := range out {
			row := &out[i]
			if row.Label == "" || row.Subject != rule.Subject || row.Permit != rule.Permit || row.Expires != rule.Expires || row.Expired != rule.Expired {
				continue
			}
			pair := row.Resource == rule.Resource && strings.HasPrefix(rule.Resource, "output:") &&
				(row.Action == grants.ContentWriteAction || rule.Action == grants.ContentWriteAction)
			same := row.Action == rule.Action && row.Label == rule.Label && row.Caption == rule.Caption
			if !pair && !same {
				continue
			}
			if pair && rule.Action == grants.ContentWriteAction {
				// The row reads as the write rule's words.
				row.Label = rule.Label
			}
			row.Also = append(row.Also, ruleRef{Action: rule.Action, Resource: rule.Resource})
			merged = true
			break
		}
		if !merged {
			out = append(out, rule)
		}
	}
	return out
}
