//go:build !windows

package win

// ProgramIconPNG returns nil: outside Windows the page shows the app's first
// letter on a plain tile.
func ProgramIconPNG(program string, size int) []byte { return nil }
