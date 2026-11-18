package main

import (
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// clockPageText renders the real Activity page with format f and writes
// 24 December 2026, 23:05:09 with the page's own shared functions.
func clockPageText(t *testing.T, f clockFormat) map[string]string {
	t.Helper()
	old := systemClockFormat
	systemClockFormat = func() clockFormat { return f }
	t.Cleanup(func() { systemClockFormat = old })
	page := panelPage(httptest.NewRequest("GET", "/work", nil), "k", "work", "Activity", workPage)
	open := regexp.MustCompile(`<html[^>]*>`).FindString(page)
	data := map[string]string{}
	for _, m := range regexp.MustCompile(`data-([a-z0-9-]+)="([^"]*)"`).FindAllStringSubmatch(open, -1) {
		key := regexp.MustCompile(`-([a-z0-9])`).ReplaceAllStringFunc(m[1], func(s string) string { return strings.ToUpper(s[1:]) })
		data[key] = strings.ReplaceAll(m[2], "&#39;", "'")
	}
	start, end := strings.Index(page, "function oaClockText("), strings.Index(page, "// The phrase reads")
	if start < 0 || end < start {
		t.Fatal("the page lacks the shared clock functions")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	script, _ := json.Marshal(page[start:end])
	dataset, _ := json.Marshal(data)
	fixture := `const vm=require('node:vm');const context={document:{documentElement:{dataset:` + string(dataset) + `}},Intl,Date,String};vm.createContext(context);vm.runInContext(` + string(script) + `,context);
context.d=new Date(2026,11,24,23,5,9);
console.log(JSON.stringify({day:vm.runInContext('oaDayText(d)',context),time:vm.runInContext('oaTimeText(d,false)',context),seconds:vm.runInContext('oaClockText(d,true)',context)}))`
	out, err := exec.CommandContext(t.Context(), node, "-e", fixture).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	got := map[string]string{}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err, string(out))
	}
	return got
}

// A customised Windows long date pattern and a 24-hour short time are what
// every page writes.
func TestClockFormatCustomisedWindowsPattern(t *testing.T) {
	got := clockPageText(t, clockFormat{Locale: "en-GB", LongDate: "dddd, d MMMM, yyyy", ShortDate: "dd.MM.yyyy", ShortTime: "HH:mm", LongTime: "HH:mm:ss"})
	if got["day"] != "Thursday, 24 December, 2026" || got["time"] != "23:05" || got["seconds"] != "23:05:09" {
		t.Fatalf("written as %v", got)
	}
}

// A 12-hour pattern with quoted text keeps its AM/PM marker.
func TestClockFormatTwelveHour(t *testing.T) {
	got := clockPageText(t, clockFormat{Locale: "en-US", LongDate: "dddd, MMMM d, yyyy 'week'", ShortTime: "h:mm tt", LongTime: "h:mm:ss tt"})
	if got["day"] != "Thursday, December 24, 2026 week" || got["time"] != "11:05 PM" || got["seconds"] != "11:05:09 PM" {
		t.Fatalf("written as %v", got)
	}
}

// A system locale Intl refuses, such as the "C" of LANG=C.UTF-8, leaves the
// browser's own locale and every page keeps its dates.
func TestClockFormatUnknownLocale(t *testing.T) {
	for _, locale := range []string{"C", "not a locale"} {
		if got := clockPageText(t, clockFormat{Locale: locale}); !strings.Contains(got["day"], "2026") || got["time"] == "" {
			t.Fatalf("locale %q written as %v", locale, got)
		}
	}
}
