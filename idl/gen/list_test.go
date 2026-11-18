package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const listBook = constraintHead + `enum BookOutcome { 1: page 2: gap 3: forbidden }(unknown="refuse")
struct Entry { 1: required string id }(unknown_fields="refuse")
struct EntryPage {
 1: required BookOutcome outcome
 2: required list<Entry> entries
 3: required string next
 4: required bool complete
}(document="true",unknown_fields="refuse")
service Book { EntryPage ListEntries(1:string cursor,2:i64 limit)(readonly="true",list="cursor",list_end="complete") }(wire_name="test/book@1")
`

// listShelvesBook adds a list whose pages carry two lists, read only whole.
var listShelvesBook = strings.Replace(strings.Replace(listBook, "service Book {", `struct ShelfPage {
 1: required BookOutcome outcome
 2: required list<Entry> books
 3: required list<Entry> notes
 4: required string continuation
 5: required bool complete
}(unknown_fields="refuse")
service Book {`, 1), " }(wire_name", ` ShelfPage ListShelves(1:string continuation,2:i64 limit)(readonly="true",list="continuation",list_next="continuation",list_end="complete") }(wire_name`, 1)

// observeBook adds an observation that follows its answers through
// observe_on and observe_gap; the list helpers' runners read it as well.
var observeBook = strings.Replace(strings.Replace(listShelvesBook, `3: forbidden }(unknown="refuse")`, `3: forbidden 4: unchanged }(unknown="refuse")`, 1), " }(wire_name", ` EntryPage ObserveEntries(1:string cursor,2:i64 limit,3:i64 wait_ms(range="0..30000"))(readonly="true",observe="cursor",observe_gap="gap",observe_on="page,unchanged") }(wire_name`, 1)

func TestObserveOutcomesValidate(t *testing.T) {
	for name, src := range map[string]string{
		"gap without on":   strings.Replace(observeBook, `observe_gap="gap",observe_on="page,unchanged"`, `observe_gap="gap"`, 1),
		"unknown member":   strings.Replace(observeBook, `observe_on="page,unchanged"`, `observe_on="page,changed"`, 1),
		"gap among on":     strings.Replace(observeBook, `observe_on="page,unchanged"`, `observe_on="page,gap"`, 1),
		"without observe":  strings.Replace(listShelvesBook, `list_end="complete") }`, `list_end="complete",observe_on="page") }`, 1),
		"open outcome":     strings.Replace(observeBook, `4: unchanged }(unknown="refuse")`, `4: unchanged }(unknown="grant")`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(src); err == nil {
				t.Fatal("invalid observation outcomes accepted")
			}
		})
	}
	d, err := parse(observeBook)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := parse(strings.Replace(observeBook, `,observe_gap="gap",observe_on="page,unchanged"`, ``, 1))
	if err != nil {
		t.Fatal(err)
	}
	if shapeOf(plain.Services[0], plain).hash() != shapeOf(d.Services[0], d).hash() {
		t.Fatal("observation outcomes changed the definition hash")
	}
}

func TestListAnnotationValidatesExistingFields(t *testing.T) {
	for name, src := range map[string]string{
		"missing cursor":   strings.Replace(listBook, `list="cursor"`, `list="missing"`, 1),
		"cursor type":      strings.Replace(listBook, "1:string cursor", "1:i64 cursor", 1),
		"missing next":     strings.Replace(listBook, "required string next", "required string after", 1),
		"end type":         strings.Replace(listBook, "required bool complete", "required string complete", 1),
		"no gap":           strings.Replace(listBook, "2: gap", "2: gone", 1),
		"page word":        strings.Replace(listBook, `list_end="complete"`, `list_end="complete",list_page="listed"`, 1),
		"orphan mapping":   strings.Replace(listBook, `list="cursor",`, ``, 1),
		"no list":          strings.Replace(listBook, "required list<Entry> entries", "required string entries", 1),
		"open outcome":     strings.Replace(listBook, `3: forbidden }(unknown="refuse")`, `3: forbidden }(unknown="grant")`, 1),
		"list and observe": strings.Replace(listBook, "2:i64 limit)(", `2:i64 limit,3:i64 wait_ms(range="0..30000"))(observe="cursor",`, 1),
		"helper collision": strings.Replace(listBook, " }(wire_name", ` EntryPage ListEntriesAll() }(wire_name`, 1),
		"type collision":   strings.Replace(listBook, "struct Entry {", "struct ListRestart { 1: required string id }(unknown_fields=\"refuse\")\nstruct Entry {", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(src); err == nil {
				t.Fatal("invalid list accepted")
			}
		})
	}
	d, err := parse(listBook)
	if err != nil {
		t.Fatal(err)
	}
	pagesOnly, err := parse(strings.Replace(listBook, " 4: required bool complete", " 4: required bool complete\n 5: required list<string> more", 1))
	if err != nil {
		t.Fatal("a page of two lists refused", err)
	}
	if shape, err := listFields(pagesOnly, pagesOnly.Services[0].Methods[0]); err != nil || shape.items.Name != "" {
		t.Fatal("a page of two lists has an items helper", err)
	}
	two, err := parse(strings.Replace(strings.Replace(listBook, " 4: required bool complete", " 4: required bool complete\n 5: required list<string> more", 1), `list_end="complete"`, `list_end="complete",list_items="entries"`, 1))
	if err != nil || two.Services[0].Methods[0].ListItems != "entries" {
		t.Fatal("list_items not read", err)
	}
	plain, err := parse(strings.Replace(listBook, `list="cursor",list_end="complete"`, ``, 1))
	if err != nil {
		t.Fatal(err)
	}
	if shapeOf(plain.Services[0], plain).hash() != shapeOf(d.Services[0], d).hash() {
		t.Fatal("list metadata changed the definition hash")
	}
	if _, err := parse(strings.Replace(listBook, "struct Entry {", "struct ListRestart { 1: required string id }(unknown_fields=\"refuse\")\nstruct Entry {", 1)); err == nil {
		t.Fatal("shared list type name accepted beside a list")
	}
	if _, err := parse(strings.Replace(strings.Replace(listBook, `list="cursor",list_end="complete"`, ``, 1), "struct Entry {", "struct ListRestart { 1: required string id }(unknown_fields=\"refuse\")\nstruct Entry {", 1)); err != nil {
		t.Fatal("shared list type name reserved without a list", err)
	}
}

// listScenario is one row of testdata/list/scenarios.json. A row names
// ListEntries, read through its items and all helpers, or ListShelves, whose
// pages carry two lists and are read through its pages helper.
type listScenario struct {
	Name      string `json:"name"`
	Method    string `json:"method"`
	StopAfter int    `json:"stop_after"`
	Calls     []struct {
		Cursor string `json:"cursor"`
		Error  string `json:"error"`
		Page   *struct {
			Outcome  string   `json:"outcome"`
			Entries  []string `json:"entries"`
			Books    []string `json:"books"`
			Notes    []string `json:"notes"`
			Next     string   `json:"next"`
			Complete bool     `json:"complete"`
		} `json:"page"`
	} `json:"calls"`
	Items      []string `json:"items"`
	ItemsCalls int      `json:"items_calls"`
	All        string   `json:"all"`
	Pages      []string `json:"pages"`
	PagesCalls int      `json:"pages_calls"`
	Start      string   `json:"start"`
	Steps      []string `json:"steps"`
	StepsCalls int      `json:"steps_calls"`
}

// listRun is what a language's runner reports for one scenario.
type listRun struct {
	Items      []string `json:"items"`
	ItemsCalls int      `json:"items_calls"`
	All        string   `json:"all"`
	AllCalls   int      `json:"all_calls"`
	Pages      []string `json:"pages"`
	PagesCalls int      `json:"pages_calls"`
	Steps      []string `json:"steps"`
	StepsCalls int      `json:"steps_calls"`
	Bad        string   `json:"bad"`
}

// listFixture writes the stand-in's script for the runners: every scenario's
// calls with the exact reply frame, and returns the scenarios to judge by.
func listFixture(t *testing.T, dir string) []listScenario {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "list", "scenarios.json"))
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Limit     int64          `json:"limit"`
		Scenarios []listScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	// testdata/observe/scenarios.json follows ObserveEntries from start, through
	// its pages helper, against the same stand-in.
	raw, err = os.ReadFile(filepath.Join("testdata", "observe", "scenarios.json"))
	if err != nil {
		t.Fatal(err)
	}
	var observe struct {
		Scenarios []listScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &observe); err != nil {
		t.Fatal(err)
	}
	for _, sc := range observe.Scenarios {
		sc.Method = "ObserveEntries"
		data.Scenarios = append(data.Scenarios, sc)
	}
	type call struct {
		Cursor string `json:"cursor"`
		Reply  string `json:"reply"`
	}
	type script struct {
		Name      string `json:"name"`
		Method    string `json:"method"`
		Field     string `json:"field"`
		StopAfter int    `json:"stop_after"`
		Start     string `json:"start"`
		Calls     []call `json:"calls"`
	}
	out := struct {
		Limit     int64    `json:"limit"`
		Scenarios []script `json:"scenarios"`
	}{Limit: data.Limit}
	for _, sc := range data.Scenarios {
		if sc.Method == "" {
			sc.Method = "ListEntries"
		}
		s := script{Name: sc.Name, Method: sc.Method, Field: "cursor", StopAfter: sc.StopAfter, Start: sc.Start}
		if sc.Method == "ListShelves" {
			s.Field = "continuation"
		}
		for _, c := range sc.Calls {
			reply := map[string]any{"version": 1, "service": "test/book@1", "method": sc.Method}
			if c.Error != "" {
				reply["ok"] = false
				reply["payload"] = map[string]string{"code": c.Error, "message": "stand-in " + sc.Name}
			} else {
				records := func(ids []string) []map[string]string {
					out := []map[string]string{}
					for _, id := range ids {
						out = append(out, map[string]string{"id": id})
					}
					return out
				}
				value := map[string]any{"outcome": c.Page.Outcome, "entries": records(c.Page.Entries), "next": c.Page.Next, "complete": c.Page.Complete}
				if sc.Method == "ListShelves" {
					value = map[string]any{"outcome": c.Page.Outcome, "books": records(c.Page.Books), "notes": records(c.Page.Notes), "continuation": c.Page.Next, "complete": c.Page.Complete}
				}
				reply["ok"] = true
				reply["payload"] = map[string]any{"value": value}
			}
			frame, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			s.Calls = append(s.Calls, call{c.Cursor, string(frame) + "\n"})
		}
		out.Scenarios = append(out.Scenarios, s)
	}
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	writeNamespaceFile(t, dir, "script.json", string(body))
	return data.Scenarios
}

func judgeListRun(t *testing.T, scenarios []listScenario, report []byte) {
	t.Helper()
	var got map[string]listRun
	if err := json.Unmarshal(report, &got); err != nil {
		t.Fatalf("runner report: %v\n%s", err, report)
	}
	for _, sc := range scenarios {
		r, ok := got[sc.Name]
		switch {
		case !ok:
			t.Errorf("%s: no result", sc.Name)
		case r.Bad != "":
			t.Errorf("%s: %s", sc.Name, r.Bad)
		case sc.Method == "ObserveEntries":
			if !reflect.DeepEqual(r.Steps, sc.Steps) || r.StepsCalls != sc.StepsCalls {
				t.Errorf("%s: steps %v in %d calls, want %v in %d", sc.Name, r.Steps, r.StepsCalls, sc.Steps, sc.StepsCalls)
			}
		case sc.Method == "ListShelves":
			if !reflect.DeepEqual(r.Pages, sc.Pages) || r.PagesCalls != sc.PagesCalls {
				t.Errorf("%s: pages %v in %d calls, want %v in %d", sc.Name, r.Pages, r.PagesCalls, sc.Pages, sc.PagesCalls)
			}
		case !reflect.DeepEqual(r.Items, sc.Items) || r.ItemsCalls != sc.ItemsCalls:
			t.Errorf("%s: items %v in %d calls, want %v in %d", sc.Name, r.Items, r.ItemsCalls, sc.Items, sc.ItemsCalls)
		case r.All != sc.All || r.AllCalls != len(sc.Calls):
			t.Errorf("%s: all %q in %d calls, want %q in %d", sc.Name, r.All, r.AllCalls, sc.All, len(sc.Calls))
		}
	}
}

func runListProbe(t *testing.T, dir string, argv ...string) []byte {
	t.Helper()
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
	return out
}

// listLanes are the languages beside Go, one file each.
var listLanes []struct {
	name string
	run  func(*testing.T, *Definition)
}

func addListLane(name string, run func(*testing.T, *Definition)) {
	listLanes = append(listLanes, struct {
		name string
		run  func(*testing.T, *Definition)
	}{name, run})
}

// The generated list helpers of every language read one shared script against
// one stand-in: empty, one page, many pages, a gap in the middle and on the
// first page, a cancelled caller, an error on page three and a refusal.
func TestGeneratedListHelpersFollowTheSharedScenarios(t *testing.T) {
	d, err := parse(observeBook)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("go", func(t *testing.T) {
		dir := t.TempDir()
		scenarios := listFixture(t, dir)
		writeNamespaceFile(t, dir, "go.mod", "module list.test\n\ngo 1.26\n")
		writeNamespaceFile(t, dir, "rec.go", strings.Replace(mustEmitIncluded(t, backends[0], d), "package rec", "package main", 1))
		writeNamespaceFile(t, dir, "main.go", listGoRunner)
		judgeListRun(t, scenarios, runListProbe(t, dir, "go", "run", "."))
	})
	for _, lane := range listLanes {
		t.Run(lane.name, func(t *testing.T) { lane.run(t, d) })
	}
}

const listGoRunner = `package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type standIn struct {
	calls []struct{ Cursor, Reply string }
	limit int64
	field string
	n     int
	bad   string
}

func (s *standIn) ExchangeFrame(raw []byte) ([]byte, error) {
	var q struct{ Arguments map[string]any }
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	cursor, _ := q.Arguments[s.field].(string)
	limit, _ := q.Arguments["limit"].(float64)
	if s.n >= len(s.calls) {
		s.bad = "a call past the script"
		return nil, errors.New(s.bad)
	}
	c := s.calls[s.n]
	s.n++
	if cursor != c.Cursor || int64(limit) != s.limit {
		s.bad = fmt.Sprintf("call %d sent %v", s.n, q.Arguments)
	}
	return []byte(c.Reply), nil
}

func describe(err error) string {
	var refused *ListRefusal
	var service *ServiceError
	switch {
	case errors.As(err, &refused):
		return "refused:" + refused.Outcome
	case errors.As(err, &service):
		return "error:" + string(service.Code)
	}
	return "untyped:" + err.Error()
}

func main() {
	raw, err := os.ReadFile("script.json")
	if err != nil {
		panic(err)
	}
	var script struct {
		Limit     int64
		Scenarios []struct {
			Name, Method, Field, Start string
			StopAfter           int ` + "`json:\"stop_after\"`" + `
			Calls     []struct{ Cursor, Reply string }
		}
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		panic(err)
	}
	report := map[string]map[string]any{}
	for _, sc := range script.Scenarios {
		if sc.Method == "ObserveEntries" {
			follow := &standIn{calls: sc.Calls, limit: script.Limit, field: sc.Field}
			steps, given, end := []string{}, 0, "end"
			for page, err := range NewBookClient(follow).ObserveEntriesPages(sc.Start, script.Limit, 0) {
				var restart *ListRestart
				if errors.As(err, &restart) {
					steps = append(steps, "restart")
					continue
				}
				if err != nil {
					end = describe(err)
					break
				}
				ids := ""
				for i, e := range page.Entries {
					if i > 0 {
						ids += ","
					}
					ids += e.ID
				}
				steps = append(steps, page.Outcome.String()+":"+ids)
				if given++; given == sc.StopAfter {
					end = "stopped"
					break
				}
			}
			report[sc.Name] = map[string]any{"steps": append(steps, end), "steps_calls": follow.n, "bad": follow.bad}
			continue
		}
		if sc.Method == "ListShelves" {
			pages := &standIn{calls: sc.Calls, limit: script.Limit, field: sc.Field}
			steps, end := []string{}, "end"
			for page, err := range NewBookClient(pages).ListShelvesPages(script.Limit) {
				var restart *ListRestart
				if errors.As(err, &restart) {
					steps = append(steps, "restart")
					continue
				}
				if err != nil {
					end = describe(err)
					break
				}
				ids := func(list []Entry) string {
					out := ""
					for i, e := range list {
						if i > 0 {
							out += ","
						}
						out += e.ID
					}
					return out
				}
				steps = append(steps, "page:"+ids(page.Books)+"|"+ids(page.Notes))
			}
			report[sc.Name] = map[string]any{"pages": append(steps, end), "pages_calls": pages.n, "bad": pages.bad}
			continue
		}
		items := &standIn{calls: sc.Calls, limit: script.Limit, field: sc.Field}
		steps, given, end := []string{}, 0, "end"
		for item, err := range NewBookClient(items).ListEntriesItems(script.Limit) {
			var restart *ListRestart
			if errors.As(err, &restart) {
				steps = append(steps, "restart")
				continue
			}
			if err != nil {
				end = describe(err)
				break
			}
			steps = append(steps, "item:"+item.ID)
			if given++; given == sc.StopAfter {
				end = "stopped"
				break
			}
		}
		steps = append(steps, end)
		all := &standIn{calls: sc.Calls, limit: script.Limit, field: sc.Field}
		got, err := NewBookClient(all).ListEntriesAll(script.Limit)
		summary := "all:"
		for i, e := range got {
			if i > 0 {
				summary += ","
			}
			summary += e.ID
		}
		if err != nil {
			summary = describe(err)
		}
		report[sc.Name] = map[string]any{"items": steps, "items_calls": items.n, "all": summary, "all_calls": all.n, "bad": items.bad + all.bad}
	}
	out, _ := json.Marshal(report)
	os.Stdout.Write(out)
}
`
