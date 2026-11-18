package main

// expireDue has the decision policy report every rule expiry its timer has
// not reported yet (rights RIGHTS-R23, DecisionPolicy.ExpireDue). The
// runtime calls it on resume from sleep, where Go's timers run late.
func (r *runtimeRights) expireDue() {
	if r != nil && r.policy != nil {
		r.policy.ExpireDue()
	}
}
