package main

import (
	"net/http"
)

// setupCancelStep is Cancel on a running Setup step: it stops the step the
// Panel names running for the component.
func (p *servicePanel) setupCancelStep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	request, ok := decodeSetupChoice(w, r)
	if !ok {
		return
	}
	if request.ComponentID == "" || !p.cancelSetupStep(request.ComponentID) {
		http.Error(w, "no running step of this package can be cancelled", http.StatusConflict)
		return
	}
	panelJSON(w, map[string]bool{"cancelled": true})
}

// setupSettleRemoval drops a removal mark an earlier release saved
// (setup.SettleRemoval); the package's files stay. Install and Try again call
// it before they continue.
func (p *servicePanel) setupSettleRemoval(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	request, ok := decodeSetupChoice(w, r)
	if !ok {
		return
	}
	if request.ComponentID == "" || request.PlanID == "" {
		http.Error(w, "the component and its plan are required", http.StatusBadRequest)
		return
	}
	if _, running := p.setupActionsNow()[request.ComponentID]; running {
		http.Error(w, "the removal is running; it finishes in a moment", http.StatusConflict)
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	current, err := setupStatus(ctx, runner, journal)
	if err != nil {
		panelError(w, err)
		return
	}
	if current.Plan.ID == "" || current.Plan.ID != request.PlanID {
		http.Error(w, "the approved setup plan changed; reload before continuing", http.StatusConflict)
		return
	}
	if _, err := runner.SettleRemoval(ctx, request.ComponentID); err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	state, err := setupStatus(ctx, runner, journal)
	if err != nil {
		panelError(w, err)
		return
	}
	state.Actions, state.Outcomes = p.setupActionsNow(), p.setupOutcomesNow()
	panelJSON(w, state)
}
