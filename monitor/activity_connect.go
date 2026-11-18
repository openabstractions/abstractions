package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rights "github.com/openabstractions/abstraction-rights/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const connectUndoTooMany = "Too many changes to undo in one step. Remove the rules on the app's page."
const connectUndoIncomplete = "The complete record of these changes is unavailable."
const connectUndoReplaced = "This change has no Undo any more."

type connectUndoRef struct {
	at   int64
	line string
}

type connectUndoRecord struct {
	origin string
	digest string
	count  int
}

type connectUndoHistory struct {
	parts   grants.ConnectActivityIndex
	commits map[connectUndoRef]connectUndoRecord
	moves   map[string][]string
	// latest is each app's most recent Connect: only its Undo stands, as a
	// later Connect replaces the earlier one's receipt.
	latest map[string]connectUndoLatest
}

type connectUndoLatest struct {
	at     int64
	origin string
}

func newConnectUndoHistory() *connectUndoHistory {
	return &connectUndoHistory{
		parts:   make(grants.ConnectActivityIndex),
		commits: make(map[connectUndoRef]connectUndoRecord),
		moves:   make(map[string][]string),
		latest:  make(map[string]connectUndoLatest),
	}
}

func (h *connectUndoHistory) observe(record logwire.Record) {
	attrs := record.Attrs
	origin, digest := attrs[grants.ConnectActivityOrigin], attrs[grants.ConnectActivityDigest]
	switch attrs["oa_event"] {
	case grants.ConnectActivityPieceEvent:
		h.parts.Observe(attrs)
	case grants.ConnectActivityMoveEvent, grants.ConnectActivityAddEvent:
		if origin != "" {
			h.moves[origin] = append(h.moves[origin], digest)
		}
	case grants.ConnectActivityEvent:
		at, err := time.Parse(time.RFC3339Nano, record.Time)
		count, countErr := strconv.Atoi(attrs["count"])
		if err == nil && countErr == nil && origin != "" && attrs["line"] != "" &&
			count > 0 && count <= rights.MaxConnectRules {
			h.commits[connectUndoRef{at: at.UnixMilli(), line: attrs["line"]}] = connectUndoRecord{origin, digest, count}
			app, _, _ := strings.Cut(origin, "/")
			if last, ok := h.latest[app]; !ok || at.UnixMilli() > last.at {
				h.latest[app] = connectUndoLatest{at.UnixMilli(), origin}
			}
		}
	}
}

func (h *connectUndoHistory) keys(ref connectUndoRef) ([]wire.SelectorRuleKey, string) {
	saved, ok := h.commits[ref]
	if !ok {
		return nil, connectUndoIncomplete
	}
	app, _, _ := strings.Cut(saved.origin, "/")
	if last, ok := h.latest[app]; ok && last.origin != saved.origin {
		return nil, connectUndoReplaced
	}
	initial, ok := h.parts.Keys(saved.digest, saved.origin)
	if !ok || len(initial) != saved.count {
		return nil, connectUndoIncomplete
	}
	keys := append([]wire.SelectorRuleKey(nil), initial...)
	seen := make(map[string]bool, len(keys))
	for i := range keys {
		seen[string(wire.EncodeSelectorRuleKey(&keys[i]))] = true
	}
	for _, digest := range h.moves[saved.origin] {
		moved, ok := h.parts.Keys(digest, saved.origin)
		if !ok {
			return nil, connectUndoIncomplete
		}
		for i := range moved {
			id := string(wire.EncodeSelectorRuleKey(&moved[i]))
			if !seen[id] {
				seen[id] = true
				keys = append(keys, moved[i])
				if len(keys) > rights.MaxConnectRules {
					return nil, connectUndoTooMany
				}
			}
		}
	}
	return keys, ""
}

func readConnectUndoHistory(ctx context.Context) (*connectUndoHistory, error) {
	reader, target, err := messageActivityHistory(ctx)
	if err != nil {
		return nil, err
	}
	history, cursor := newConnectUndoHistory(), ""
	for range elevatedActivityPages {
		page, err := reader.Read(target, cursor, 64, 65536)
		if err != nil {
			return nil, err
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return nil, errors.New("the activity history is " + page.Outcome.String())
		}
		for _, record := range page.Records {
			history.observe(record)
		}
		if page.AtEnd || page.Next == "" || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	return history, nil
}

func (p *servicePanel) undoConnectActivity(ctx context.Context, w http.ResponseWriter, undo activityUndo) {
	history, err := readConnectUndoHistory(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	keys, reason := history.keys(connectUndoRef{at: undo.At, line: undo.Line})
	if reason != "" {
		p.logAction(ctx, "rights.connect_undo_unavailable", map[string]string{"reason": reason, "line": undo.Line})
		http.Error(w, reason, http.StatusConflict)
		return
	}
	operator, err := panelMachine().ResolveRightsOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	page, err := operator.ListSelectorRulesContext(ctx, "", 1)
	if err != nil {
		panelError(w, err)
		return
	}
	if page.Outcome != wire.PolicyPageOutcomePage {
		panelError(w, fmt.Errorf("the saved permissions are %s", page.Outcome))
		return
	}
	edit, err := operator.EditSelectorRulesContext(ctx, wire.SelectorRulesEdit{ExpectedRevision: page.Revision, Remove: keys})
	if err != nil {
		panelError(w, err)
		return
	}
	if edit.Outcome == wire.PolicyEditOutcomeConflict {
		http.Error(w, "The permissions or their registered paths changed. Refresh Activity and try again.", http.StatusConflict)
		return
	}
	if edit.Outcome != wire.PolicyEditOutcomeApplied {
		panelError(w, fmt.Errorf("Connect could not be undone: %s", edit.Outcome))
		return
	}
	p.logAction(ctx, "rights.connect_undo", map[string]string{"removed": strconv.FormatInt(edit.Removed, 10), "kept": strconv.FormatInt(edit.Kept, 10)})
	message := fmt.Sprintf("Removed %d permissions.", edit.Removed)
	if edit.Kept != 0 {
		message += fmt.Sprintf(" Kept %d rules you changed.", edit.Kept)
	}
	panelJSON(w, map[string]string{"message": message})
}
