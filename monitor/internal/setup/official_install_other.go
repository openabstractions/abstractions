//go:build !windows

package setup

// ReadOfficialInstall has no installer records to read off Windows.
func ReadOfficialInstall(OfficialProgram) OfficialInstallEvidence { return OfficialInstallEvidence{} }
