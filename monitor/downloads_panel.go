package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"unicode/utf8"

	operators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	facade "github.com/openabstractions/abstraction-facade/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// downloadsFallbackLogged keeps the Downloads page's fallback to Activity's
// units to one log line per Panel process.
var downloadsFallbackLogged atomic.Bool

// downloadWork is what the Downloads page reads and changes, each through a
// generated client: the download operator lists downloads and raises one
// (abstraction-download DL-O2, DL-O3), and the job operator pauses, resumes
// and cancels a unit and lists units for an older runtime (JOB-A21, JOB-Y10).
// The runtime decides every call by a rights rule; the Panel adds none.
type downloadWork interface {
	ListDownloads(ctx context.Context, cursor string, limit int64) (operators.DownloadPage, error)
	ReadDownloadDetails(ctx context.Context, heads []string) (operators.DownloadDetailsPage, error)
	RaiseOperation(ctx context.Context, id string) (api.OperatorIntent, error)
	RestartOperation(ctx context.Context, id string) (operators.RestartResult, error)
	DeletePartial(ctx context.Context, id string) (operators.DeletePartialResult, error)
	PauseOperation(ctx context.Context, id string) (api.OperatorIntent, error)
	ResumeOperation(ctx context.Context, id string) (api.OperatorIntent, error)
	CancelOperation(ctx context.Context, id string) (api.OperatorCancellation, error)
	ListAccountUnits(ctx context.Context, cursor string) (api.WorkUnitPage, error)
}

// machineDownloads resolves the person's operators on the local runtime for
// each call: the download operator and the job operator's Pause and Resume
// through the generic resolver and their generated clients, Cancel and the
// units listing through the job operator client.
type machineDownloads struct{}

func localOperators() facade.Requirements { return facade.Requirements{Scope: facade.ScopeLocal} }

// downloadOperator is the generated client of abstraction.download/operator@1
// on the local runtime, its calls carrying ctx.
func downloadOperator(ctx context.Context) (*operators.DownloadOperatorClient, error) {
	binding, err := panelMachine().ResolveService(ctx, facade.DownloadOperatorContract, localOperators())
	if err != nil {
		return nil, err
	}
	return operators.NewDownloadOperatorClient(binding.Transport().WithContext(ctx)), nil
}

// jobOperator is the generated client of abstraction.job/operator@1 on the
// local runtime, its calls carrying ctx.
func jobOperator(ctx context.Context) (*api.JobOperatorClient, error) {
	binding, err := panelMachine().ResolveService(ctx, facade.JobOperatorContract, localOperators())
	if err != nil {
		return nil, err
	}
	return api.NewJobOperatorClient(binding.Transport().WithContext(ctx)), nil
}

func (machineDownloads) ListDownloads(ctx context.Context, cursor string, limit int64) (operators.DownloadPage, error) {
	operator, err := downloadOperator(ctx)
	if err != nil {
		return operators.DownloadPage{}, err
	}
	return operator.ListDownloads(cursor, limit)
}

func (machineDownloads) ReadDownloadDetails(ctx context.Context, heads []string) (operators.DownloadDetailsPage, error) {
	operator, err := downloadOperator(ctx)
	if err != nil {
		return operators.DownloadDetailsPage{}, err
	}
	return operator.ReadDownloadDetails(heads)
}

func (machineDownloads) RaiseOperation(ctx context.Context, id string) (api.OperatorIntent, error) {
	operator, err := downloadOperator(ctx)
	if err != nil {
		return api.OperatorIntent{}, err
	}
	return operator.RaiseOperation(id)
}

func (machineDownloads) RestartOperation(ctx context.Context, id string) (operators.RestartResult, error) {
	operator, err := downloadOperator(ctx)
	if err != nil {
		return operators.RestartResult{}, err
	}
	return operator.RestartOperation(id)
}

func (machineDownloads) DeletePartial(ctx context.Context, id string) (operators.DeletePartialResult, error) {
	operator, err := downloadOperator(ctx)
	if err != nil {
		return operators.DeletePartialResult{}, err
	}
	return operator.DeletePartial(id)
}

func (machineDownloads) PauseOperation(ctx context.Context, id string) (api.OperatorIntent, error) {
	operator, err := jobOperator(ctx)
	if err != nil {
		return api.OperatorIntent{}, err
	}
	return operator.PauseOperation(id)
}

func (machineDownloads) ResumeOperation(ctx context.Context, id string) (api.OperatorIntent, error) {
	operator, err := jobOperator(ctx)
	if err != nil {
		return api.OperatorIntent{}, err
	}
	return operator.ResumeOperation(id)
}

func (machineDownloads) CancelOperation(ctx context.Context, id string) (api.OperatorCancellation, error) {
	operator, err := panelMachine().ResolveJobOperator(ctx, localOperators())
	if err != nil {
		return api.OperatorCancellation{}, err
	}
	return operator.WithContext(ctx).CancelOperation(id)
}

func (machineDownloads) ListAccountUnits(ctx context.Context, cursor string) (api.WorkUnitPage, error) {
	operator, err := panelMachine().ResolveJobOperator(ctx, localOperators())
	if err != nil {
		return api.WorkUnitPage{}, err
	}
	return accountUnits(operator.WithContext(ctx), cursor)
}

// downloadsView is one page of the Downloads page. Activity is true when the
// runtime predates the download operator: Rows are then Activity's units of
// work, with no app, class, rate, ETA or reason, and only Cancel applies.
type downloadsView struct {
	Outcome  api.InventoryOutcome
	Rows     []downloadRowView
	Next     string
	Complete bool
	Activity bool `json:",omitempty"`
}

// downloadRowView is one row with its details (DL-O6). A runtime that reads
// no details leaves them zero.
type downloadRowView struct {
	operators.DownloadRow
	UpdatedAt    string
	Digest       string
	PartialBytes int64
	Source       string
}

// downloadAction is one button press on a Downloads row.
type downloadAction struct {
	Operation string `json:"operation"`
	Action    string `json:"action"`
}

// downloadsHandler serves the Downloads page's reads and buttons
// (decisions/RULINGS-2026-11-23-downloads-page.md, ruling 6). A grouped
// row's jobs are read through /account-work?unit= (accountWork).
//
//	GET  /downloads/rows?cursor=C   a downloadsView
//	POST /downloads/rows            {"operation": ID, "action": "pause|resume|cancel|raise"}
//	                                answers {"Outcome": word}
func (p *servicePanel) downloadsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	work := p.downloads
	if work == nil {
		work = machineDownloads{}
	}
	if r.Method == "GET" {
		cursor := r.URL.Query().Get("cursor")
		if len(cursor) > 128 || !utf8.ValidString(cursor) {
			http.Error(w, "invalid downloads cursor", 400)
			return
		}
		ctx, done := panelCall(r)
		defer done()
		view, err := listDownloads(ctx, work, cursor)
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, view)
		return
	}
	var action downloadAction
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(&action); err != nil || decoder.Decode(&extra) != io.EOF || action.Operation == "" || len(action.Operation) > 128 || !utf8.ValidString(action.Operation) ||
		!slices.Contains([]string{"pause", "resume", "cancel", "raise", "restart", "delete"}, action.Action) {
		http.Error(w, "invalid download action: name one operation id and pause, resume, cancel, raise, restart or delete", 400)
		return
	}
	ctx, done := panelCall(r)
	defer done()
	p.logAction(ctx, "download."+action.Action, map[string]string{"operation.id": action.Operation})
	var (
		outcome fmtWord
		err     error
	)
	switch action.Action {
	case "cancel":
		var result api.OperatorCancellation
		result, err = work.CancelOperation(ctx, action.Operation)
		outcome = result.Outcome
	case "pause":
		var result api.OperatorIntent
		result, err = work.PauseOperation(ctx, action.Operation)
		outcome = result.Outcome
	case "resume":
		var result api.OperatorIntent
		result, err = work.ResumeOperation(ctx, action.Operation)
		outcome = result.Outcome
	case "raise":
		var result api.OperatorIntent
		result, err = work.RaiseOperation(ctx, action.Operation)
		outcome = result.Outcome
	case "restart":
		var result operators.RestartResult
		if result, err = work.RestartOperation(ctx, action.Operation); err == nil {
			panelJSON(w, map[string]any{"Outcome": string(result.Outcome), "Operation": result.Operation, "KeptBytes": result.KeptBytes, "Reason": result.Reason})
			return
		}
	case "delete":
		var result operators.DeletePartialResult
		if result, err = work.DeletePartial(ctx, action.Operation); err == nil {
			panelJSON(w, map[string]any{"Outcome": string(result.Outcome), "Freed": result.Freed, "Reason": result.Reason})
			return
		}
	}
	if err != nil && olderDownloadRuntime(err) {
		// A runtime that serves no Pause, Resume or Download now cannot do
		// it for this row: the button's answer is unsupported.
		panelJSON(w, map[string]string{"Outcome": api.OperatorIntentOutcomeUnsupported.String()})
		return
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, map[string]string{"Outcome": outcome.String()})
}

// fmtWord is an outcome enum read as its wire word.
type fmtWord interface{ String() string }

// listDownloads reads one page of downloads. A runtime that predates the
// download operator answers with Activity's units of work instead, with one
// log line per process.
func listDownloads(ctx context.Context, work downloadWork, cursor string) (downloadsView, error) {
	page, err := work.ListDownloads(ctx, cursor, 32)
	if err == nil {
		view := downloadsView{Outcome: page.Outcome, Rows: []downloadRowView{}, Next: page.Next, Complete: page.Complete}
		heads := make([]string, 0, len(page.Rows))
		for _, row := range page.Rows {
			heads = append(heads, row.Head)
		}
		details := readDownloadDetails(ctx, work, heads)
		for _, row := range page.Rows {
			view.Rows = append(view.Rows, withDetails(row, details[row.Head]))
		}
		return view, nil
	}
	if !olderDownloadRuntime(err) {
		return downloadsView{}, err
	}
	if !downloadsFallbackLogged.Swap(true) {
		slog.Warn("the runtime lists no downloads (abstraction.download/operator@1 answered {cause}); Downloads shows Activity's units of work", "component", "panel", "cause", err)
	}
	units, err := work.ListAccountUnits(ctx, cursor)
	if err != nil {
		return downloadsView{}, err
	}
	view := downloadsView{Outcome: units.Outcome, Rows: []downloadRowView{}, Next: units.Next, Complete: units.Complete, Activity: true}
	for _, u := range units.Units {
		view.Rows = append(view.Rows, downloadRowView{DownloadRow: operators.DownloadRow{Head: u.Head, Group: u.Group, State: u.State, Progress: u.Progress, Operations: u.Operations, Complete: u.Complete,
			CancellationRequested: u.CancellationRequested, Label: u.Label, Failure: u.Failure}})
	}
	return view, nil
}

// withDetails is row with the details read for it.
func withDetails(row operators.DownloadRow, d operators.DownloadDetails) downloadRowView {
	return downloadRowView{DownloadRow: row, UpdatedAt: d.UpdatedAt, Digest: d.Digest, PartialBytes: d.PartialBytes, Source: d.Source}
}

// downloadDetailsBatch is the most heads one ReadDownloadDetails call names.
const downloadDetailsBatch = 64

// downloadDetailsMissingLogged keeps a runtime without details to one log
// line per Panel process.
var downloadDetailsMissingLogged atomic.Bool

// readDownloadDetails reads the details of the units with these heads. A
// runtime that reads none, or a read that fails, leaves rows without
// details, with one log line.
func readDownloadDetails(ctx context.Context, work downloadWork, heads []string) map[string]operators.DownloadDetails {
	out := map[string]operators.DownloadDetails{}
	for chunk := range slices.Chunk(heads, downloadDetailsBatch) {
		page, err := work.ReadDownloadDetails(ctx, chunk)
		if err == nil && page.Outcome != api.InventoryOutcomePage {
			err = errors.New(page.Outcome.String())
		}
		switch {
		case err != nil && olderDownloadRuntime(err):
			if !downloadDetailsMissingLogged.Swap(true) {
				slog.Info("the runtime reads no download details ({cause}); Downloads shows its rows without them", "component", "panel", "cause", err)
			}
			return out
		case err != nil:
			slog.Warn("the download details could not be read: {cause}", "component", "panel", "cause", err)
			return out
		}
		for _, d := range page.Details {
			out[d.Head] = d
		}
	}
	return out
}

// olderDownloadRuntime is an answer from a runtime that serves no download
// operator, or no Pause or Resume: the generated dispatcher's unknown_method
// or unknown_service, or a resolver that holds no provider of the contract.
func olderDownloadRuntime(err error) bool {
	var download *operators.ServiceError
	if errors.As(err, &download) {
		return download.Code == operators.ServiceErrorCodeUnknownMethod || download.Code == operators.ServiceErrorCodeUnknownService
	}
	var job *api.ServiceError
	if errors.As(err, &job) {
		return job.Code == api.ServiceErrorCodeUnknownMethod || job.Code == api.ServiceErrorCodeUnknownService
	}
	var resolution *facade.ResolutionError
	if errors.As(err, &resolution) {
		return resolution.Status == "unavailable" || resolution.Status == "incompatible"
	}
	return false
}
