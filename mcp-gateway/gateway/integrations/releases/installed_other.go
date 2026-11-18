//go:build !windows

package releases

// Installed answers none installed until the integration packages of this
// system exist.
func Installed(string) (version, title string, ok bool, err error) { return "", "", false, nil }
