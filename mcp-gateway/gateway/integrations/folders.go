package integrations

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// MachineFolder is the per-machine folder that holds each integration's
// programs in a subfolder named after its helper,
// <root>\integrations\<helper>: on Windows under the ProgramFiles known
// folder, "" when it cannot be read; "" on Linux and macOS, where
// layout.ProgramFiles has no folder to give.
func MachineFolder() string {
	if dir, err := layout.ProgramFiles(); err == nil {
		return filepath.Join(dir, "OpenAbstractions", "integrations")
	}
	return ""
}

// AccountFolder is the person's own folder of installed integrations, one
// subfolder per helper: on Windows
// %LOCALAPPDATA%\Programs\OpenAbstractions\integrations, on Linux
// $HOME/.local/lib/openabstractions/integrations on Linux and macOS, "" when
// the folder's base cannot be read.
func AccountFolder() string {
	root, err := layout.AccountInstallRoot()
	if err != nil {
		return ""
	}
	return filepath.Join(root, "integrations")
}

// HelperProgram is the path of helper's program inside its folder,
// <folder>/<helper>/, on goos: <helper>.exe on Windows, the executable of
// the app bundle <helper>.app on macOS, and <helper> on Linux.
func HelperProgram(goos, helper string) string {
	switch goos {
	case "windows":
		return helper + ".exe"
	case "darwin":
		return filepath.Join(helper+".app", "Contents", "MacOS", helper)
	}
	return helper
}

// HelperProgramHere is HelperProgram for the system this program runs on.
func HelperProgramHere(helper string) string { return HelperProgram(runtime.GOOS, helper) }

// programStem is the helper name a program file name carries on goos: the
// name without a trailing .exe of any case on Windows, the name itself
// elsewhere.
func programStem(goos, file string) string {
	if goos == "windows" && strings.EqualFold(filepath.Ext(file), ".exe") {
		return file[:len(file)-len(".exe")]
	}
	return file
}

// programFile is helper's executable file name on goos: <helper>.exe on
// Windows, <helper> elsewhere.
func programFile(goos, helper string) string {
	if goos == "windows" {
		return helper + ".exe"
	}
	return helper
}

// hostProgramStem is programStem on this system.
func hostProgramStem(file string) string {
	return programStem(runtime.GOOS, file)
}

// hostProgramFile is programFile on this system.
func hostProgramFile(helper string) string {
	return programFile(runtime.GOOS, helper)
}
