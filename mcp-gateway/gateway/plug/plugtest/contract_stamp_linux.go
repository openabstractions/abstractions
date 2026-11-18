package plugtest

import "os"

// StampManifests writes the application manifest beside the Linux program at
// path, as <program>.OA_APPLICATION_MANIFEST.json, where OpenAbstractions
// reads it from a folder only root can change. Linux reads no Panel
// manifest from a program.
func StampManifests(path string, application, _ []byte) error {
	return os.WriteFile(path+".OA_APPLICATION_MANIFEST.json", application, 0o644)
}
