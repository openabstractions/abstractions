package agentconn

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	codexAttachThread = "01a10a6d-d9f4-7c61-9e33-4fe29defa7c6"
	codexOtherThread  = "01a18f6b-dab3-72a1-9b80-bf15c18a939f"
)

// codexAttachFixtureMain is an inert stand-in for the Codex CLI. It answers
// the sign-in status, a two-thread app-server listing, and records the
// delivery arguments; it holds no model, account or vendor settings.
func codexAttachFixtureMain() bool {
	if os.Getenv("OA_CODEX_ATTACH_FIXTURE") != "1" || len(os.Args) < 2 {
		return false
	}
	switch {
	case len(os.Args) == 2 && os.Args[1] == "--version":
		_, _ = io.WriteString(os.Stdout, "codex-cli 0.166.0")
	case len(os.Args) == 2 && os.Args[1] == "app-server":
		codexAppServerFixture(os.Stdin, os.Stdout)
	case len(os.Args) == 3 && os.Args[1] == "queue" && os.Args[2] == "--help":
		if os.Getenv("OA_CODEX_ATTACH_NO_RESUME") == "1" {
			_, _ = io.WriteString(os.Stdout, "Options:\n  --thread\n")
		} else {
			_, _ = io.WriteString(os.Stdout, "Options:\n  --resume\n")
		}
	case os.Args[1] == "queue" && os.Getenv("OA_CODEX_QUEUE_FILE") != "":
		// codex queue --thread <T> --message <text> --resume adds one input.
		if len(os.Args) != 7 || os.Args[2] != "--thread" || os.Args[4] != "--message" || os.Args[6] != "--resume" {
			os.Exit(4)
		}
		id, err := codexQueueFixtureAdd(os.Args[3], os.Args[5])
		if err != nil {
			os.Exit(4)
		}
		_, _ = io.WriteString(os.Stdout, "Queued message "+id+" for thread "+os.Args[3]+".\n")
	case os.Args[1] == "queue" || os.Args[1] == "exec":
		if want := os.Getenv("OA_CODEX_ATTACH_CWD"); os.Args[1] == "exec" && want != "" {
			// A headless resume runs in the thread's own folder.
			if cwd, err := os.Getwd(); err != nil || !strings.EqualFold(filepath.Clean(cwd), filepath.Clean(want)) {
				os.Exit(6)
			}
		}
		raw, _ := json.Marshal(os.Args[1:])
		if os.WriteFile(os.Getenv("OA_CODEX_ATTACH_MARKER"), raw, 0o600) != nil {
			os.Exit(4)
		}
		if os.Args[1] == "queue" {
			_, _ = io.WriteString(os.Stderr, os.Getenv("OA_CODEX_ATTACH_QUEUE_WARNING"))
		}
	default:
		os.Exit(4)
	}
	return true
}

// codexAppServerFixture answers initialize, account/read and thread/list in
// the public app-server shape and exits at end of input. The account is
// OA_CODEX_ATTACH_ACCOUNT's type, "none" for no account; unset, account/read
// is answered method-not-found, as an app-server without it answers.
func codexAppServerFixture(in io.Reader, out io.Writer) {
	lines := bufio.NewScanner(in)
	initialized, experimental := false, false
	for lines.Scan() {
		var request struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
			Params struct {
				Capabilities struct {
					ExperimentalAPI bool `json:"experimentalApi"`
				} `json:"capabilities"`
				ThreadID string  `json:"threadId"`
				ID       string  `json:"queuedSubmissionId"`
				Limit    int     `json:"limit"`
				Cursor   *string `json:"cursor"`
			} `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &request) != nil {
			os.Exit(4)
		}
		var result any
		switch request.Method {
		case "initialize":
			experimental = request.Params.Capabilities.ExperimentalAPI
			result = map[string]any{"userAgent": "fixture"}
		case "thread/queue/list", "thread/queue/delete":
			// The queue methods are experimental, as in the vendor protocol.
			if !initialized || !experimental || os.Getenv("OA_CODEX_QUEUE_FILE") == "" {
				os.Exit(4)
			}
			var err error
			if request.Method == "thread/queue/list" {
				result, err = codexQueueFixtureList(request.Params.ThreadID, request.Params.Limit, request.Params.Cursor)
			} else {
				result, err = codexQueueFixtureDelete(request.Params.ThreadID, request.Params.ID)
			}
			if err != nil {
				os.Exit(4)
			}
		case "initialized":
			initialized = true
			continue
		case "account/read":
			if !initialized {
				os.Exit(4)
			}
			switch account := os.Getenv("OA_CODEX_ATTACH_ACCOUNT"); account {
			case "":
				raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *request.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
				_, _ = out.Write(append(raw, '\n'))
				continue
			case "none":
				result = map[string]any{"account": nil, "requiresOpenaiAuth": true}
			case "chatgpt":
				result = map[string]any{"account": map[string]any{"type": account, "email": nil, "planType": "plus"}, "requiresOpenaiAuth": true}
			default:
				result = map[string]any{"account": map[string]any{"type": account}, "requiresOpenaiAuth": true}
			}
		case "thread/list":
			if !initialized {
				os.Exit(4)
			}
			current := attachFixtureFolder("work", "current")
			if cwd := os.Getenv("OA_CODEX_ATTACH_CWD"); cwd != "" {
				current = cwd
			}
			result = map[string]any{"data": []map[string]any{
				{"id": codexOtherThread, "cwd": attachFixtureFolder("work", "older"), "updatedAt": 1793300000, "preview": "never read"},
				{"id": codexAttachThread, "cwd": current, "updatedAt": 1793400000},
				{"id": "not-a-thread", "cwd": attachFixtureFolder("x"), "updatedAt": 1},
			}, "nextCursor": nil}
		default:
			os.Exit(4)
		}
		_, _ = io.WriteString(out, `{"jsonrpc":"2.0","method":"notice","params":{}}`+"\n")
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *request.ID, "result": result})
		_, _ = out.Write(append(raw, '\n'))
	}
}

// Discovery speaks the app-server's own protocol, keeps well-formed threads
// newest first, labels each by its folder name only and reads no content.
func TestCodexAttachThreadsFromAppServer(t *testing.T) {
	threads, err := codexAttachThreads(context.Background(), func(_ context.Context, input *os.File, out io.Writer) error {
		codexAppServerFixture(input, out)
		return nil
	})
	if err != nil || len(threads) != 2 {
		t.Fatal(threads, err)
	}
	if threads[0].Session != codexAttachThread || threads[0].Folder != "current" || threads[0].Updated != 1793400000000 || threads[1].Session != codexOtherThread {
		t.Fatalf("%+v", threads)
	}
	if _, err := codexAttachThreads(context.Background(), func(context.Context, *os.File, io.Writer) error {
		return errors.New("app-server failed to start")
	}); agentSessionReason(err) != "session_discovery_unavailable" {
		t.Fatal(err)
	}
	// A server that reads input and never answers ends at the caller's budget.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := codexAttachThreads(ctx, func(_ context.Context, input *os.File, _ io.Writer) error {
		_, _ = io.Copy(io.Discard, input)
		return nil
	}); agentSessionReason(err) != "session_discovery_unavailable" {
		t.Fatal("silent server held discovery", err)
	}
}

// The fixture's host queue is a JSON file of every thread's queued inputs, in
// queue order, as Codex keeps them in its home.
type codexQueueFixtureItem struct {
	ID, Thread, Text string
}

func codexQueueFixtureLoad() ([]codexQueueFixtureItem, error) {
	raw, err := os.ReadFile(os.Getenv("OA_CODEX_QUEUE_FILE"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []codexQueueFixtureItem
	return items, json.Unmarshal(raw, &items)
}

func codexQueueFixtureStore(items []codexQueueFixtureItem) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return os.WriteFile(os.Getenv("OA_CODEX_QUEUE_FILE"), raw, 0o600)
}

func codexQueueFixtureAdd(thread, text string) (string, error) {
	items, err := codexQueueFixtureLoad()
	if err != nil {
		return "", err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(nonce[:])
	return id, codexQueueFixtureStore(append(items, codexQueueFixtureItem{ID: id, Thread: thread, Text: text}))
}

func codexQueueFixtureList(thread string, limit int, cursor *string) (any, error) {
	items, err := codexQueueFixtureLoad()
	if err != nil {
		return nil, err
	}
	start := 0
	if cursor != nil {
		if _, err := fmt.Sscan(*cursor, &start); err != nil {
			return nil, err
		}
	}
	if limit <= 0 || limit > 2 {
		limit = 2 // small pages exercise the cursor
	}
	data := []map[string]any{}
	var next any
	seen := 0
	for _, item := range items {
		if item.Thread != thread {
			continue
		}
		if seen >= start && len(data) < limit {
			data = append(data, map[string]any{"id": item.ID, "clientUserMessageId": item.ID, "input": []map[string]any{{"type": "text", "text": item.Text, "text_elements": []any{}}}, "responsesapiClientMetadata": nil})
		} else if seen >= start {
			next = fmt.Sprint(start + limit)
			break
		}
		seen++
	}
	return map[string]any{"data": data, "nextCursor": next}, nil
}

func codexQueueFixtureDelete(thread, id string) (any, error) {
	items, err := codexQueueFixtureLoad()
	if err != nil {
		return nil, err
	}
	for n, item := range items {
		if item.Thread == thread && item.ID == id {
			return map[string]any{"deleted": true}, codexQueueFixtureStore(append(items[:n], items[n+1:]...))
		}
	}
	return map[string]any{"deleted": false}, nil
}
