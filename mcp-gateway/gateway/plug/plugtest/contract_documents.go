package plugtest

import (
	"encoding/json"
	"fmt"
)

// The identity a plug takes in the contract run: a name any unsigned build
// may claim, so the plug registers itself the way a person's Connect lets it.
const (
	ContractName  = "contract-plug"
	ContractTitle = "Contract plug"
)

// ContractDocuments returns the plug's application and Panel manifests with
// each top-level name set to ContractName and each top-level title, where the
// document has one, set to ContractTitle. Every other field is unchanged.
func ContractDocuments(application, panel []byte) (application2, panel2 []byte, err error) {
	if application2, err = contractDocument(application, true); err != nil {
		return nil, nil, fmt.Errorf("application manifest: %w", err)
	}
	if panel2, err = contractDocument(panel, false); err != nil {
		return nil, nil, fmt.Errorf("panel manifest: %w", err)
	}
	return application2, panel2, nil
}

func contractDocument(raw []byte, title bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	doc["name"], _ = json.Marshal(ContractName)
	if _, has := doc["title"]; title || has {
		doc["title"], _ = json.Marshal(ContractTitle)
	}
	return json.MarshalIndent(doc, "", "  ")
}
