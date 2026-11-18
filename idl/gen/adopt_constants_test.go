package main

import (
	"go/scanner"
	gotoken "go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// formatVerb is a fmt verb in an emitter's template, such as %[4]s or %-12d;
// its digits are positions and widths.
var formatVerb = regexp.MustCompile(`%[-+# 0]*\d*(?:\.\d+)?(?:\[\d+\])?[a-zA-Z]`)

// number is a decimal literal in emitted text.
var number = regexp.MustCompile(`-?\d+(?:\.\d+)?`)

// No adoption or crash hook emitter writes a level or timeout itself: every
// one comes from the definition's constants (adoptConstantNames). The test
// forbids, in each emitter's Go code and in the text it emits, the nonzero
// values of those constants as numbers and any decimal fraction, the form a
// timeout in seconds takes.
func TestAdoptionEmittersHoldNoLevelOrTimeoutLiteral(t *testing.T) {
	constants, err := adoptConstants(productionLogging(t))
	if err != nil {
		t.Fatal(err)
	}
	checkNoConstantLiterals(t, constants, "adopt_*.go", "crash_hook_*.go")
}

// checkNoConstantLiterals forbids, in the Go code of the emitters the
// patterns match and in the text they emit, the nonzero values of constants
// and their negations as numbers, and any decimal fraction.
func checkNoConstantLiterals(t *testing.T, constants map[string]int64, patterns ...string) {
	t.Helper()
	forbidden := map[int64]string{}
	for name, value := range constants {
		if value != 0 {
			forbidden[value] = name
		}
	}
	for name, value := range constants {
		if _, taken := forbidden[-value]; value != 0 && !taken {
			forbidden[-value] = name
		}
	}
	var files []string
	for _, pattern := range patterns {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	if len(files) == 0 {
		t.Fatalf("no emitters match %v", patterns)
	}
	word := func(b byte) bool {
		return b == '_' || b == '.' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		set := gotoken.NewFileSet()
		var s scanner.Scanner
		s.Init(set.AddFile(file, set.Base(), len(source)), source, nil, scanner.ScanComments)
		for {
			pos, tok, lit := s.Scan()
			if tok == gotoken.EOF {
				break
			}
			where := set.Position(pos)
			switch tok {
			case gotoken.INT:
				if v, err := strconv.ParseInt(lit, 0, 64); err == nil && forbidden[v] != "" && !strings.HasPrefix(lit, "0x") {
					t.Errorf("%s:%d: literal %s; take it from %s", file, where.Line, lit, forbidden[v])
				}
			case gotoken.FLOAT:
				t.Errorf("%s:%d: literal %s; a timeout comes from the definition's constants", file, where.Line, lit)
			case gotoken.STRING:
				text := lit
				if unquoted, err := strconv.Unquote(lit); err == nil {
					text = unquoted
				}
				text = formatVerb.ReplaceAllString(text, " ")
				for _, at := range number.FindAllStringIndex(text, -1) {
					if at[0] > 0 && word(text[at[0]-1]) || at[1] < len(text) && word(text[at[1]]) {
						continue
					}
					n := text[at[0]:at[1]]
					if strings.Contains(n, ".") {
						t.Errorf("%s:%d: emitted literal %s; a timeout comes from the definition's constants", file, where.Line, n)
						continue
					}
					if v, err := strconv.ParseInt(n, 10, 64); err == nil && forbidden[v] != "" {
						t.Errorf("%s:%d: emitted literal %s; take it from %s", file, where.Line, n, forbidden[v])
					}
				}
			}
		}
	}
}

// Generation fails, in every language with an adoption emitter, when one of
// the adoption constants is absent from the definition. The JavaScript crash
// hook also needs crash_report_timeout_ms without --adopt.
func TestAdoptionNeedsEveryConstant(t *testing.T) {
	path := productionFile(t, "abstraction-logging/logging.thrift")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range adoptConstantNames {
		line := regexp.MustCompile(`(?m)^const i(?:32|64) ` + regexp.QuoteMeta(name) + ` = .*$`)
		if len(line.FindAll(source, -1)) != 1 {
			t.Fatalf("logging.thrift declares %s other than once", name)
		}
		dir := t.TempDir()
		definition := filepath.Join(dir, "logging.thrift")
		if err := os.WriteFile(definition, line.ReplaceAll(source, nil), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, lang := range adoptLanguages(nil) {
			err := run([]string{definition, filepath.Join(dir, "out-"+lang), lang, "--adopt-only"}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s without %s: %v", lang, name, err)
			}
		}
		if name == crashReportTimeout {
			err := run([]string{definition, filepath.Join(dir, "out-js"), "javascript", "--named-codecs"}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("javascript crash hook without %s: %v", name, err)
			}
		}
	}
}
