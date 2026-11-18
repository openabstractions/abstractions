//go:build !windows

package main

import "context"

// declaredHostPath and declaredHostFile have no declared-host proof outside
// Windows yet: an agent host declaration names a file under the Windows
// local application data.
func declaredHostPath(string) (string, bool) { return "", false }

func declaredHostFile(context.Context, string, string) (string, string, string, bool) {
	return "", "", "", false
}
