package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The Storage page's removal rows (storage STO-W16): OA's model files and
// the committed content no app uses, from the runtime operator's private
// catalogue. A row is ready once the runtime's own check of it issued a
// removal ticket; the Panel sends only that ticket. The runtime asks the
// person once whether the Panel may remove models and files.

type storageRemovalRow struct {
	Name               string `json:"name"`
	Kind               string `json:"kind"`
	Bytes              int64  `json:"bytes"`
	Target             string `json:"target,omitempty"`
	Ready              bool   `json:"ready"`
	NeedsAdministrator bool   `json:"needs_administrator,omitempty"`
	// Digest names a model file for Copy to archive (m-2).
	Digest string `json:"digest,omitempty"`
}

const removalRowLimit = 6
const nativeRemovalStore = "runtime-content"
const modelRemovalStore = "oa-models"

var storageRemovalInventoryTransport = func(ctx context.Context) (listen.FrameClient, error) {
	binding, err := panelMachine().ResolveService(ctx, facade.StorageRemovalInventoryContract,
		facade.Requirements{Scope: facade.ScopeLocal, Guarantees: []string{storageservice.RemovalInventoryGuarantee}})
	if err != nil {
		return listen.FrameClient{}, err
	}
	return binding.Transport(), nil
}
var storageRemovalTransport = func(ctx context.Context) (listen.FrameClient, error) {
	binding, err := panelMachine().ResolveService(ctx, facade.StorageRemoverContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return listen.FrameClient{}, err
	}
	return binding.Transport(), nil
}

// storageTitler names the programs of one usage read; tests replace it.
var storageTitler = func(p *servicePanel, ctx context.Context) *programTitler { return p.programTitler(ctx) }

// removalRowName is a row's name for the person: a model's file name from
// its locator, and a short name for stored content.
func removalRowName(store string, object content.Object) (string, string) {
	if store == modelRemovalStore {
		rest := strings.TrimPrefix(object.Locator, modelRemovalStore+"/")
		if _, name, ok := strings.Cut(rest, "/"); ok && name != "" {
			return name, "model"
		}
		return "Model file", "model"
	}
	return "Stored file", "file"
}

// storageRows reads one page of removal rows; tests replace it. An error
// means the list could not be read, which the page tells apart from an
// empty list.
var storageRows = readStorageRemovalRows

// errRemovalListUnread names a removal list that could not be read.
var errRemovalListUnread = errors.New("The list of removable files could not be read.")

func readStorageRemovalRows(ctx context.Context, cursor string) ([]storageRemovalRow, string, error) {
	transport, err := storageRemovalInventoryTransport(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("%w %w", errRemovalListUnread, err)
	}
	catalogue := content.NewInventorySourceClient(transport.WithContext(ctx))
	page, err := catalogue.Snapshot(cursor, removalRowLimit)
	if err != nil {
		return nil, "", fmt.Errorf("%w %w", errRemovalListUnread, err)
	}
	if page.Outcome != content.SourcePageOutcomePage || (!page.Complete && page.Continuation == "") || len(page.Stores) == 0 {
		return nil, "", fmt.Errorf("%w The inventory answered %s.", errRemovalListUnread, page.Outcome)
	}
	known := map[string]bool{}
	for _, s := range page.Stores {
		if s.Name == nativeRemovalStore || s.Name == modelRemovalStore {
			known[s.Name] = true
		}
	}
	if !known[nativeRemovalStore] {
		return nil, "", fmt.Errorf("%w The inventory lists no %s store.", errRemovalListUnread, nativeRemovalStore)
	}
	var rows []storageRemovalRow
	for _, item := range page.Objects {
		object := item.Object
		model := item.Store == modelRemovalStore
		if !known[item.Store] || !contentdigest.Valid(object.Digest) || object.Partial || object.Size < 0 ||
			!model && object.Locator != object.Digest || model && !strings.HasPrefix(object.Locator, modelRemovalStore+"/"+object.Digest) {
			continue
		}
		name, kind := removalRowName(item.Store, object)
		row := storageRemovalRow{Name: name, Kind: kind, Bytes: object.Size}
		if model {
			row.Digest = object.Digest
		}
		eligible, err := catalogue.Verify(object.Locator)
		if err == nil && len(eligible.Stores) == 1 && eligible.Stores[0].Name == item.Store {
			row.NeedsAdministrator = eligible.Outcome == content.SourcePageOutcomeForbidden &&
				eligible.Stores[0].Rule == storageservice.RemovalNeedsAdministrator
			if eligible.Outcome == content.SourcePageOutcomePage && eligible.Complete && len(eligible.Objects) == 1 {
				picked := eligible.Objects[0]
				digest, ok := storageservice.RemovalTicketDigest(picked.Object.Locator)
				if ok && digest == object.Digest && picked.Store == item.Store && picked.Object.Digest == object.Digest &&
					picked.Object.Size == object.Size && picked.Object.Modified == object.Modified {
					row.Ready, row.Target = true, picked.Object.Locator
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, page.Continuation, nil
}

// storageCandidates answers one page of removal rows.
func (p *servicePanel) storageCandidates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	if len(cursor) > 160 {
		http.Error(w, "invalid Storage continuation", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	rows, next, err := storageRows(ctx, cursor)
	if err != nil {
		slog.Warn("storage removal list unread: {cause}", "component", "panel", "cause", err)
		panelError(w, errRemovalListUnread)
		return
	}
	if rows == nil {
		rows = []storageRemovalRow{}
	}
	// The page lists again once, at recheck_ms: a row still checking then
	// has its second check, and ready rows keep their pair and ticket fresh.
	checking := false
	for _, row := range rows {
		checking = checking || !row.Ready && !row.NeedsAdministrator
	}
	panelJSON(w, struct {
		Rows      []storageRemovalRow `json:"rows"`
		Next      string              `json:"next,omitempty"`
		RecheckMS int64               `json:"recheck_ms"`
	}{rows, next, storageservice.PanelRemovalRecheck(checking).Milliseconds()})
}

type storageAppUsage struct {
	Program string `json:"program"`
	// Title is the program's name as the person reads it everywhere: its
	// registered title, OpenAbstractions' own product name, or its signed
	// description (program_titles.go). Empty leaves the page its file stem.
	Title   string `json:"title,omitempty"`
	Bytes   int64  `json:"bytes"`
	Objects int64  `json:"objects"`
}

type storageUsageView struct {
	Outcome      string            `json:"outcome"`
	Free         int64             `json:"free"`
	Floor        int64             `json:"floor"`
	Apps         []storageAppUsage `json:"apps"`
	Unattributed int64             `json:"unattributed"`
	Budget       int64             `json:"budget,omitempty"`
}

// storageUsageViewOf projects the remover's answer for the page, naming
// each program by its title (program_titles.go).
func storageUsageViewOf(out content.StoreUsageResult, titler func() *programTitler) storageUsageView {
	view := storageUsageView{Outcome: out.Outcome.String(), Apps: []storageAppUsage{}}
	if out.Usage == nil {
		return view
	}
	u := out.Usage
	view.Free, view.Floor, view.Unattributed = u.Free, u.Floor, u.Unattributed
	if u.Budget != nil {
		view.Budget = *u.Budget
	}
	names := titler()
	for _, app := range u.Applications {
		view.Apps = append(view.Apps, storageAppUsage{Program: app.Holder.Program, Title: names.deviceName(app.Holder.Program), Bytes: app.Bytes, Objects: app.Count})
	}
	return view
}

// storageUsage reads each app's share of the runtime's content and the
// disk's free space and floor (content-remover@1 Usage).
func (p *servicePanel) storageUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	transport, err := storageRemovalTransport(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	out, err := content.NewContentRemoverClient(transport.WithContext(ctx)).Usage()
	if err != nil {
		panelError(w, err)
		return
	}
	view := storageUsageViewOf(out, func() *programTitler { return storageTitler(p, ctx) })
	panelJSON(w, view)
}

func (p *servicePanel) storageRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	// Destructive calls require the in-window header rather than a key in
	// the URL, which can be sent by a navigation or form.
	if r.Header.Get("X-Panel-Key") == "" {
		http.Error(w, "panel key header required", http.StatusForbidden)
		return
	}
	var body struct {
		Target string `json:"target"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		http.Error(w, "one committed content selection is required", http.StatusBadRequest)
		return
	}
	if _, ok := storageservice.RemovalTicketDigest(body.Target); !ok {
		http.Error(w, "one committed content selection is required", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	transport, err := storageRemovalTransport(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	out, err := content.NewContentRemoverClient(transport.WithContext(ctx)).Remove(body.Target)
	if err != nil {
		panelError(w, err)
		return
	}
	var holders []string
	for _, holder := range out.Holders {
		if holder.Program != "" {
			holders = append(holders, holder.Program)
		}
	}
	panelJSON(w, struct {
		Outcome string   `json:"outcome"`
		Holders []string `json:"holders,omitempty"`
	}{out.Outcome.String(), holders})
}
