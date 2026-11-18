package main

import (
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// While the runtime fetches its own image's revocation, an updater can move
// the running image aside: the check reads the file it opened, and the
// rename goes through.
func TestTheRuntimeImageMovesAsideWhileItsRevocationIsFetched(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "openabstractions.exe")
	program := testProgram(t)
	self, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, self, 0o700); err != nil {
		t.Fatal(err)
	}
	fetching, release := make(chan *os.File), make(chan struct{})
	check := &ownRevocationCheck{
		image: func() (string, error) { return image, nil },
		fetch: func(f *os.File) (identity.SignerKeys, identity.RevocationState, error) {
			fetching <- f
			<-release
			return identity.SignerKeys{}, identity.RevocationGood, nil
		},
		errorf: func(msg string, _ ...any) { t.Errorf("unexpected error line: %s", msg) },
	}
	done := check.start()
	held := <-fetching
	moved := filepath.Join(dir, "64ae4f.rbf")
	err = os.Rename(image, moved)
	if info, statErr := held.Stat(); statErr != nil || info.Size() != int64(len(self)) {
		t.Errorf("the held file: %v %v", info, statErr)
	}
	close(release)
	<-done
	if err != nil {
		t.Fatalf("the image did not move aside while its revocation was fetched: %v", err)
	}
}
