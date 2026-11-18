package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// movedOptionsJSON maps each option `models host` gave up to the engine
// package whose own program took it over, by engines.tsv id. An option with
// a value, such as --video-kind=torch, moved for that value only.
//
//go:embed moved_options.json
var movedOptionsJSON []byte

// movedTable is moved_options.json: options holds the moved `models host`
// options; hosted_words holds the words an earlier model host line carried
// for a hosted model, which an engine package's recipe now holds;
// package_words holds the words that move to another package facet.
type movedTable struct {
	Options     map[string]string `json:"options"`
	HostedWords []hostedWordRow   `json:"hosted_words"`
	// PackageWords are the words of an earlier provider line that move to
	// another engine package facet (packageWordRow).
	PackageWords []packageWordRow `json:"package_words"`
	// LineDefaults are the values an earlier model host line wrote for a
	// word the person did not give, which the provider program reads.
	LineDefaults map[string]string `json:"line_defaults"`
}

var moved = func() movedTable {
	var table movedTable
	if err := json.Unmarshal(movedOptionsJSON, &table); err != nil {
		slog.Warn("models host: the moved options table is unreadable", "error", err)
	}
	if table.Options == nil {
		table.Options = map[string]string{}
	}
	return table
}()

var movedOptions = moved.Options

// movedOption is the first of args that moved to an engine package, in the
// spelling the table lists, or "".
func movedOption(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return ""
		}
		name, value, inline, isFlag := serveFlag(args[i])
		if !isFlag {
			continue
		}
		if _, ok := movedOptions[name]; ok {
			return name
		}
		if !inline && i+1 < len(args) {
			value = args[i+1]
		}
		if _, ok := movedOptions[name+"="+value]; ok {
			return name + " " + value
		}
	}
	return ""
}

// movedOptionMistake is the misuse answer for a moved option: one sentence
// naming the package that took it over and its command, and where to get the
// package when it is not installed.
func movedOptionMistake(diagnostics io.Writer, command, option string) error {
	id := movedOptions[strings.Replace(option, " ", "=", 1)]
	installer, _ := product.EngineInstallerOf(id)
	program := strings.TrimSuffix(installer.Program, ".exe")
	sentence := fmt.Sprintf("`%s` moved to OpenAbstractions for %s: run `%s declare --help`.", option, installer.Title, program)
	if program == "" || !movedPackageInstalled(program) {
		sentence += " Get it from " + installer.Download + "."
	}
	return oasetup.WriteMistake(diagnostics, fmt.Errorf("%s: %s", command, sentence), fmt.Sprintf("openabstractions %s: %s\n", command, sentence))
}

// movedPackageInstalled reports a package program in the runtime's tools
// folder. Tests replace it.
var movedPackageInstalled = func(program string) bool { return siblingProgram(program) != "" }

// movedCommand is the declare command of the package that took over the
// first of words the table lists, or "".
func movedCommand(words []string) string {
	for _, word := range words {
		if installer, ok := product.EngineInstallerOf(movedOptions[word]); ok && installer.Program != "" {
			return strings.TrimSuffix(installer.Program, ".exe") + " declare"
		}
	}
	return ""
}
