package plugtest

import (
	"bytes"
	"os"
)

// StampManifests writes the application manifest and, when panel is not
// nil, the Panel manifest beside the Linux program at path, as
// <program>.OA_APPLICATION_MANIFEST.json and
// <program>.OA_PANEL_MANIFEST.json. OpenAbstractions reads both beside the
// program in any folder, through the descriptors it holds with the program.
// A manifest already there with the same bytes stays: a program placed in a
// folder only root can change was stamped before it was placed.
func StampManifests(path string, application, panel []byte) error {
	if err := stampManifest(path+".OA_APPLICATION_MANIFEST.json", application); err != nil {
		return err
	}
	if panel == nil {
		return nil
	}
	return stampManifest(path+".OA_PANEL_MANIFEST.json", panel)
}

func stampManifest(name string, raw []byte) error {
	if kept, err := os.ReadFile(name); err == nil && bytes.Equal(kept, raw) {
		return nil
	}
	return os.WriteFile(name, raw, 0o644)
}
