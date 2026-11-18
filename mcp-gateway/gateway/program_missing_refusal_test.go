package gateway

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
)

// A chat or picture request whose engine package was removed reads
// program:missing:<provider> from the router. The sentence names the package
// by its title and where to add it, in the words the picture refusal uses.
func TestProgramMissingNamesThePackage(t *testing.T) {
	for _, c := range []struct{ reason, model, profile, want string }{
		{"program:missing:modelhost", "qwen3.6-35b-a3b", "chat",
			"qwen3.6-35b-a3b needs OpenAbstractions for llama.cpp, which isn't installed on this computer. Install it on the Set up engines page in OpenAbstractions Panel, then try again."},
		{"host:program:missing:lemonade-image", "fixture-picture", "image",
			"fixture-picture needs OpenAbstractions for Lemonade, which isn't installed on this computer. Install it on the Set up engines page in OpenAbstractions Panel, then try again."},
		{"program:missing:someone-image", "fixture", "image",
			"fixture needs someone-image, which isn't installed on this computer. Install it on the Set up engines page in OpenAbstractions Panel, then try again."},
	} {
		if got := refusalSentence(context.Background(), c.reason, c.model, c.profile); got != c.want {
			t.Errorf("%s: %q", c.reason, got)
		}
	}
}

// A provider without a title is logged once, however often it is refused.
func TestUntitledEngineIsLoggedOnce(t *testing.T) {
	var out bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(saved) })
	for range 3 {
		refusalSentence(context.Background(), "program:missing:logged-once-image", "fixture", "image")
	}
	if got := strings.Count(out.String(), "logged-once-image"); got != 1 {
		t.Fatalf("logged %d times: %q", got, out.String())
	}
}
