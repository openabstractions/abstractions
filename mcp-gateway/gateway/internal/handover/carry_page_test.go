package handover

import (
	"bytes"
	"encoding/json"
	"testing"
)

// The successor's first message read carries the cursor of the page this
// process showed the host, so that read acknowledges it; a read that names
// its own cursor, other calls and every later read pass unchanged.
func TestSuccessorFirstReadAcknowledgesTheShownPage(t *testing.T) {
	var successor bytes.Buffer
	s := testRelay()
	s.successor = nopCloser{&successor}
	s.opts.UnreadPage = func() string { return "page-1" }
	write := func(line string) map[string]any {
		t.Helper()
		successor.Reset()
		if _, err := (hostLineWriter{s}).Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		var got struct {
			ID     any `json:"id"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(successor.Bytes(), &got); err != nil {
			t.Fatalf("%q: %v", successor.String(), err)
		}
		return got.Params.Arguments
	}
	if args := write(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"oa_messages_send","arguments":{"body":"x"}}}`); args["after"] != nil {
		t.Fatalf("a send carried the page: %v", args)
	}
	if args := write(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"oa_messages_wait","arguments":{"wait_ms":0}}}`); args["after"] != "page-1" || args["wait_ms"] != float64(0) {
		t.Fatalf("the first read carries %v", args)
	}
	if args := write(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"oa_messages_wait","arguments":{"wait_ms":0}}}`); args["after"] != nil {
		t.Fatalf("a later read carried the page: %v", args)
	}

	own := testRelay()
	own.successor = nopCloser{&successor}
	own.opts.UnreadPage = func() string { return "page-1" }
	s = own
	if args := write(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"oa_messages_read","arguments":{"after":"mine"}}}`); args["after"] != "mine" {
		t.Fatalf("a read naming its own cursor carries %v", args)
	}
}
