// Package placewire is the exchange between a Linux test and the fixture
// placer: the root program that places fixture files in folders root alone
// can change.
package placewire

import "crypto/sha256"

// Variable names the placer's endpoint for the tests of one run.
const Variable = "OA_TEST_ROOT_STEP"

// Chunk is the most file bytes one Data message carries.
const Chunk = 1 << 20

// Request asks for one placement. Into names a folder the placer made
// earlier in this run, or is empty for a new folder. Remove instead names a
// placed file or folder to remove; no entries follow it.
type Request struct {
	Into   string
	Remove string
}

// Entry is one folder or regular file of the placed tree, by a slash path
// relative to the placement. The last entry has End set.
type Entry struct {
	Path   string
	Folder bool
	Exec   bool
	Size   int64
	Sum    [sha256.Size]byte
	End    bool
}

// Want answers a file entry: Send asks for its bytes, otherwise the placer
// already holds a file with the same digest.
type Want struct {
	Send bool
}

// Data carries file bytes in order until the entry's size is reached.
type Data struct {
	Bytes []byte
}

// Placed answers the request: the placement's folder, or why it failed.
type Placed struct {
	Folder string
	Err    string
}
