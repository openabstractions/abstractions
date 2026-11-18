//go:build !windows

package plug

// localAppData has no agent_host form outside Windows yet; the search goes
// on to PATH.
func localAppData() (string, error) { return "", nil }
