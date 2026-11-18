package product

import (
	"encoding/json"
	"strings"
	"testing"
)

// panelWords is the Panel's oaNameWords for a lower-case name: separators
// read as spaces and the first letter capitalised.
func panelWords(name string) string {
	words := strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ", ".", " ", ":", " ", "/", " ").Replace(name))
	if words == "" {
		return ""
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// An engine row of model_titles.json names only aliases whose title differs
// from the words the Panel reads the alias in: a package's engine brings its
// own name, and a row that changes no word on a page is gone.
func TestEngineTitleRowsChangeAWordOnAPage(t *testing.T) {
	var rows []modelTitle
	if err := json.Unmarshal(modelTitleJSON, &rows); err != nil {
		t.Fatal(err)
	}
	engines, _ := ModelTitles()
	for _, row := range rows {
		if row.Provider == "" {
			continue
		}
		for _, alias := range row.Engines {
			if panelWords(alias) == engines[alias] {
				t.Errorf("the %s row names %q, which the Panel already reads as %q", row.Provider, alias, engines[alias])
			}
		}
	}
}
