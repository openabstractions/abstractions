package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"log/slog"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// questionGrantPages reads every page of the list an app's question shows,
// from the runtime's applications operator; a test replaces it.
var questionGrantPages = func(ctx context.Context, id string) ([]applications.QuestionGrantLine, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	client := applications.NewApplicationsOperatorClient(panelApplicationsTransport(binding.Transport()).WithContext(ctx))
	var lines []applications.QuestionGrantLine
	cursor := ""
	for {
		page, err := client.ReadQuestionGrants(id, cursor, 128)
		if err != nil {
			return nil, err
		}
		if page.Outcome != applications.OutcomePage {
			return nil, errors.New("the list reads " + page.Outcome.String() + " " + page.Reason)
		}
		lines, cursor = append(lines, page.Lines...), page.Cursor
		if cursor == "" {
			return lines, nil
		}
	}
}

// selfRegisteredFullList lists in an app question's Details every request
// Allow grants, read from the runtime, in place of the lines its slot holds.
// A list that does not read keeps the slot's lines and says so.
func selfRegisteredFullList(ctx context.Context, view trayQuestionPresentation, record askclient.RecordMetadata, content *asksapi.CatalogueContent,
	read func(context.Context, string) ([]applications.QuestionGrantLine, error)) trayQuestionPresentation {
	if record.Key != asks.SelfRegisteredKey && (record.Key != asks.ConnectKey || content == nil || content.Slots["requests"] == "") || content == nil || read == nil {
		return view
	}
	lines, err := read(ctx, record.ID)
	if err != nil {
		slog.Warn("the full list of requests could not be read: {cause}", "component", "question", "question", record.ID, "cause", err)
		view.Details = strings.TrimRight(view.Details, "\n") + "\nCouldn't load the full list."
		return view
	}
	// The Details lines before the app's words stay; the list replaces
	// everything from that header on.
	var details []string
	for _, line := range strings.Split(view.Details, "\n") {
		if line == questionGrantsHeader(content.Slots["title"]) {
			break
		}
		details = append(details, line)
	}
	details = append(details, questionGrantsHeader(content.Slots["title"]))
	for _, line := range lines {
		details = append(details, questionGrantLineText(line))
	}
	view.Details = strings.Join(details, "\n")
	return view
}

// questionGrantsHeader heads the list of every request Allow grants, in the
// words of the question's body.
func questionGrantsHeader(title string) string { return asks.SelfRegisteredListHeader(title) }

// questionGrantLineText is one request in the question's words.
func questionGrantLineText(line applications.QuestionGrantLine) string {
	return asks.SelfRegisteredLine(line.Words, line.Purpose)
}
