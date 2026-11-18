package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An agent's connect question lists by the app's registered title on the
// Questions page, against the real Book.
func TestQuestionsPageListsAConnectionByItsApp(t *testing.T) {
	withoutOwnPrograms(t)
	book, _, program := panelFirstUseRuntime(t, "abstraction.model/lookup")
	slots := map[string]string{"program": program, "title": "Claude", "name": "oa-claude-integration", "requests": "", "purposes": ""}
	record, _, err := book.AskApplicationFrom("runtime-scope", "runtime", "enrollment:claude", asks.ConnectKey, slots, listen.Seen{Why: "test"}, asks.Publisher{})
	if err != nil {
		t.Fatal(err)
	}
	if record.Text != "Let Claude use OpenAbstractions? You can turn it off on the Apps page in OpenAbstractions." {
		t.Fatalf("retained text %q", record.Text)
	}
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/questions?cursor=", nil)
	page := decodePanel[questionPage](t, r.Code, r.Body.Bytes())
	if got := page.Sentences[record.ID]; got != "Let Claude use OpenAbstractions?" {
		t.Fatalf("listed line %q", got)
	}
}
