package hostprogram

import "github.com/openabstractions/abstraction-storage/go/layout"

// Home is the user home directory, or empty.
func Home() string {
	home, err := layout.ProcessHome()
	if err != nil {
		return ""
	}
	return home
}
