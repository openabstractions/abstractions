package product

import identity "github.com/openabstractions/abstraction-identity"

// AccountCopyHoldsName reports whether an app's account copy holds its name
// when the machine root holds a copy too: the account copy holds it when both
// versions are known and the account copy's is higher; the machine copy holds
// it otherwise. Discovery, Connect and the helper update all choose by it.
func AccountCopyHoldsName(machine identity.FileVersion, machineKnown bool, account identity.FileVersion, accountKnown bool) bool {
	return machineKnown && accountKnown && account.Compare(machine) > 0
}
