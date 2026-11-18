package plugtest

import (
	"fmt"
	"os"
	"path/filepath"
)

// programSuffix ends a program file's name on this system.
const programSuffix = ".exe"

// absentEndpoint is a runtime endpoint for person that nothing serves.
func absentEndpoint(person string) string {
	return fmt.Sprintf(`\\.\pipe\oa-plugtest-absent-%d-%s`, os.Getpid(), filepath.Base(person))
}
