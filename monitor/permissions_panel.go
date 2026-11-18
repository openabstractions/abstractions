package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"unicode/utf8"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/probe"
)

// The Questions page's typed permission requests (asks ASK-A10, ASK-O10): the
// same requests the native permission dialog presents, worded by the same
// projection (trayTypedPermissionView) and answered through the same call
// (grants.AnswerPermissionQuestion), after the same re-read of the frozen
// effect. A person who closed the dialog, or runs without the presenter,
// answers here.

// permissionsOperator resolves the typed permission operator per request.
// Tests replace it.
var permissionsOperator = func(ctx context.Context) (presenterPermissionOperator, error) {
	return defaultPresenterPermissions(ctx)
}

// permissionsRules is the rights operator an Allow completes its effect
// through, as the native dialog's. Tests replace it.
var permissionsRules = func() grants.PermissionRuleOperator { return &panelPermissionRules{} }

// permissionRequest is one waiting typed request as the page shows it. Digest
// is the frozen effect's digest the answer must still match.
type permissionRequest struct {
	ID          string               `json:"id"`
	Asked       string               `json:"asked,omitempty"`
	Instruction string               `json:"instruction"`
	Content     string               `json:"content"`
	Warning     string               `json:"warning,omitempty"`
	Details     string               `json:"details"`
	Choices     []trayQuestionChoice `json:"choices"`
	Digest      string               `json:"digest"`
}

type permissionsPage struct {
	Outcome  string              `json:"outcome"`
	Requests []permissionRequest `json:"requests"`
	Next     string              `json:"next,omitempty"`
	Complete bool                `json:"complete"`
}

type permissionAction struct {
	ID     string `json:"id"`
	Option string `json:"option"`
	Digest string `json:"digest"`
}

// permissionAnswerResult is the answer's Asks outcome, the rule effect's
// outcome, and one sentence for the page.
type permissionAnswerResult struct {
	Outcome     string `json:"outcome"`
	RuleOutcome string `json:"ruleOutcome,omitempty"`
	Message     string `json:"message"`
}

// permissions answers GET with the waiting typed requests and POST {id,
// option, digest} with the person's answer.
func (p *servicePanel) permissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	var action permissionAction
	if r.Method == http.MethodPost {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		var extra any
		if err := decoder.Decode(&action); err != nil || decoder.Decode(&extra) != io.EOF || !questionWord(action.ID) ||
			(action.Option != "allow" && action.Option != "once" && action.Option != "refuse") || !questionWord(action.Digest) {
			http.Error(w, "choose an offered answer for one waiting permission request", http.StatusBadRequest)
			return
		}
	} else if cursor := r.URL.Query().Get("cursor"); len(cursor) > 256 || !utf8.ValidString(cursor) {
		http.Error(w, "invalid permission request cursor", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	operator, err := permissionsOperator(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	account := probe.Self().Account
	if r.Method == http.MethodGet {
		page, err := operator.ListPermissionsContext(ctx, r.URL.Query().Get("cursor"), 16)
		if err != nil {
			if ordinaryUnsupported(err) {
				panelJSON(w, permissionsPage{Outcome: "unsupported", Requests: []permissionRequest{}})
				return
			}
			panelError(w, err)
			return
		}
		out := permissionsPage{Outcome: page.Outcome.String(), Requests: []permissionRequest{}, Next: page.Next, Complete: page.Complete}
		names := p.programTitler(ctx)
		for _, record := range page.Records {
			if record.Option != "" {
				continue
			}
			details, err := readTypedPermissionDetails(ctx, operator, account, record.ID)
			read := details.Question.Question
			if err != nil || read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil || read.Record.Option != "" {
				continue // answered or withdrawn since the listing, or unreadable
			}
			view := trayTypedPermissionView(record, details, names)
			if len(view.Choices) == 0 {
				continue
			}
			out.Requests = append(out.Requests, permissionRequest{ID: record.ID, Asked: record.Asked, Instruction: view.Instruction,
				Content: view.Content, Warning: view.Warning, Details: view.Details, Choices: view.Choices, Digest: details.EffectDigest})
		}
		panelJSON(w, out)
		return
	}
	p.logAction(ctx, "permission.answer", map[string]string{"question.id": action.ID})
	// The native dialog's re-read (ASK-O10): the request must still be
	// pending with the effect the page showed.
	details, err := readTypedPermissionDetails(ctx, operator, account, action.ID)
	if err != nil {
		panelError(w, err)
		return
	}
	read := details.Question.Question
	switch {
	case read.Outcome == askclient.OperatorQuestionOutcomeUnknown:
		panelJSON(w, permissionAnswerResult{Outcome: "unknown", Message: "This request is no longer waiting; nothing was changed."})
		return
	case read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil:
		panelJSON(w, permissionAnswerResult{Outcome: read.Outcome.String(), Message: questionOutcomeSentence(read.Outcome.String())})
		return
	case read.Record.Option != "" || details.EffectDigest != action.Digest:
		panelJSON(w, permissionAnswerResult{Outcome: "conflict", Message: "This request was answered or changed while the page was open; nothing was changed. The list is fresh now."})
		return
	case !slices.Contains(read.Record.Options, action.Option):
		panelJSON(w, permissionAnswerResult{Outcome: "invalid", Message: questionOutcomeSentence("invalid")})
		return
	}
	// The answer runs without a limit of its own, as the question window's
	// does: a call cut off waits for the runtime and the request is read
	// again before each attempt.
	settled := permissionAnswer{
		operator: permissionsOperator, rules: permissionsRules(), account: account, id: action.ID, option: action.Option, endsWithRuntime: true,
		pending: func(current asksapi.TypedPermissionDetails) bool {
			return current.EffectDigest == action.Digest && slices.Contains(current.Question.Question.Record.Options, action.Option)
		},
		same: func(current asksapi.TypedPermissionDetails) bool { return current.EffectDigest == action.Digest },
	}.settle(ctx)
	switch settled.Outcome {
	case presentStale:
		if settled.Stale == askclient.OperatorDecisionOutcomeUnknown {
			panelJSON(w, permissionAnswerResult{Outcome: "unknown", Message: "This request is no longer waiting; nothing was changed."})
			return
		}
		panelJSON(w, permissionAnswerResult{Outcome: "conflict", Message: "This request was answered or changed while the page was open; nothing was changed. The list is fresh now."})
		return
	case presentAnswered:
	default:
		panelError(w, settled.Err)
		return
	}
	var answered grants.PermissionAnswered
	if settled.TypedAnswered != nil {
		answered = *settled.TypedAnswered
	}
	err = settled.Err
	outcome := answered.Decision.Outcome.String()
	if err != nil && outcome != "answered" {
		panelError(w, err)
		return
	}
	saved := err == nil && answered.Edit != nil && answered.Edit.Outcome.String() == "applied"
	result := permissionAnswerResult{Outcome: outcome, RuleOutcome: answered.RuleOutcome}
	_, _, message := grants.AgentMessageLegacyEffect(*details.Effect)
	switch {
	case outcome != "answered":
		result.Message = questionOutcomeSentence(outcome)
	case message && action.Option == "refuse":
		result.Message = messagePermissionAnsweredSentence(p.programTitler(ctx), details, action.Option)
	case action.Option == "refuse":
		result.Message = "Not allowed. No permission was changed."
	case action.Option == "once":
		result.Message = "Allowed for this request."
	case answered.Replaced:
		result.Outcome = "conflict"
		result.Message = "This request was answered or changed while the page was open; nothing was changed. The list is fresh now."
	case answered.NotSaved:
		result.Message = grants.PermissionNotSaved(permissionRequesterTitle(p.programTitler(ctx), details))
	case !saved && err != nil:
		panelError(w, err)
		return
	case !saved:
		result.Message = "Allow was recorded, but this answer did not save a permission change. Review Questions before asking your agent to continue."
	case message:
		result.Message = messagePermissionAnsweredSentence(p.programTitler(ctx), details, action.Option)
	default:
		result.Message = "Allowed. The app may try again."
	}
	panelJSON(w, result)
}

// questionOutcomeSentence words an answer that did not record.
func questionOutcomeSentence(outcome string) string {
	switch outcome {
	case "conflict":
		return "This request was answered elsewhere; nothing was changed."
	case "forbidden":
		return "This Panel is not authorized to answer permission requests; nothing was changed."
	case "invalid":
		return "The permission service refused this answer as invalid; nothing was changed."
	}
	return "The permission service could not complete this; no decision is assumed."
}
