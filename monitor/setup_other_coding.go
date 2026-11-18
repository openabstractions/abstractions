package main

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// otherCodingModel is one catalogue coding model beside the recommended one,
// with the state of its download.
type otherCodingModel struct {
	Plan   setup.ModelPlan   `json:"plan"`
	Status setup.ModelStatus `json:"status"`
}

func otherCodingPlan(id string) (setup.ModelPlan, bool) {
	for _, plan := range setup.OtherCodingModelPlans() {
		if plan.ID == id {
			return plan, true
		}
	}
	return setup.ModelPlan{}, false
}

// otherCodingController downloads one other coding model into the coding
// model folder, so the model list shows it beside the recommended one. Each
// model keeps its own download journal.
func (p *servicePanel) otherCodingController(plan setup.ModelPlan) (setup.ModelController, error) {
	home, err := setup.CurrentHome()
	if err != nil {
		return setup.ModelController{}, err
	}
	if home.Isolated {
		return setup.ModelController{}, errors.New("coding-model Setup requires the installed runtime's user state")
	}
	root := filepath.Join(home.Data, "models", "coding")
	return setup.ModelController{Plan: &plan, JournalPath: filepath.Join(home.Config, "coding-model-"+plan.ID[:16]+".json"),
		StageDir: root, ProviderRoot: root, LocalResults: true, Transfer: setup.PublicTransfer{LocalOnly: true}}, nil
}

// setupOtherCodingModels lists every other catalogue coding model with its
// download state (GET) and starts, checks or retries one download (POST).
func (p *servicePanel) setupOtherCodingModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		models := []otherCodingModel{}
		for _, plan := range setup.OtherCodingModelPlans() {
			model := otherCodingModel{Plan: plan, Status: setup.ModelStatus{Plan: plan}}
			if c, err := p.otherCodingController(plan); err == nil {
				if status, err := c.Status(ctx); err == nil {
					model.Status = status
				}
			}
			models = append(models, model)
		}
		panelJSON(w, struct {
			Models []otherCodingModel `json:"models"`
		}{models})
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	var request struct {
		Action   string              `json:"action"`
		Confirm  bool                `json:"confirm"`
		Approval setup.ModelApproval `json:"approval"`
	}
	if !decodeModelHostJSON(w, r, &request, 4096) {
		return
	}
	// Every mutation binds the displayed source, bytes and license identity.
	plan, ok := otherCodingPlan(request.Approval.PlanID)
	if !ok || !request.Confirm || request.Approval.DownloadBytes != plan.DownloadBytes || request.Approval.PeakBytes != plan.PeakBytes || !slices.Equal(request.Approval.Licenses, plan.Licenses) {
		http.Error(w, "approve the exact coding-model download first", http.StatusBadRequest)
		return
	}
	c, err := p.otherCodingController(plan)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	var status setup.ModelStatus
	switch request.Action {
	case "start":
		status, err = c.StartAccepted(ctx, request.Approval)
	case "check":
		status, err = c.Advance(ctx, "coding")
	case "retry":
		status, err = c.Retry(ctx, "coding")
	default:
		http.Error(w, "unknown coding-model action", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "Download not confirmed: "+err.Error()+". Try again to reconcile the same saved work.", http.StatusConflict)
		return
	}
	panelJSON(w, otherCodingModel{Plan: plan, Status: status})
}
