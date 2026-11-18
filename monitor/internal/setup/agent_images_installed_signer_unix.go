//go:build darwin || linux

package setup

import "os"

// installedCopySigner reads no publisher on this system: a machine copy
// keeps the app's name over an account copy. Tests replace it.
var installedCopySigner = func(string) (string, bool) { return "", false }

// runningSigner reads no publisher on this system: a lone account copy is
// taken as an unsigned build takes it. Tests replace it.
var runningSigner = func() (string, bool) { return "", false }

// heldCopySigner reads no publisher on this system.
var heldCopySigner = func(*os.File) (string, bool) { return "", false }
