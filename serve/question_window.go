package main

import (
	"fmt"
	"io"
)

// questionWindowWatching reports whether this account's question window
// watches in this session; where no window claim exists it reports none.
var questionWindowWatching = func() bool { return presenterClaimHeld != nil && presenterClaimHeld() }

// noQuestionWindowWords is the line a waiting command writes when no question
// window watches: the person answers in the Panel, and the command keeps
// waiting for that answer.
const noQuestionWindowWords = "This needs the person's answer in the Panel. No question window is open now; waiting for the answer until the question ends or Ctrl+C."

// noteNoQuestionWindow writes noQuestionWindowWords to w at once when no
// question window watches. The command goes on waiting either way.
func noteNoQuestionWindow(w io.Writer) {
	if !questionWindowWatching() {
		//unchecked: a notice beside the wait; the command's outcome does not depend on it
		fmt.Fprintln(w, noQuestionWindowWords)
	}
}
