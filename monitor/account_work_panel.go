package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync/atomic"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// accountUnitsFallbackLogged keeps the older runtime's fallback to one log
// line per Panel process.
var accountUnitsFallbackLogged atomic.Bool

// accountWork lists every program's accepted work in this account as units
// of work, reads one unit's jobs, or records cancellation intent on one
// operation by its id, through abstraction.job/operator@1. A unit is a root
// job with its descendants, or a group (abstraction-job JOB-Y10); the page
// shows one row per unit. The runtime decides each call by a rights rule:
// abstraction.job/inventory.read to list and read, abstraction.job/
// acceptance.cancel to cancel (JOB-A13). Typed outcomes are returned
// unchanged.
//
//	GET  /account-work?cursor=C   a WorkUnitPage
//	GET  /account-work?unit=ID    the WorkTree of the unit holding ID
//	POST /account-work            {"operation": ID} cancels; a unit's head cancels the unit
func (p *servicePanel) accountWork(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var cancel struct {
		Operation string `json:"operation"`
	}
	unit := r.URL.Query().Get("unit")
	if r.Method == "POST" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&cancel); err != nil || cancel.Operation == "" || len(cancel.Operation) > 128 || !utf8.ValidString(cancel.Operation) {
			http.Error(w, "invalid cancellation: name one operation id", 400)
			return
		}
	} else if cursor := r.URL.Query().Get("cursor"); len(cursor) > 128 || !utf8.ValidString(cursor) || len(unit) > 128 || !utf8.ValidString(unit) {
		http.Error(w, "invalid inventory cursor", 400)
		return
	}
	ctx, done := panelCall(r)
	defer done()
	operator, err := panelMachine().ResolveJobOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	if cancel.Operation != "" {
		p.logAction(ctx, "cancel.operation", map[string]string{"operation.id": cancel.Operation})
		result, err := operator.CancelOperation(ctx, cancel.Operation)
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, result)
		return
	}
	if unit != "" {
		tree, err := operator.ReadAccountUnit(ctx, unit)
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, tree)
		return
	}
	page, err := accountUnits(ctx, operator, r.URL.Query().Get("cursor"))
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, page)
}

// accountOperator is the operator client's two listings.
type accountOperator interface {
	ListAccountUnits(ctx context.Context, cursor string, limit int64) (api.WorkUnitPage, error)
	ListAccountWork(ctx context.Context, cursor string, limit int64) (api.InventoryPage, error)
}

// accountUnits reads one page of units. A runtime older than JOB-Y10 answers
// unknown_method; its jobs then list one per row, each a unit of one, with
// one log line.
func accountUnits(ctx context.Context, operator accountOperator, cursor string) (api.WorkUnitPage, error) {
	page, err := operator.ListAccountUnits(ctx, cursor, 32)
	var service *api.ServiceError
	if err == nil || !errors.As(err, &service) || service.Code != api.ServiceErrorCodeUnknownMethod {
		return page, err
	}
	if !accountUnitsFallbackLogged.Swap(true) {
		log.Printf("panel: the runtime lists no units of work (ListAccountUnits answered unknown_method); Activity lists each job on its own row")
	}
	jobs, err := operator.ListAccountWork(ctx, cursor, 32)
	if err != nil {
		return api.WorkUnitPage{}, err
	}
	return unitsOfOne(jobs), nil
}

// unitsOfOne shows each job of an older runtime's page as a unit of one.
func unitsOfOne(jobs api.InventoryPage) api.WorkUnitPage {
	page := api.WorkUnitPage{Outcome: jobs.Outcome, Units: []api.WorkUnit{}, Next: jobs.Next, Complete: jobs.Complete}
	for _, s := range jobs.Snapshots {
		page.Units = append(page.Units, api.WorkUnit{Head: s.Receipt.OperationID, State: s.State, Progress: s.Progress, Operations: 1, Complete: true,
			CancellationRequested: s.CancellationRequested, Label: s.Label, Waiting: s.Waiting, Failure: s.Failure})
	}
	return page
}
