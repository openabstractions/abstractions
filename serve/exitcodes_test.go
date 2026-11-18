package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// helpExitEntry is one "N word (detail)" entry of an "Exit codes:" paragraph.
var helpExitEntry = regexp.MustCompile(`^([0-9]+) ([a-z ]+?)(?: \((.+)\))?$`)

// helpExitCodes parses the "Exit codes:" paragraph of a help page: the text
// from "Exit codes:" to its first full stop outside parentheses. It returns
// the paragraph's entries, or nil when the page has none.
func helpExitCodes(t *testing.T, page string) []string {
	t.Helper()
	start := strings.Index(page, "Exit codes:")
	if start < 0 {
		return nil
	}
	text := strings.Join(strings.Fields(page[start+len("Exit codes:"):]), " ")
	depth, end := 0, len(text)
	for i, r := range text {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case '.':
			if depth == 0 && (i+1 == len(text) || text[i+1] == ' ') {
				end = i
			}
		}
		if end != len(text) {
			break
		}
	}
	text = text[:end]
	var entries []string
	depth, from := 0, 0
	for i, r := range text {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				entries = append(entries, strings.TrimSpace(text[from:i]))
				from = i + 1
			}
		}
	}
	return append(entries, strings.TrimSpace(text[from:]))
}

// checkHelpExitCodes fails unless every entry of page's "Exit codes:"
// paragraph names a code of exitTable by that row's word.
func checkHelpExitCodes(t *testing.T, where, page string) int {
	t.Helper()
	words := map[int]string{}
	for _, row := range exitTable {
		words[row.code] = row.word
	}
	entries := helpExitCodes(t, page)
	seen := map[int]bool{}
	for _, entry := range entries {
		m := helpExitEntry.FindStringSubmatch(entry)
		if m == nil {
			t.Errorf("%s: exit entry %q is not \"N word (detail)\"", where, entry)
			continue
		}
		code, _ := strconv.Atoi(m[1])
		word, ok := words[code]
		if !ok {
			t.Errorf("%s: exit code %d is not in the binary's table", where, code)
			continue
		}
		if m[2] != word {
			t.Errorf("%s: exit code %d reads %q; the table names it %q", where, code, m[2], word)
		}
		if seen[code] {
			t.Errorf("%s: exit code %d is documented twice", where, code)
		}
		seen[code] = true
	}
	return len(entries)
}

// Every "Exit codes:" paragraph in the command's source names each code by
// the one table's word (RUN-E2), and the help pages the binary prints say the
// same through the real entry point.
func TestEveryHelpExitCodeComesFromTheTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	pages := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(source)
		for {
			i := strings.Index(text, "\nExit codes:")
			if i < 0 {
				break
			}
			paragraph := text[i+1:]
			if j := strings.IndexAny(paragraph, "`"); j >= 0 {
				paragraph = paragraph[:j]
			}
			if checkHelpExitCodes(t, file, paragraph) == 0 {
				t.Errorf("%s: an empty Exit codes: paragraph", file)
			}
			pages++
			text = text[i+1+len("Exit codes:"):]
		}
	}
	if pages < 20 {
		t.Fatalf("read %d Exit codes: paragraphs; the source has more", pages)
	}

	top, _, code := runMain(t, "--help")
	if code != 0 {
		t.Fatalf("--help exited %d", code)
	}
	for _, row := range exitTable {
		line := regexp.MustCompile(`(?m)^  ` + strconv.Itoa(row.code) + ` +` + regexp.QuoteMeta(row.word) + `  `)
		if !line.MatchString(top) {
			t.Errorf("openabstractions --help does not print the table row %d %s:\n%s", row.code, row.word, top)
		}
	}
	for _, args := range [][]string{
		{"download"}, {"jobs"}, {"jobs", "migrate-legacy"}, {"start"}, {"serve", "runtime"},
		{"applications"}, {"app"}, {"engine"}, {"models"}, {"rights"}, {"questions"}, {"status", "describe"},
	} {
		page, _, code := runMain(t, append(args, "--help")...)
		where := "openabstractions " + strings.Join(args, " ") + " --help"
		if code != 0 {
			t.Fatalf("%s exited %d", where, code)
		}
		if checkHelpExitCodes(t, where, page) == 0 {
			t.Errorf("%s prints no Exit codes: paragraph", where)
		}
	}
}

// The numbers each command's names stand for are ruling 24's: start's 3 is
// now 1 and its 4 is 3; jobs' and download's 4 is 1, 6 is 4 and 7 is 6.
func TestExitNamesKeepRulingTwentyFourNumbers(t *testing.T) {
	for name, c := range map[string][2]int{
		"done":                  {oasetup.ExitDone, 0},
		"not now":               {oasetup.ExitNotNow, 1},
		"misuse":                {oasetup.ExitUsage, 2},
		"refused":               {oasetup.ExitRefused, 3},
		"unknown":               {oasetup.ExitUnknown, 4},
		"failed":                {oasetup.ExitFailed, 5},
		"still waiting":         {oasetup.ExitWaiting, 6},
		"interrupted":           {oasetup.ExitInterrupted, 130},
		"runtime not resolved":  {oasetup.ExitNotResolved, 1},
		"unavailable":           {oasetup.ExitUnavailable, 1},
		"typed refusal":         {oasetup.ExitRefusedCall, 3},
		"work ended":            {oasetup.ExitEnded, 5},
		"uncertain":             {oasetup.ExitUncertain, 4},
		"upgrade in progress":   {oasetup.ExitUpgradeInProgress, 1},
		"virtualized profile":   {oasetup.ExitVirtualizedProfile, 3},
		"migration conflict":    {oasetup.ExitConflict, 3},
		"runtime job host":      {oasetup.ExitHostActive, 1},
		"an unclassified error": {oasetup.ExitUnclassified, 1},
	} {
		if c[0] != c[1] {
			t.Errorf("%s exits %d, want %d", name, c[0], c[1])
		}
	}
	seen := map[int]bool{}
	for _, row := range exitTable {
		if seen[row.code] {
			t.Errorf("the table lists %d twice", row.code)
		}
		seen[row.code] = true
	}
}

// start's remaining failures exit failed (5); its upgrade refusal (1) and
// virtualized refusal (3) keep their own codes.
func TestStartOtherFailureExitsFailed(t *testing.T) {
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { return context.DeadlineExceeded },
		Ready:    func(context.Context) (bool, error) { return false, nil }}
	if got := exitStatus(failedOtherwise(oasetup.StartInstalled(context.Background(), h))); got != 5 {
		t.Fatalf("a start that failed exits %d, want 5", got)
	}
	for want, refusal := range map[int]error{
		1: &oasetup.ExitError{Code: oasetup.ExitUpgradeInProgress, Err: errors.New("refused")},
		3: &oasetup.ExitError{Code: oasetup.ExitVirtualizedProfile, Err: errors.New("refused")},
	} {
		h.Activate = func(context.Context) error { return refusal }
		if got := exitStatus(failedOtherwise(oasetup.StartInstalled(context.Background(), h))); got != want {
			t.Fatalf("start refusal exits %d, want %d", got, want)
		}
	}
	if failedOtherwise(nil) != nil {
		t.Fatal("a start that succeeded failed")
	}
}

// The moved codes through the real entry point, against a runtime: an
// unknown application's removal exits 4 (was 6) and a grant waiting for the
// person exits 6 (was 7). jobs migrate-legacy's 1 (was 5) and 3 (was 4) run
// through the built binary in TestJobsMigrateLegacyCommandEndToEnd.
func TestMovedExitCodesThroughTheCLI(t *testing.T) {
	g := startChangeGate(t, 0)
	endpoint := g.options.endpoint

	_, stderr, code := runMain(t, "applications", "remove", "never-registered", "--endpoint", endpoint, "--timeout", "10s")
	if code != 4 {
		t.Errorf("applications remove of an unknown application exited %d, want 4 (unknown): %s", code, stderr)
	}

	_, stderr, code = runMain(t, append(append([]string{"rights"}, g.grantArgs(probeBinary(t), "--wait", "0s")...), "--endpoint", endpoint)...)
	if code != 6 || !strings.Contains(stderr, "pending") {
		t.Errorf("a grant waiting for the person exited %d, want 6 (still waiting): %s", code, stderr)
	}
}
