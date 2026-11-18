package plugtest

import "os"

// The names of the two resources OpenAbstractions reads from a plug's
// Windows program file: the application manifest and the Panel manifest.
const (
	ApplicationManifestResource = "OA_APPLICATION_MANIFEST"
	PanelManifestResource       = "OA_PANEL_MANIFEST"
)

// StampManifests writes into the unsigned Windows program at path its
// application manifest and Panel manifest as the named, language-neutral
// RCDATA resources OpenAbstractions reads, the layout rc.exe gives them.
func StampManifests(path string, application, panel []byte) error {
	return StampNamedResources(path, map[string][]byte{ApplicationManifestResource: application, PanelManifestResource: panel})
}

// StampNamedResources writes each entry of named into the unsigned Windows
// program at path as a named, language-neutral RCDATA resource. The
// resources the program already carries, such as the Go linker's manifest,
// stay.
func StampNamedResources(path string, named map[string][]byte) error {
	exe, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := withNamedResources(exe, named)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o700)
}
