package oasetup

// Installation declarations: the declaration files the installation places in
// a directory named `declarations` beside the installed runtime executable,
// read at start and listed as declared by the installation (facade
// CONTRACT.md FAC-R7, VISION 2026-09-22 on optional features). The rule is the
// operator siblings' rule: whatever directory holds `openabstractions` holds
// them, so both layouts work with no post-install step.
//
//	Windows, per-user or machine   <install>\tools\declarations\<name>.json
//	Linux and macOS, per-user      ~/.local/bin/declarations/<name>.json
//
// An operator never withdraws one: `Withdraw` and `RemoveHost` disable it by
// name in <state>/declarations-disabled.json, so a reinstall that writes the
// file again does not resurrect the operator's removal. A later `Declare` or
// `AddHost` of that name enables it again.
//
// A shipped file cannot carry an absolute program path, because the install
// location is chosen when the package is installed. A provider declaration
// read from this directory may instead name its program as a bare file name
// with no path separator, which resolves against the tools directory the
// `declarations` directory sits beside: the same directory `operatorSiblings`
// resolves the runtime's own operator programs against
// (`serve/runtime_credentials.go`). The resolved absolute path replaces the
// shipped name in the declaration the runtime reads, launches and names to
// its rights rules; a name that resolves to no file is invalid, and the
// report names the shipped name and the resolved path. An operator's own
// declaration keeps the absolute-path rule; only a declaration read from
// this directory resolves a bare name.
const (
	InstallationDeclarationsDir = "declarations"
	// declaredByInstallation is the declared_by the runtime asserts for every
	// declaration it read from that directory, whatever the file says.
	DeclaredByInstallation = "installation"
	// disabledDeclarationsFile records the names an operator withdrew.
	DisabledDeclarationsFile = "declarations-disabled.json"
)
