package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	router "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// residentsContract is the router's service that frees a loaded model's
// memory on request.
const residentsContract = "abstraction.router/residents@1"

// freeMemory unloads model from host through residents@1 on the local
// runtime. Tests replace it.
var freeMemory = func(ctx context.Context, host, model string) (router.ResidentChange, error) {
	binding, err := panelMachine().ResolveService(ctx, residentsContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return router.ResidentChange{}, err
	}
	return router.NewResidentsClient(binding.Transport().WithContext(ctx)).Unload(host, model)
}

// freeMemoryHandler is the Models page's Free memory: one POST naming the
// row's host and model. A running answer is never cut off; the router
// answers unloading when the stop goes on past the call's time.
func (p *servicePanel) freeMemoryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST required", 405)
		return
	}
	var ask struct {
		Host  string `json:"host"`
		Model string `json:"model"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(&ask); err != nil || decoder.Decode(&extra) != io.EOF || ask.Host == "" || ask.Model == "" ||
		len(ask.Host) > 256 || len(ask.Model) > 512 || !utf8.ValidString(ask.Host) || !utf8.ValidString(ask.Model) {
		http.Error(w, "invalid request: name one host and one model", 400)
		return
	}
	ctx, done := panelCall(r)
	defer done()
	p.logAction(ctx, "models.free", map[string]string{"host": ask.Host, "model": ask.Model})
	change, err := freeMemory(ctx, ask.Host, ask.Model)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, map[string]any{"Outcome": string(change.Outcome), "Freed": change.Freed, "Reason": change.Reason})
}
