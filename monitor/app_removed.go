package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// removedRecordsName is the name the Clear action connects. Over damaged
// removal records a Connect of a name with no registration rewrites them
// empty. The space keeps it outside the app-name grammar, so no app holds a
// registration of it.
const removedRecordsName = "removed records"

// removedApp is one Removed row: the app the person removed and the revision
// its Connect takes.
type removedApp struct {
	Name      string `json:"name"`
	Title     string `json:"title"`
	Revision  string `json:"revision"`
	Program   string `json:"program"`
	Publisher string `json:"publisher"`
}

type removedAppsPage struct {
	Outcome string       `json:"outcome"`
	Entries []removedApp `json:"entries"`
	Damaged bool         `json:"damaged"`
}

type removedAppsOperator interface {
	RemovalsForPerson(ctx context.Context, cursor string) (applications.RemovalPage, error)
	ConnectRemoval(ctx context.Context, name, revision string) (applications.ConnectResult, error)
}

// appRemovedOperator is the operator@1 client the Removed rows use; tests
// replace it.
var appRemovedOperator = func(p *servicePanel, ctx context.Context) (removedAppsOperator, error) {
	apps, err := p.nativeApplicationsForPanel(ctx, "")
	if err != nil {
		return nil, err
	}
	native, ok := apps.(*nativeApplications)
	if !ok {
		return nil, errors.New("the Panel has no operator connection")
	}
	return native, nil
}

// RemovalsForPerson reads one page of the person's removals on operator@1.
func (n *nativeApplications) RemovalsForPerson(ctx context.Context, cursor string) (applications.RemovalPage, error) {
	return applications.NewApplicationsOperatorClient(n.transport(ctx)).RemovalsForPerson(cursor)
}

// ConnectRemoval is the person's Connect of a removed app on operator@1.
func (n *nativeApplications) ConnectRemoval(ctx context.Context, name, revision string) (applications.ConnectResult, error) {
	// Connect starts the app's helper and runs on the click's context.
	return applications.NewApplicationsOperatorClient(n.transport(ctx)).Connect(applications.ChangeRequest{Application: name, ExpectedRevision: revision})
}

func (p *servicePanel) appRemovedRoutes(mux *http.ServeMux, key string) {
	mux.HandleFunc("/apps/removed", guard(key, p.appsRemoved))
	mux.HandleFunc("/apps/removed/connect", guard(key, p.appsRemovedConnect))
	mux.HandleFunc("/apps/removed/clear", guard(key, p.appsRemovedClear))
}

// appsRemoved lists the removed apps. A failed read shows no rows and logs
// one line; damaged records set Damaged.
func (p *servicePanel) appsRemoved(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	view := removedAppsPage{Outcome: "page", Entries: []removedApp{}}
	operator, err := appRemovedOperator(p, ctx)
	cursor := ""
	for err == nil {
		var page applications.RemovalPage
		page, err = operator.RemovalsForPerson(ctx, cursor)
		if err != nil {
			break
		}
		if page.Outcome == applications.OutcomeUnavailable && page.Reason == "damaged" {
			view.Damaged = true
			break
		}
		if page.Outcome != applications.OutcomePage {
			err = errors.New("removals read " + page.Outcome.String())
			break
		}
		for _, r := range page.Removals {
			title := shownAppTitle(r.Application, r.Title, r.Program)
			if title == "" {
				title = r.Application
			}
			view.Entries = append(view.Entries, removedApp{Name: r.Application, Title: title, Revision: r.Revision, Program: r.Program, Publisher: r.Publisher})
		}
		if page.Cursor == "" {
			break
		}
		cursor = page.Cursor
	}
	if err != nil {
		slog.Warn("removed apps unread: {cause}", "component", "panel", "cause", err)
		view.Entries = []removedApp{}
	}
	w.Header().Set("Cache-Control", "no-store")
	panelJSON(w, view)
}

type appsRemovedConnectRequest struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

// appsRemovedConnect is a Removed row's Connect: it clears the removal, and
// the app's next registration applies.
func (p *servicePanel) appsRemovedConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body appsRemovedConnectRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&body) != nil || decoder.Decode(&extra) != io.EOF || body.Name == "" || body.Revision == "" {
		http.Error(w, "one Connect is required", http.StatusBadRequest)
		return
	}
	p.appsRemovedConnectAs(w, r, body.Name, body.Revision, "application.removal.connect",
		"Connected. The app is added the next time it registers.")
}

// appsRemovedClear rewrites damaged removal records empty.
func (p *servicePanel) appsRemovedClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panelError(w, err)
		return
	}
	p.appsRemovedConnectAs(w, r, removedRecordsName, hex.EncodeToString(raw[:]), "application.removal.clear",
		"Cleared. Removed apps can add themselves again.")
}

func (p *servicePanel) appsRemovedConnectAs(w http.ResponseWriter, r *http.Request, name, revision, action, done string) {
	ctx, cancel := panelCall(r)
	defer cancel()
	operator, err := appRemovedOperator(p, ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	p.logAction(ctx, action, map[string]string{"application.name": name})
	result, err := operator.ConnectRemoval(ctx, name, revision)
	if err != nil {
		panelError(w, err)
		return
	}
	switch result.Outcome {
	case applications.ConnectOutcomeApplied:
		panelJSON(w, appActionReply{Outcome: "applied", Message: done})
	case applications.ConnectOutcomeConflict:
		http.Error(w, "the removed apps changed since this page was shown; reload and try again", http.StatusConflict)
	default:
		panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: "Couldn't connect. Try again."})
	}
}
