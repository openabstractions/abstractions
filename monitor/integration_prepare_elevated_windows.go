package main

// preparationElevated reports a process token with administrator rights:
// the preparation step runs as the installing person only.
func preparationElevated() bool {
	elevated, err := processElevated()
	return err != nil || elevated
}
