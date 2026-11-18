// First chat call through OpenAbstractions' OpenAI-compatible address.
//
//	go run . [model] [prompt]
//
// OPENAI_BASE_URL is the address the Panel shows (default
// http://127.0.0.1:8793/v1) and OPENAI_API_KEY any text (default oa). With no
// model named, the first model the address lists answers. Only the standard
// library is used.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

var (
	base = strings.TrimSuffix(env("OPENAI_BASE_URL", "http://127.0.0.1:8793/v1"), "/")
	key  = env("OPENAI_API_KEY", "oa")
)

// call sends body (GET when nil) to path and decodes the JSON reply into out.
func call(path string, body, out any) {
	method, payload := "GET", []byte(nil)
	if body != nil {
		encoded, err := json.Marshal(body)
		check(err)
		method, payload = "POST", encoded
	}
	request, err := http.NewRequest(method, base+path, bytes.NewReader(payload))
	check(err)
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	reply, err := http.DefaultClient.Do(request)
	check(err)
	defer reply.Body.Close()
	data, err := io.ReadAll(reply.Body)
	check(err)
	if reply.StatusCode != http.StatusOK {
		fail("%s %d: %s", path, reply.StatusCode, data)
	}
	check(json.Unmarshal(data, out))
}

func main() {
	var models struct{ Data []struct{ ID string } }
	call("/models", nil, &models)
	model, prompt := "", "Say hello in five words."
	if len(os.Args) > 1 {
		model = os.Args[1]
	} else if len(models.Data) > 0 {
		model = models.Data[0].ID
	}
	if model == "" {
		fail("No model is served yet. Add one on the Panel's Models page.")
	}
	if len(os.Args) > 2 {
		prompt = os.Args[2]
	}
	var reply struct {
		Choices []struct{ Message struct{ Content string } }
	}
	call("/chat/completions", map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": prompt}}}, &reply)
	if len(reply.Choices) == 0 {
		fail("the reply carries no choice")
	}
	fmt.Println(reply.Choices[0].Message.Content)
}

func check(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
