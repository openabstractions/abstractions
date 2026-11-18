package plugtest

// StampManifests writes into the unsigned Windows program at path its
// application manifest and Panel manifest as the named, language-neutral
// RCDATA resources OpenAbstractions reads, the layout rc.exe gives them.
func StampManifests(path string, application, panel []byte) error {
	return StampNamedResources(path, map[string][]byte{ApplicationManifestResource: application, PanelManifestResource: panel})
}
