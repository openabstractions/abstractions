package nativecli

import "regexp"

// The first line each vendor CLI prints for --version.
var claudeVersionLine = regexp.MustCompile(`^([1-9][0-9]{0,3}\.[0-9]{1,4}\.[0-9]{1,6}) \(Claude Code\)\r?\n?$`)
var codexVersionLine = regexp.MustCompile(`^codex-cli ([0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,6}(?:-[0-9A-Za-z]{1,32}(?:[.-][0-9A-Za-z]{1,32}){0,8})?)\r?\n?$`)
