package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testFixture(t *testing.T, key string) (*fixture, string) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(t.TempDir(), "requests.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	return &fixture{key: key, model: defaultModel, reply: "one two three", file: log}, log.Name()
}

func rows(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var row map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func TestStandInChecksKeyAndStreamsWithBeginningLog(t *testing.T) {
	f, logPath := testFixture(t, "test-key")
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	defer server.Close()
	call := func(method, path, key string, body string) (*http.Response, string) {
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, string(data)
	}
	if resp, _ := call("GET", "/v1/models", "wrong", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key status %d", resp.StatusCode)
	}
	resp, body := call("GET", "/v1/models", "test-key", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, defaultModel) {
		t.Fatalf("model list %d %s", resp.StatusCode, body)
	}
	request := `{"model":"oa-stand-in-chat","stream":true,"messages":[{"role":"user","content":"same beginning"}]}`
	resp, body = call("POST", "/v1/chat/completions", "test-key", request)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "data: [DONE]") || !strings.Contains(body, "one ") {
		t.Fatalf("stream %d %s", resp.StatusCode, body)
	}
	if resp, _ := call("POST", "/v1/chat/completions", "bad", request); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad chat key status %d", resp.StatusCode)
	}
	list := rows(t, logPath)
	if len(list) != 4 {
		t.Fatalf("log rows %d: %v", len(list), list)
	}
	var chat, refused map[string]any
	for _, row := range list {
		if row["path"] == "/v1/chat/completions" && row["status"].(float64) == 200 {
			chat = row
		}
		if row["path"] == "/v1/chat/completions" && row["status"].(float64) == 401 {
			refused = row
		}
	}
	if chat == nil || chat["length"].(float64) <= 0 || chat["beginning"] != "same beginning" {
		t.Fatalf("chat log row %v", chat)
	}
	if refused == nil || refused["length"].(float64) != float64(len(request)) {
		t.Fatalf("refused chat row %v", refused)
	}
}
