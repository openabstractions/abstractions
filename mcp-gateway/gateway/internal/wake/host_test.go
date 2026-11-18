package wake

import (
	"strings"
	"testing"
)

func TestResumeMetadataReachesTheHostCommandUnparsed(t *testing.T) {
	sent := &Resume{Context: "native-1", Binding: `{"chat_id":"c1"}`, Host: "opaque/value", Revision: strings.Repeat("ab", 32)}
	got, err := ParseResume(map[string]any{ResumeMetaKey: sent.Metadata()}, nil)
	if err != nil || got.Host != "opaque/value" {
		t.Fatal(got, err)
	}
}
