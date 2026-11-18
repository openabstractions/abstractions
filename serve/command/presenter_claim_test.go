package command

import (
	"strings"
	"testing"
)

func TestQuestionPresenterClaimNamesAccountAndEndpoint(t *testing.T) {
	a := QuestionPresenterClaim("S-1-5-21-1-1001", "")
	b := QuestionPresenterClaim("S-1-5-21-1-1002", "")
	c := QuestionPresenterClaim("S-1-5-21-1-1001", "other")
	if a == b || a == c || b == c {
		t.Fatalf("claims collide: %q %q %q", a, b, c)
	}
	if !strings.HasPrefix(a, `Local\`) || strings.Count(a, `\`) != 1 || !strings.HasSuffix(a, ".S-1-5-21-1-1001") {
		t.Fatalf("claim %q is not one session-local name ending in its account", a)
	}
	// The earlier name is the one 0.9.0 to preview 6 hold for the installed runtime.
	if got := EarlierQuestionPresenterClaim(""); got != `Local\OpenAbstractions.QuestionPresenter.e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855` {
		t.Fatalf("earlier claim %q", got)
	}
	if !strings.HasPrefix(a, EarlierQuestionPresenterClaim("")+".") {
		t.Fatalf("claim %q does not extend the earlier name", a)
	}
}
