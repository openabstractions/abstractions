package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioLinesValidateAndNormalizeWholeLine(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, test := range []struct {
		name, line, want string
	}{
		{"space", ping + " ", ping + "\n"},
		{"tab", ping + "\t", ping + "\n"},
		{"two values", ping + " " + ping, ""},
		{"garbage", ping + "garbage", ""},
		{"batch", "[" + ping + "," + ping + "]", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out, answered bytes.Buffer
			answer := func(line []byte) error { answered.Write(line); return nil }
			if err := copyJSONRPCLines(strings.NewReader(test.line+"\n"+ping+"\n"), &out, answer, nil); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), test.want+ping+"\n"; got != want {
				t.Fatalf("forwarded %q, want %q", got, want)
			}
			if rejected := test.want == ""; rejected != (answered.Len() != 0) {
				t.Fatalf("answered %q for a line rejected=%v", answered.String(), rejected)
			}
		})
	}
}

// stdioErrorLine is one JSON-RPC error response the guard wrote.
type stdioErrorLine struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result json.RawMessage `json:"result"`
}

// TestGuardedStdioAnswersEveryRejectedLine runs an SDK server on the
// helper's guarded stdio. Each rejected host line gets a JSON-RPC error
// response with the request's id where it can be read, a log line, and the
// connection keeps serving. An overlong line is answered without buffering
// past the limit.
func TestGuardedStdioAnswersEveryRejectedLine(t *testing.T) {
	fromHost, toServer := io.Pipe()
	fromServer, toHost := io.Pipe()
	var reportMu sync.Mutex
	var reports []string
	report := func(problem string) {
		reportMu.Lock()
		defer reportMu.Unlock()
		reports = append(reports, problem)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "guard", Version: "1"}, nil)
	ctx := testCaller(t)
	served := make(chan error, 1)
	go func() { served <- server.Run(ctx, guardedStdio(fromHost, toHost, report)) }()
	t.Cleanup(func() { _ = toServer.Close(); _ = fromServer.Close() })

	responses := make(chan stdioErrorLine, 16)
	go func() {
		lines := bufio.NewScanner(fromServer)
		lines.Buffer(nil, 4<<20)
		for lines.Scan() {
			var line stdioErrorLine
			if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
				t.Errorf("host read %q: %v", lines.Text(), err)
			}
			responses <- line
		}
		close(responses)
	}()
	next := func(step string) stdioErrorLine {
		t.Helper()
		select {
		case line, ok := <-responses:
			if !ok {
				t.Fatalf("%s: the connection closed", step)
			}
			return line
		case <-time.After(testBound(t)):
			t.Fatalf("%s: no response", step)
		}
		return stdioErrorLine{}
	}
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(toServer, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}

	overlong := `{"jsonrpc":"2.0","id":"big-1","method":"tools/call","params":{"pad":"` + strings.Repeat("x", 3*agentStdioLineLimit) + `"}}`
	cutBeforeID := `{"jsonrpc":"2.0","method":"tools/call","params":{"pad":"` + strings.Repeat("x", 2*agentStdioLineLimit) + `"},"id":7}`
	for _, test := range []struct {
		name, line, id string
		code           int64
	}{
		{"overlong", overlong, `"big-1"`, -32600},
		{"overlong id after the cut", cutBeforeID, "null", -32600},
		{"not JSON", `{"jsonrpc":"2.0","id":3,"method":`, "null", -32700},
		{"trailing value", `{"jsonrpc":"2.0","id":4,"method":"ping"} {}`, "null", -32700},
		{"batch", `[{"jsonrpc":"2.0","id":5,"method":"ping"}]`, "null", -32600},
		{"no version", `{"id":6,"method":"ping"}`, "6", -32600},
		{"response without version", `{"id":8,"result":{}}`, "null", -32600},
	} {
		send(test.line)
		got := next(test.name)
		if got.Error == nil || got.Error.Code != test.code || string(got.ID) != test.id || got.JSONRPC != "2.0" {
			t.Fatalf("%s: answered %+v (id %s), want code %d and id %s", test.name, got.Error, got.ID, test.code, test.id)
		}
	}

	send(`{"jsonrpc":"2.0","id":"after","method":"ping"}`)
	if got := next("ping after the rejected lines"); got.Error != nil || string(got.ID) != `"after"` || got.Result == nil {
		t.Fatalf("ping answered %+v (id %s)", got.Error, got.ID)
	}
	reportMu.Lock()
	logged := len(reports)
	reportMu.Unlock()
	if logged != 7 {
		t.Fatalf("logged %d lines, want one per rejected line: %q", logged, reports)
	}
	_ = toServer.Close()
	select {
	case <-served:
	case <-time.After(testBound(t)):
		t.Fatal("the server did not end with the host's stdin")
	}
}
