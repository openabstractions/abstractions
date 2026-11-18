package inferencefixture_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// cutCase is one case of the shared cut file: the request, or the rule that
// generates it, and what travels.
type cutCase struct {
	Name     string          `json:"name"`
	Frame    int             `json:"frame"`
	Request  json.RawMessage `json:"request"`
	Generate *struct {
		Messages int `json:"messages"`
		Tools    int `json:"tools"`
	} `json:"generate"`
	ToolLists      []string `json:"tool_lists"`
	MessageLists   []string `json:"message_lists"`
	PartDigests    []string `json:"part_digests"`
	InlineMessages int      `json:"inline_messages"`
	Error          string   `json:"error"`
}

// TestCppCutMatchesTheSharedFile runs the C++ chat store's cut on every case
// of chatlists-cut.json, the file the Go and JavaScript cutters also meet:
// the same tool lists, message lists, parts by digest and inline messages,
// so a chat continued from another client re-uses its stored lists.
func TestCppCutMatchesTheSharedFile(t *testing.T) {
	probe := os.Getenv("OA_CPP_CHAT_STORE_PROBE")
	if probe == "" {
		t.Skip("OA_CPP_CHAT_STORE_PROBE names no C++ chat store probe")
	}
	raw, err := os.ReadFile(privateInput(t, "..", "..", "..", "openabstractions-flat", "abstraction-inference", "testdata", "chatlists-cut.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []cutCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			args := []string{"--cut-generated", fmt.Sprint(c.Frame), ""}
			if c.Generate != nil {
				args[2] = fmt.Sprintf("%d,%d", c.Generate.Messages, c.Generate.Tools)
			} else {
				request, err := iwire.DecodeRequestV4(c.Request)
				if err != nil {
					t.Fatal(err)
				}
				args[0], args[2] = "--cut", filepath.Join(t.TempDir(), "request.json")
				if err := os.WriteFile(args[2], iwire.EncodeRequestV4At(request, 0), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := exec.CommandContext(t.Context(), probe, args...).Output()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			var got cutCase
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got.Error != "" {
				t.Fatalf("the cut refused: %s", got.Error)
			}
			slices.Sort(got.PartDigests)
			want := []any{c.ToolLists, c.MessageLists, c.PartDigests, c.InlineMessages}
			have := []any{got.ToolLists, got.MessageLists, got.PartDigests, got.InlineMessages}
			if fmt.Sprint(want) != fmt.Sprint(have) {
				t.Fatalf("cut\n got  tool lists %v\n      message lists %v\n      parts %v\n      inline %d\n want tool lists %v\n      message lists %v\n      parts %v\n      inline %d",
					got.ToolLists, got.MessageLists, got.PartDigests, got.InlineMessages, c.ToolLists, c.MessageLists, c.PartDigests, c.InlineMessages)
			}
		})
	}
}
