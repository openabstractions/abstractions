package plugtest

// helperStartMissing names why the runtime cannot start the plug's helper
// on this machine, which a closed chat's wake needs, or "". The runtime has
// no owned start of an app's helper on Linux; this answer changes with it.
func helperStartMissing() string {
	return "not run: OpenAbstractions does not start an app's helper on Linux yet (application_owned_launch_other.go)"
}
