package setup

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// loadSetupStoreDocument reads a per-store document as inventoryd reads it:
// strictly, with no field it does not know.
func loadSetupStoreDocument(path string) (storeconfig.SetupStoreDocument, error) {
	var document storeconfig.SetupStoreDocument
	data, err := os.ReadFile(path)
	if err != nil {
		return document, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&document)
	return document, err
}
