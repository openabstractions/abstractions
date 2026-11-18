package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// pictureStoreHistory is one release's picture store document and
// declaration, as testdata/picture-store-history/print_test.go.txt printed
// them from that release's own code.
type pictureStoreHistory struct {
	Document    string          `json:"document"`
	Declaration json.RawMessage `json:"declaration"`
}

func readPictureStoreHistory(t *testing.T, release string) pictureStoreHistory {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "picture-store-history", release+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var h pictureStoreHistory
	if err := json.Unmarshal(data, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

// TestSetupStoreDocumentBytesMatchEarlierReleases reads the document 0.9.0
// and preview .4 wrote and writes it back byte for byte, so each release
// reads what this one writes.
func TestSetupStoreDocumentBytesMatchEarlierReleases(t *testing.T) {
	for _, release := range []string{"090", "preview4"} {
		t.Run(release, func(t *testing.T) {
			root := t.TempDir()
			quote := func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
			written := strings.NewReplacer("{root}", quote(root), "{key}", "volume:1/file:2").Replace(readPictureStoreHistory(t, release).Document)
			var document storeconfig.SetupStoreDocument
			decoder := json.NewDecoder(strings.NewReader(written))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&document); err != nil {
				t.Fatal(err)
			}
			again, err := document.Encode()
			if err != nil || !bytes.Equal(again, []byte(written)) {
				t.Fatalf("rewritten %v\n%s\nwant\n%s", err, again, written)
			}
		})
	}
}

// TestPictureStoreDeclarationUnchangedSincePreview4 declares the picture
// store's inventoryd exactly as 0.9.0 and preview .4 did.
func TestPictureStoreDeclarationUnchangedSincePreview4(t *testing.T) {
	now, err := json.Marshal(pictureStoreDeclaration("{program}", "{config}"))
	if err != nil {
		t.Fatal(err)
	}
	for _, release := range []string{"090", "preview4"} {
		var was bytes.Buffer
		if err := json.Compact(&was, readPictureStoreHistory(t, release).Declaration); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(now, was.Bytes()) {
			t.Fatalf("%s declared\n%s\nnow\n%s", release, was.Bytes(), now)
		}
	}
}
