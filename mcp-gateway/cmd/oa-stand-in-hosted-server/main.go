// Command oa-stand-in-hosted-server is the update lane's stand-in hosted
// model server. It runs inside the Windows Sandbox, answers an
// OpenAI-compatible model list and streamed chat, checks the test key, and
// appends every request's length, time, status and first chat message
// beginning to a JSON-lines log.
package main

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultModel = "oa-stand-in-chat"
	defaultReply = "Hello from the stand-in hosted server."
	maxBody      = 8 << 20
)

type fixture struct {
	key, model, reply string
	mu                sync.Mutex
	file              *os.File
}

func (f *fixture) record(row map[string]any) {
	data, _ := json.Marshal(row)
	data = append(data, '\n')
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = f.file.Write(data)
	_ = f.file.Sync()
}

func beginning(request map[string]any) string {
	messages, _ := request["messages"].([]any)
	if len(messages) == 0 {
		return ""
	}
	first, _ := messages[0].(map[string]any)
	if first == nil {
		return ""
	}
	switch content := first["content"].(type) {
	case string:
		return content
	case []any:
		var out strings.Builder
		for _, part := range content {
			if p, ok := part.(map[string]any); ok {
				if text, ok := p["text"].(string); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String()
	}
	return ""
}

func jsonBytes(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func writeJSON(w http.ResponseWriter, status int, value any) int {
	data := jsonBytes(value)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
	return len(data)
}

func authorized(r *http.Request, key string) bool {
	want := "Bearer " + key
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) == 1
}

func (f *fixture) handler(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	startedMono := time.Now()
	var body []byte
	length := 0
	if r.ContentLength > 0 {
		length = int(r.ContentLength)
	}
	if length > maxBody {
		r.Body.Close()
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": map[string]any{"message": "request body too large"}})
		f.record(map[string]any{"time": started.UTC().Format("2006-01-02T15:04:05Z"), "epoch_ms": started.UnixMilli(),
			"method": r.Method, "path": r.URL.Path, "length": length, "status": http.StatusRequestEntityTooLarge,
			"response_length": 0, "duration_ms": float64(time.Since(startedMono).Microseconds()) / 1000})
		return
	}
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		length = len(body)
	}
	defer r.Body.Close()
	status, responseLength := 500, 0
	var around string
	hasBeginning := false
	defer func() {
		row := map[string]any{"time": started.UTC().Format("2006-01-02T15:04:05Z"), "epoch_ms": started.UnixMilli(),
			"method": r.Method, "path": r.URL.Path, "length": length, "status": status,
			"response_length": responseLength, "duration_ms": float64(time.Since(startedMono).Microseconds()) / 1000}
		if hasBeginning {
			row["beginning"] = around
		}
		f.record(row)
	}()
	path := r.URL.Path
	if (path == "/v1/models" || path == "/models") && r.Method == http.MethodGet {
		if !authorized(r, f.key) {
			status = http.StatusUnauthorized
			responseLength = writeJSON(w, status, map[string]any{"error": map[string]any{"message": "unauthorized", "type": "authentication_error"}})
			return
		}
		status = http.StatusOK
		responseLength = writeJSON(w, status, map[string]any{"object": "list", "data": []any{map[string]any{
			"id": f.model, "object": "model", "created": 0, "owned_by": "openabstractions",
			"context_length": 8192, "top_provider": map[string]any{"max_completion_tokens": 1024}}}})
		return
	}
	if (path == "/v1/chat/completions" || path == "/chat/completions") && r.Method == http.MethodPost {
		if !authorized(r, f.key) {
			status = http.StatusUnauthorized
			responseLength = writeJSON(w, status, map[string]any{"error": map[string]any{"message": "unauthorized", "type": "authentication_error"}})
			return
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil || request == nil {
			status = http.StatusBadRequest
			responseLength = writeJSON(w, status, map[string]any{"error": map[string]any{"message": "invalid JSON body"}})
			return
		}
		around = beginning(request)
		hasBeginning = true
		model, _ := request["model"].(string)
		if model == "" {
			model = f.model
		}
		if stream, ok := request["stream"].(bool); ok && !stream {
			status = http.StatusOK
			responseLength = writeJSON(w, status, map[string]any{"id": "chatcmpl-stand-in", "object": "chat.completion",
				"created": started.Unix(), "model": model, "choices": []any{map[string]any{"index": 0,
					"message": map[string]any{"role": "assistant", "content": f.reply}, "finish_reason": "stop"}},
				"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": len(strings.Fields(f.reply)), "total_tokens": 1 + len(strings.Fields(f.reply))}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		words := strings.Fields(f.reply)
		sent := 0
		for i, word := range words {
			piece := word
			if i+1 < len(words) {
				piece += " "
			}
			chunk := map[string]any{"id": "chatcmpl-stand-in", "object": "chat.completion.chunk", "created": started.Unix(),
				"model": model, "choices": []any{map[string]any{"index": 0,
					"delta": map[string]any{"content": piece}, "finish_reason": nil}}}
			line := append(append([]byte("data: "), jsonBytes(chunk)...), []byte("\n\n")...)
			n, _ := w.Write(line)
			sent += n
			if flusher != nil {
				flusher.Flush()
			}
		}
		final := map[string]any{"id": "chatcmpl-stand-in", "object": "chat.completion.chunk", "created": started.Unix(),
			"model": model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": len(words), "total_tokens": 1 + len(words)}}
		line := append(append(append([]byte("data: "), jsonBytes(final)...), []byte("\n\n")...), []byte("data: [DONE]\n\n")...)
		n, _ := w.Write(line)
		sent += n
		if flusher != nil {
			flusher.Flush()
		}
		status = http.StatusOK
		responseLength = sent
		return
	}
	status = http.StatusNotFound
	responseLength = writeJSON(w, status, map[string]any{"error": map[string]any{"message": "not found"}})
}

func main() {
	keyFile := flag.String("key-file", "", "file holding the test key")
	logFile := flag.String("log", "", "JSON-lines request log file")
	addr := flag.String("addr", "127.0.0.1:18793", "loopback listen address")
	port := flag.Int("port", 0, "loopback port (overrides addr port when nonzero)")
	model := flag.String("model", defaultModel, "listed model id")
	reply := flag.String("reply", defaultReply, "fixed streamed reply")
	flag.Parse()
	if *keyFile == "" || *logFile == "" {
		fmt.Fprintln(os.Stderr, "oa-stand-in-hosted-server: -key-file and -log are required")
		os.Exit(2)
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil || len(strings.TrimSpace(string(key))) == 0 {
		fmt.Fprintln(os.Stderr, "oa-stand-in-hosted-server: cannot read test key:", err)
		os.Exit(1)
	}
	log, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oa-stand-in-hosted-server: cannot open log:", err)
		os.Exit(1)
	}
	defer log.Close()
	f := &fixture{key: strings.TrimSpace(string(key)), model: *model, reply: *reply, file: log}
	address := *addr
	if *port != 0 {
		address = fmt.Sprintf("127.0.0.1:%d", *port)
	}
	server := &http.Server{Addr: address, Handler: http.HandlerFunc(f.handler)}
	w := bufio.NewWriter(os.Stdout)
	fmt.Fprintln(w, "listening http://"+address+"/v1")
	_ = w.Flush()
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "oa-stand-in-hosted-server:", err)
		os.Exit(1)
	}
}
