package agentconn

import (
	"regexp"
	"strings"
)

// formerResumeWord matches a resume word an earlier release put on a
// reply-only server's command line. Those servers now read the binding from
// the chat itself, so the word and its value carry nothing.
var formerResumeWord = regexp.MustCompile(`^--?[a-z]+-resume-(?:binding|cwd-key|copy)$`)

// startArguments returns the server's command line without the former resume
// words and their values.
func startArguments(args []string) []string {
	kept := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		name, _, valued := strings.Cut(args[i], "=")
		if !formerResumeWord.MatchString(name) {
			kept = append(kept, args[i])
			continue
		}
		if !valued && i+1 < len(args) {
			i++
		}
	}
	return kept
}
