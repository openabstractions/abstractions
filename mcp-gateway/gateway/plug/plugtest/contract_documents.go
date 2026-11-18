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
	return namedDocuments(application, panel, ContractName, ContractTitle)
}

// standInIdentity is the name and title a plug test image serves under:
// name and title when name is a valid app name, else ContractName and
// ContractTitle. An empty title takes the name.
func standInIdentity(name, title string) (string, string) {
	if !validStandInName(name) {
		return ContractName, ContractTitle
	}
	if title == "" {
		title = name
	}
	return name, title
}

func validStandInName(name string) bool {
	if name == "" || len(name) > 64 || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func namedDocuments(application, panel []byte, name, title string) (application2, panel2 []byte, err error) {
	if application2, err = contractDocument(application, name, title, true); err != nil {
		return nil, nil, fmt.Errorf("application manifest: %w", err)
	}
	if panel2, err = contractDocument(panel, name, title, false); err != nil {
		return nil, nil, fmt.Errorf("panel manifest: %w", err)
	}
	return application2, panel2, nil
}

func contractDocument(raw []byte, name, titleText string, title bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	doc["name"], _ = json.Marshal(name)
	if _, has := doc["title"]; title || has {
		doc["title"], _ = json.Marshal(titleText)
	}
	return json.MarshalIndent(doc, "", "  ")
}
