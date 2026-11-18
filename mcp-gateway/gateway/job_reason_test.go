package gateway

import "testing"

// A picture job whose provider the runtime stopped after failed starts fails
// with host:start_failed:<name>; the sentence names the engine by its title,
// or the provider by its name when OpenAbstractions does not ship it (R34
// live test, D1).
func TestJobReasonSentenceForAStoppedProvider(t *testing.T) {
	if got, want := jobReasonSentence("host:start_failed:lemonade-image"), "Lemonade isn't set up on this computer. Set it up on the Set up engines page in OpenAbstractions Panel."; got != want {
		t.Fatalf("Lemonade: %q", got)
	}
	if got, want := jobReasonSentence("start_failed:someone-image"), "The someone-image service can't start on this computer. OpenAbstractions Panel shows why under Activity."; got != want {
		t.Fatalf("other provider: %q", got)
	}
	if got := pictureFailure("auto", "host:start_failed:lemonade-image"); got.Outcome != "failed" || got.Message != "Lemonade isn't set up on this computer. Set it up on the Set up engines page in OpenAbstractions Panel." {
		t.Fatalf("picture failure %+v", got)
	}
}
