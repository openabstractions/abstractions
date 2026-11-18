//go:build !windows

package plug

import "context"

// localAppData has no agent_host form outside Windows yet; the search goes
// on to PATH.
func localAppData() (string, error) { return "", nil }

// bundleFolder is not read yet outside Windows; the search goes on to PATH.
func bundleFolder(context.Context, string) (string, bool) { return "", false }
