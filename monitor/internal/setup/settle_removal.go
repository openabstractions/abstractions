package setup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"reflect"

	"github.com/openabstractions/abstraction-cas/go"
)

// rootGone reports whether root no longer exists.
func rootGone(root string) bool {
	_, err := os.Lstat(root)
	return errors.Is(err, fs.ErrNotExist)
}

// SettleRemoval drops the removal mark an earlier release saved (owner,
// 2026-12-05: native-archive folders get no Remove; their files stay). The
// caller checks that no Setup step for the component runs. The checked engine saves
// Failed. An installed or uncertain package whose receipt and registered
// program are intact is installed. An installed one whose folder is gone is
// Failed, and Try again installs it; one whose files changed stays
// installed. An uncertain one stays uncertain for its own retry. Any other
// phase keeps its phase. Nothing is deleted and nothing is registered.
func (r Runner) SettleRemoval(ctx context.Context, componentID string) (Status, error) {
	state, err := r.Journal.Load(ctx)
	if err != nil {
		return Status{}, err
	}
	if state.Plan.ID == "" || state.ApprovedPlanID != state.Plan.ID {
		return Status{}, errors.New("setup plan has not been approved")
	}
	effect := state.Effects[componentID]
	if !effect.Removing {
		return r.status(ctx, state), nil
	}
	reason := "The interrupted removal was stopped; the package stays as it was"
	phase := effect.Phase
	if isCheckedEngine(componentID) {
		if _, ok := planComponent(state.Plan, componentID); !ok {
			return r.status(ctx, state), errors.New("component is not part of the approved setup plan")
		}
		phase, reason = Failed, checkedSettledReason
	} else if phase == Installed || phase == Uncertain {
		component, ok := planComponent(state.Plan, componentID)
		if !ok || component.Artifact == nil {
			return r.status(ctx, state), errors.New("component has no reviewed release artifact")
		}
		root, err := installPath(*component.Artifact)
		if err != nil {
			return r.status(ctx, state), err
		}
		// The package's receipt and the program its registration names.
		_, receiptErr := matchingReceiptContext(ctx, *component.Artifact, root)
		intact := receiptErr == nil && (component.Artifact.ApplicationProgram == "" || verifyInstalledPath(root, component.Artifact.ApplicationProgram) == nil)
		switch {
		case intact:
			phase = Installed
			reason = "The interrupted removal was stopped; the installed files are intact"
		case phase == Installed && rootGone(root):
			phase = Failed
			reason = "The interrupted removal was stopped; Try again installs the package again"
		case phase == Installed:
			// Changed files stay installed as they are.
		default:
			reason = "The interrupted removal was stopped; Try again checks the package again"
		}
	}
	var settled State
	err = cas.ChangeLimitContext(ctx, r.Journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		current, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if current.Plan.ID != state.Plan.ID || current.ApprovedPlanID != state.ApprovedPlanID ||
			(isCheckedEngine(componentID) && !reflect.DeepEqual(current.Plan, state.Plan)) ||
			!reflect.DeepEqual(current.Effects[componentID], effect) {
			return nil, errors.New("the removal changed while it was settled; reload and try again")
		}
		e := current.Effects[componentID]
		e.Removing = false
		e.Phase = phase
		e.Revision++
		e.Reason = reason
		current.Effects[componentID] = e
		settled = current
		return json.Marshal(current)
	})
	if err != nil {
		return r.status(ctx, state), err
	}
	return r.status(ctx, settled), nil
}
