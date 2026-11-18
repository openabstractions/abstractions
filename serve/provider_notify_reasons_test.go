package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestProviderNotifyCallersNameTheirOwnReason(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`\.notify\("([^"]*)"\)`)
	seen := map[string]string{}
	for _, name := range files {
		if filepath.Ext(name) == ".go" && len(name) > 8 && name[len(name)-8:] == "_test.go" {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range call.FindAllStringSubmatch(string(raw), -1) {
			if match[1] == "" || match[1] == "provider changed" {
				t.Fatalf("%s: caller reason %q names no event", name, match[1])
			}
			if prior, duplicate := seen[match[1]]; duplicate {
				t.Fatalf("%s and %s use the same notify reason %q", prior, name, match[1])
			}
			seen[match[1]] = name
		}
	}
	if len(seen) == 0 {
		t.Fatal("no provider notify callers found")
	}
}
