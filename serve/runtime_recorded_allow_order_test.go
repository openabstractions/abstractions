package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A Block the person commits after the later-decision check and before the
// save makes the save conflict; the next pass sees it, the Allow is
// released and the Block stays.
func TestBlockBetweenCheckAndSaveStays(t *testing.T) {
	no := false
	f, id := fenceFixture(t, nil)
	var once sync.Once
	f.a.flights.afterFence = func() { once.Do(func() { setRule(t, f, &no, f.panel) }) }
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
		t.Fatalf("completion %+v", flight)
	}
	if d := f.a.rights.policy.Decide(f.target, "abstraction.model/lookup", "hf"); d.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("the Block did not stay: %+v", d)
	}
}

// A save the runtime cannot attempt for a recorded Allow, and that no later
// change can make attemptable, is refused and released: nothing waits for
// ever, and the app's next request asks again.
func TestUnattemptableAllowIsReleased(t *testing.T) {
	f, id := fenceFixture(t, nil)
	// The answer's scope is no longer the runtime's own.
	f.a.scope = "elsewhere"
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowRefused {
		t.Fatalf("completion %+v", flight)
	}
	if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
		t.Fatalf("the Allow stayed: %t %v", found, err)
	}
}

// refusedThenAllowed records an operator's Don't allow on the model host
// and then an operator's Allow on the same target; it returns the Allow's
// id and the Don't allow's.
func refusedThenAllowed(t *testing.T) (*operatorAllowFixture, string, string) {
	t.Helper()
	f, refused := fenceFixtureAnswer(t, nil, "refuse")
	allow := secondQuestion(t, f, refused)
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(allow, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	return f, allow, refused
}

// secondQuestion records another question on the same targets as id's,
// after id's was answered, with the asking image kept.
func secondQuestion(t *testing.T, f *operatorAllowFixture, id string) string {
	t.Helper()
	record, _, err := f.a.book.ApplicationRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	permission, ok := asks.PermissionForRecord(f.target.Account, record)
	if !ok {
		t.Fatal("no permission")
	}
	asked := writeImage(t, f.target.Account, f.target.Program, []byte("the requester that asked"), time.Now())
	other, outcome, err := f.a.book.AskPermissionFrom(f.a.scope, f.a.display, "second-question", permission, listen.Seen{Why: "test"}, asks.Publisher{Image: asked})
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	return other.ID
}

// Only an operator's answer given after the Allow replaces it: a
// responder's Don't allow after it, and an operator's Don't allow before
// it, leave it, and it is saved.
func TestOnlyALaterOperatorAnswerReplacesAnAllow(t *testing.T) {
	t.Run("responder after", func(t *testing.T) {
		f, id := fenceFixture(t, nil)
		other := secondQuestion(t, f, id)
		if _, outcome, err := f.a.book.AnswerApplicationAsResponder(other, "refuse", filepath.Join(filepath.Dir(f.panel.Program), "agent.exe"), nil); err != nil || outcome != "answered" {
			t.Fatal(outcome, err)
		}
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("operator before", func(t *testing.T) {
		f, id, _ := refusedThenAllowed(t)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("operator after", func(t *testing.T) {
		f, id := fenceFixture(t, nil)
		other := secondQuestion(t, f, id)
		if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(other, "refuse", true, f.panel.Program, nil); err != nil || outcome != "answered" {
			t.Fatal(outcome, err)
		}
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("operator after, clock set back", func(t *testing.T) {
		f, id := fenceFixture(t, nil)
		other := secondQuestion(t, f, id)
		if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(other, "refuse", true, f.panel.Program, nil); err != nil || outcome != "answered" {
			t.Fatal(outcome, err)
		}
		setAnswerTime(t, f, other, -time.Hour, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("operator before, clock set back", func(t *testing.T) {
		f, id, other := refusedThenAllowed(t)
		setAnswerTime(t, f, other, time.Hour, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
			t.Fatalf("completion %+v", flight)
		}
	})
}

// setAnswerTime rewrites the recorded answer time of id in the Book file to
// the answer time of relative plus shift, as a clock set back leaves it.
// The file keeps its canonical bytes apart from that one value.
func setAnswerTime(t *testing.T, f *operatorAllowFixture, id string, shift time.Duration, relative string) {
	t.Helper()
	base, _, err := f.a.book.ApplicationRecord(relative)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := f.a.book.ApplicationRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	want := base.Answered.Add(shift)
	if want.Equal(old.Answered) {
		return
	}
	from, _ := json.Marshal(old.Answered)
	to, _ := json.Marshal(want)
	raw, err := os.ReadFile(f.bookPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, from); n != 1 {
		t.Fatalf("the answer time of %s is in the Book file %d times", id, n)
	}
	if err := os.WriteFile(f.bookPath, bytes.Replace(raw, from, to, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, _, err := f.a.book.ApplicationRecord(id)
	if err != nil || !moved.Answered.Equal(want) {
		t.Fatalf("the Book did not read the moved time: %+v %v", moved, err)
	}
}

// An answer audit trimmed oldest first orders the answers it no longer
// holds before those it holds; with neither held, the answer time decides
// and an equal time counts for the Don't allow.
func TestTrimmedAuditOrdersAnswers(t *testing.T) {
	refusedBefore := refusedThenAllowed
	t.Run("old Don't allow trimmed: the new Allow is saved and not asked again", func(t *testing.T) {
		f, id, other := refusedBefore(t)
		dropAuditEntries(t, f, other)
		setAnswerTime(t, f, other, time.Hour, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
			t.Fatalf("completion %+v", flight)
		}
		if d := f.a.rights.policy.Decide(f.target, "abstraction.model/lookup", "hf"); d.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("decision %+v", d)
		}
		records, _, err := f.a.book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			if r.Pending() {
				t.Fatalf("the app is asked again: %+v", r)
			}
		}
	})
	t.Run("Allow trimmed, Don't allow held: released", func(t *testing.T) {
		f, id, _ := refusedBefore(t)
		dropAuditEntries(t, f, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("both trimmed, equal time: released", func(t *testing.T) {
		f, id, other := refusedBefore(t)
		dropAuditEntries(t, f, id, other)
		setAnswerTime(t, f, other, 0, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
			t.Fatalf("completion %+v", flight)
		}
	})
	t.Run("both trimmed, Don't allow earlier: saved", func(t *testing.T) {
		f, id, other := refusedBefore(t)
		dropAuditEntries(t, f, id, other)
		setAnswerTime(t, f, other, -time.Hour, id)
		if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
			t.Fatalf("completion %+v", flight)
		}
	})
}

// dropAuditEntries removes the answer audit entries of ids from the Book
// file, as the audit's trimming leaves it. The rest of the file keeps its
// canonical bytes.
func dropAuditEntries(t *testing.T, f *operatorAllowFixture, ids ...string) {
	t.Helper()
	raw, err := os.ReadFile(f.bookPath)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	raw = compact.Bytes()
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	var list []json.RawMessage
	if err := json.Unmarshal(file["answers"], &list); err != nil {
		t.Fatal(err)
	}
	var kept [][]byte
	for _, item := range list {
		var e struct{ ID string }
		if err := json.Unmarshal(item, &e); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(ids, e.ID) {
			kept = append(kept, item)
		}
	}
	field := append([]byte(`"answers":`), file["answers"]...)
	var out []byte
	switch {
	case len(kept) > 0:
		out = bytes.Replace(raw, field, append([]byte(`"answers":[`), append(bytes.Join(kept, []byte(",")), ']')...), 1)
	case bytes.Contains(raw, append([]byte(","), field...)):
		out = bytes.Replace(raw, append([]byte(","), field...), nil, 1)
	default:
		out = bytes.Replace(raw, append(field, ','), nil, 1)
	}
	if err := os.WriteFile(f.bookPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
	audited, _, _, err := f.a.book.AuditedAnswers()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range audited {
		if slices.Contains(ids, e.ID) {
			t.Fatalf("the audit still holds %s", e.ID)
		}
	}
}
