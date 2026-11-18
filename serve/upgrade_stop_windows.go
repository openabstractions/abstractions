package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func holdAndStopUpgrade(scope string, folders []string, holder oasetup.ProcessIdentity, env oasetup.ExclusionEnv,
	stop func(context.Context, []string) error) error {
	return oasetup.HoldAndStopUpgradeAdmission(scope, folders, holder, env, nil, stop)
}

func censusUpgradeProcesses(folders []string, ops oasetup.UpgradeCensusOps, observe func(oasetup.UpgradeCensusObservation)) (result []oasetup.UpgradeStopProcess, failure error) {
	return oasetup.CensusUpgradeProcessesContext(context.Background(), folders, ops, observe)
}

func admitUpgradeCandidate(candidate oasetup.UpgradeCandidate, folders []string, ops oasetup.UpgradeCensusOps) (process *oasetup.NativeUpgradeProcess, row oasetup.UpgradeCensusObservation, failure error) {
	return oasetup.AdmitUpgradeCandidateContext(context.Background(), candidate, folders, ops)
}
