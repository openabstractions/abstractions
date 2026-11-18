package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	identity "github.com/openabstractions/abstraction-identity"
	inferencewire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// inferenceHostEdit is one host change the person made on the inference page.
type inferenceHostEdit struct {
	Edit     string            `json:"edit"`
	Revision string            `json:"revision"`
	Host     iclient.HostEntry `json:"host"`
	Name     string            `json:"name"`
}

// inferenceKeyEdit issues or revokes the gateway window key of one program.
type inferenceKeyEdit struct {
	Edit       string `json:"edit"`
	Program    string `json:"program"`
	Credential string `json:"credential"`
}

var inferenceName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func (e inferenceHostEdit) valid() bool {
	if !rightsText(e.Revision, 128) {
		return false
	}
	switch e.Edit {
	case "add":
		h := e.Host
		return inferenceName.MatchString(h.Name) && rightsText(h.Kind, 128) && rightsText(h.Base, 2048) &&
			(h.Credential == "" || validCredentialName(h.Credential)) && (h.Ceiling == nil || h.Ceiling.TokensPerDay >= 0 && h.Ceiling.MicrosPerDay >= 0)
	case "remove":
		return inferenceName.MatchString(e.Name)
	}
	return false
}

func (e inferenceKeyEdit) valid() bool {
	program := rightsText(e.Program, 4096) && identity.ValidSubjectProgram(e.Program)
	switch e.Edit {
	case "issue":
		return program && (e.Credential == "" || validCredentialName(e.Credential))
	case "revoke":
		return program && e.Credential == ""
	}
	return false
}

// inferenceRoutes serves the Models page through the router's public model
// offers and the inference operator's server, key, gateway and audit calls.
// Each service decides this Panel's permission at its own boundary.
func (p *servicePanel) inferenceRoutes(mux *http.ServeMux, key string) {
	mux.HandleFunc("/inference", panelHTMLPage(key, "inference", "Models", inferencePage))
	mux.HandleFunc("/inference/hosts", guard(key, p.inferenceHosts))
	mux.HandleFunc("/inference/models", guard(key, p.inferenceModels))
	mux.HandleFunc("/inference/library", guard(key, p.inferenceLibrary))
	mux.HandleFunc("/inference/speeds/observe", guard(key, p.observeSpeedsHandler))
	mux.HandleFunc("/inference/offer-download", guard(key, p.inferenceOfferDownload))
	mux.HandleFunc("/inference/modalities", guard(key, p.inferenceModalities))
	mux.HandleFunc("/inference/folder", guard(key, p.inferenceFolder))
	mux.HandleFunc("/inference/keys", guard(key, p.inferenceKeys))
	mux.HandleFunc("/inference/audit", guard(key, p.inferenceAudit))
	mux.HandleFunc("/inference/requests", guard(key, p.inferenceRequests))
	mux.HandleFunc("/inference/gateway", guard(key, p.inferenceGateway))
	mux.HandleFunc("/inference/standard-port", guard(key, p.inferenceStandardPort))
}

// inferenceModalities drains the service's stable pages within the existing call
// deadline. A refusal or changed catalogue discards every collected page.
func (p *servicePanel) inferenceModalities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", 405)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	router, err := panelMachine().ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	modalities := []string{}
	cursor := ""
	seen := map[string]bool{}
	for {
		page, err := router.WithContext(ctx).Modalities(cursor, 64)
		if err != nil {
			panelError(w, err)
			return
		}
		if page.Outcome != routerwire.ModalityOutcomePage {
			status := http.StatusServiceUnavailable
			if page.Outcome == routerwire.ModalityOutcomeForbidden || page.Outcome == routerwire.ModalityOutcomeNotPermitted {
				status = http.StatusForbidden
			}
			http.Error(w, "router uses: "+page.Outcome.String(), status)
			return
		}
		modalities = append(modalities, page.Modalities...)
		if page.Complete {
			panelJSON(w, map[string]any{"modalities": modalities})
			return
		}
		if len(page.Modalities) == 0 || page.Next == "" || seen[page.Next] {
			http.Error(w, "router uses unavailable", 503)
			return
		}
		seen[page.Next] = true
		cursor = page.Next
	}
}

// inferenceFolder selects a path only. Preview and explicit confirmation keep
// the existing model-folder registration and approval boundary.
func (p *servicePanel) inferenceFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	p.mu.Lock()
	pick := p.directoryPicker
	p.mu.Unlock()
	if pick == nil {
		panelJSON(w, map[string]any{"available": false})
		return
	}
	path, err := pick(r.Context())
	if err != nil {
		panelError(w, err)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	panelJSON(w, map[string]any{"available": true, "path": path})
}

// inferenceModels projects the router's current offer for one modality.
// The router owns family folding, server availability and context limits.
func (p *servicePanel) inferenceModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	profile := r.URL.Query().Get("profile")
	if profile == "" {
		profile = "chat"
	}
	if !rightsText(profile, 128) {
		http.Error(w, "invalid modality", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	router, err := panelMachine().ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	snapshot, err := router.WithContext(ctx).Offer(routerclient.OfferRequest{Profile: profile, Placement: routerwire.PlacementAny})
	if err != nil {
		panelError(w, err)
		return
	}
	if snapshot.Outcome != routerwire.OfferOutcomeOffered {
		status := http.StatusServiceUnavailable
		if snapshot.Outcome == routerwire.OfferOutcomeForbidden || snapshot.Outcome == routerwire.OfferOutcomeNotPermitted {
			status = http.StatusForbidden
		} else if snapshot.Outcome == routerwire.OfferOutcomeInvalid {
			status = http.StatusBadRequest
		}
		http.Error(w, "router offer: "+snapshot.Outcome.String(), status)
		return
	}
	if profile == "image" {
		picks := map[string]string{}
		for _, offer := range snapshot.Offers {
			pick, err := router.WithContext(ctx).Pick(routerclient.PickRequest{Model: offer.Family, Profile: profile})
			if err != nil {
				panelError(w, err)
				return
			}
			picks[offer.Family] = pick.Decision.Verdict
		}
		panelJSON(w, struct {
			routerwire.OfferSnapshot
			Picks map[string]string
		}{snapshot, picks})
		return
	}
	panelJSON(w, snapshot)
}

// inferenceGatewayEdit opens or closes the gateway window at the listed
// setting revision.
type inferenceGatewayEdit struct {
	Revision string `json:"revision"`
	Open     bool   `json:"open"`
	Address  string `json:"address"`
}

var gatewayEditAddress = regexp.MustCompile(`^127\.0\.0\.1:[1-9][0-9]{0,4}$`)

func (e inferenceGatewayEdit) valid() bool {
	return rightsText(e.Revision, 128) && (e.Address == "" || gatewayEditAddress.MatchString(e.Address))
}

// inferenceGateway reads the gateway window setting, or writes it through
// operator@1 SetGateway, which the runtime applies before replying.
func (p *servicePanel) inferenceGateway(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var edit inferenceGatewayEdit
	if r.Method == "POST" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&edit); err != nil || !edit.valid() {
			http.Error(w, "invalid gateway edit", 400)
			return
		}
	}
	ctx, cancel := panelCall(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	var result any
	if r.Method == "GET" {
		result, err = operator.WithContext(ctx).Gateway()
	} else {
		p.logAction(ctx, "inference.gateway.set", map[string]string{"inference.gateway.open": strconv.FormatBool(edit.Open), "inference.gateway.address": edit.Address, "inference.revision": edit.Revision})
		result, err = operator.WithContext(ctx).SetGateway(edit.Revision, edit.Open, edit.Address)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

// inferenceStandardPortEdit sets the standard-port setting at the listed
// revision: the standard port switch and the extension origins.
type inferenceStandardPortEdit struct {
	Revision         string   `json:"revision"`
	StandardPort     bool     `json:"standard_port"`
	ExtensionOrigins []string `json:"extension_origins"`
}

func (e inferenceStandardPortEdit) valid() bool {
	if !rightsText(e.Revision, 128) || len(e.ExtensionOrigins) > 16 {
		return false
	}
	for _, origin := range e.ExtensionOrigins {
		if !rightsText(origin, 128) {
			return false
		}
	}
	return true
}

// inferenceStandardPort reads the standard-port setting, or writes it through
// operator@1 SetOllama, which the runtime applies before replying. The
// runtime refuses an origin that is not exactly one extension origin.
func (p *servicePanel) inferenceStandardPort(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var edit inferenceStandardPortEdit
	if r.Method == "POST" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&edit); err != nil || !edit.valid() {
			http.Error(w, "invalid standard port edit", 400)
			return
		}
	}
	ctx, cancel := panelCall(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	var result any
	if r.Method == "GET" {
		result, err = readStandardPort(ctx, operator)
	} else {
		if edit.ExtensionOrigins == nil {
			edit.ExtensionOrigins = []string{}
		}
		p.logAction(ctx, "inference.standard_port.set", map[string]string{"inference.standard_port": strconv.FormatBool(edit.StandardPort),
			"inference.extension_origins": strings.Join(edit.ExtensionOrigins, " "), "inference.revision": edit.Revision})
		result, err = operator.WithContext(ctx).SetOllama(edit.Revision, edit.StandardPort, edit.ExtensionOrigins)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

func (p *servicePanel) inferenceHosts(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var edit inferenceHostEdit
	if r.Method == "POST" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&edit); err != nil || !edit.valid() {
			http.Error(w, "invalid model server edit", 400)
			return
		}
	}
	ctx, cancel := panelCall(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	var result any
	switch edit.Edit {
	case "":
		result, err = operator.WithContext(ctx).Hosts()
	case "add":
		p.logAction(ctx, "inference.host.add", map[string]string{"inference.host": edit.Host.Name, "inference.revision": edit.Revision})
		result, err = operator.WithContext(ctx).AddHost(edit.Revision, edit.Host)
	case "remove":
		p.logAction(ctx, "inference.host.remove", map[string]string{"inference.host": edit.Name, "inference.revision": edit.Revision})
		result, err = operator.WithContext(ctx).RemoveHost(edit.Revision, edit.Name)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

func (p *servicePanel) inferenceKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var edit inferenceKeyEdit
	if r.Method == "POST" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&edit); err != nil || !edit.valid() {
			http.Error(w, "invalid key edit", 400)
			return
		}
	}
	ctx, cancel := panelCall(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	var result any
	switch edit.Edit {
	case "":
		result, err = operator.WithContext(ctx).Keys()
	case "issue":
		// The key itself is never logged; the page shows it once.
		p.logAction(ctx, "inference.key.issue", map[string]string{"inference.program": edit.Program, "inference.credential": edit.Credential})
		w.Header().Set("Cache-Control", "no-store")
		var issued iclient.KeyIssued
		issued, err = operator.WithContext(ctx).IssueKey(edit.Program, edit.Credential)
		result = mintedKeyView(issued)
	case "revoke":
		p.logAction(ctx, "inference.key.revoke", map[string]string{"inference.program": edit.Program})
		result, err = operator.WithContext(ctx).RevokeKey(edit.Program)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

// mintedKeyView is an issued key as the page shows it once: a key minted for
// a script host carries the script-host warning's sentence (architect ruling
// 40, 2026-11-24), shown beside the key.
func mintedKeyView(issued iclient.KeyIssued) any {
	if issued.Record == nil {
		return issued
	}
	_, sentence, ok := asks.ScriptHostWarning(issued.Record.Program, asks.Publisher{})
	if !ok {
		return issued
	}
	return struct {
		iclient.KeyIssued
		Warning string
	}{issued, sentence}
}

func (p *servicePanel) inferenceAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "GET required", 405)
		return
	}
	cursor, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	if raw := r.URL.Query().Get("cursor"); raw == "" {
		cursor, err = 0, nil
	} else if len(raw) > 20 || !utf8.ValidString(raw) || strings.HasPrefix(raw, "-") {
		err = strconv.ErrSyntax
	}
	if err != nil {
		http.Error(w, "invalid audit cursor", 400)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	page, err := operator.WithContext(ctx).Audit(cursor, 64)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, page)
}

func (p *servicePanel) inferenceRequests(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "GET required", 405)
		return
	}
	raw := r.URL.Query().Get("cursor")
	cursor, err := strconv.ParseInt(raw, 10, 64)
	if raw == "" {
		cursor, err = 0, nil
	} else if len(raw) > 20 || !utf8.ValidString(raw) || strings.HasPrefix(raw, "-") {
		err = strconv.ErrSyntax
	}
	if err != nil {
		http.Error(w, "invalid request cursor", 400)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	page, err := operator.WithContext(ctx).Requests(cursor, 64)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, page)
}

// readStandardPort is operator@1's standard-port read.
func readStandardPort(ctx context.Context, operator *inferencewire.OperatorClient) (any, error) {
	state, err := operator.WithContext(ctx).Ollama()
	return state, err
}
