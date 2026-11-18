//go:build !windows

package plugtest

import "path/filepath"

// programSuffix ends a program file's name on this system.
const programSuffix = ""

// absentEndpoint is a runtime endpoint for person that nothing serves.
func absentEndpoint(person string) string { return filepath.Join(person, "absent.sock") }
