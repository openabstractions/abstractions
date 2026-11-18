package main

import (
	"fmt"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// actionApprovalAnswerable decides whether an answering agent may answer an
// action approval, or only the person; the error says why the person
// answers. Only a folder outside the project and a repeated call can go to
// an agent, and only when no target is, holds or lies in a folder a box may
// not be given (box.ApprovableTarget). Every other kind, and a kind this
// runtime does not know, is the person's.
func actionApprovalAnswerable(action askswire.ActionApproval, protected []string) error {
	switch action.Kind {
	case askswire.ActionApprovalKindOutsideFolder:
		if len(action.Targets) == 0 {
			return fmt.Errorf("a folder question names no folder")
		}
	case askswire.ActionApprovalKindRepeatedCall:
	default:
		return fmt.Errorf("%s is answered by the person", action.Tool)
	}
	for _, target := range action.Targets {
		if err := box.ApprovableTarget(target, protected); err != nil {
			return err
		}
	}
	return nil
}
