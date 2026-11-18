package plugtest

import (
	"path/filepath"
	"testing"
)

// PlaceFile places one file as a test fixture and answers the placed
// file's path, with the same base name. On Linux the copy lies in a folder
// root alone can change, where OpenAbstractions accepts a program image;
// elsewhere the file stays where it is.
func PlaceFile(t testing.TB, file string) string {
	t.Helper()
	return filepath.Join(PlaceTree(t, file), filepath.Base(file))
}
