package agentconn

import (
	"io"
	"testing"
)

// A reply-only server that a 0.9.0 turn started may be restarted by the
// update with the resume words of that release; the server starts and
// serves the inbox with them ignored.
func TestFormerResumeWordsStartTheServer(t *testing.T) {
	args := []string{"--state-dir", t.TempDir(), "--inbox-context", "ctx", "--messages-reply-only",
		"--claude-resume-binding", "eyJ4IjoxfQ", "--claude-resume-cwd-key", "key", "--claude-resume-copy=0f8fad5b-d9cb-469f-a165-70867728950e"}
	flags, _, _, _ := commandFlags(io.Discard, "")
	replyOnly := messagesReplyOnlyFlag(flags)
	inbox := flags.String("inbox-context", "", "")
	if err := flags.Parse(startArguments(args)); err != nil {
		t.Fatal(err)
	}
	if flags.NArg() != 0 || !*replyOnly || *inbox != "ctx" {
		t.Fatalf("args %q reply-only %t inbox %q", flags.Args(), *replyOnly, *inbox)
	}
}
