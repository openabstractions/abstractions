// Command oa-chat-check is the Sandbox install check's chat client
// (release/sandbox_chat_turn.py). It is an application with an applications@3
// manifest embedded as its OA_APPLICATION_MANIFEST resource; the manifest
// requests abstraction.inference/complete on host:modelhost.
//
//	oa-chat-check stamp <manifest> <out>  writes a copy of this program with
//	                                      the manifest embedded
//	oa-chat-check register                registers this program with the
//	                                      installed runtime; registration
//	                                      grants nothing, Connect does
//	oa-chat-check [model] [prompt]        one chat turn through the OpenAI-
//	                                      compatible address, as
//	                                      examples/first-chat does
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/internal/peresource"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "stamp":
		err = stamp(os.Args[2], os.Args[3])
	case len(os.Args) == 2 && os.Args[1] == "register":
		// The caller bounds the call: the install check stops this
		// program when its step budget ends.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		err = register(ctx)
		stop()
	default:
		err = turn(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func stamp(manifest, out string) error {
	data, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	image, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	stamped, err := peresource.WithNamedResource(image, "OA_APPLICATION_MANIFEST", data)
	if err != nil {
		return err
	}
	return os.WriteFile(out, stamped, 0o755)
}

// register asks the runtime to add this program. A program already
// registered answers conflict, which leaves its record as it is.
func register(ctx context.Context) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	binding, err := facade.Discover().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Register(applications.RegisterRequest{Program: program})
	if err != nil {
		return err
	}
	fmt.Printf("%s %s\n", change.Outcome.String(), change.Reason)
	if change.Outcome != applications.OutcomeApplied && change.Outcome != applications.OutcomeConflict {
		return errors.New("registration " + change.Outcome.String() + ": " + change.Reason)
	}
	return nil
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func turn(args []string) error {
	base := strings.TrimSuffix(env("OPENAI_BASE_URL", "http://127.0.0.1:8793/v1"), "/")
	key := env("OPENAI_API_KEY", "oa")
	call := func(path string, body, out any) error {
		method, payload := "GET", []byte(nil)
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				return err
			}
			method, payload = "POST", encoded
		}
		request, err := http.NewRequest(method, base+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("Content-Type", "application/json")
		reply, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		if err != nil {
			return err
		}
		if reply.StatusCode != http.StatusOK {
			return fmt.Errorf("%s %d: %s", path, reply.StatusCode, data)
		}
		return json.Unmarshal(data, out)
	}
	var models struct{ Data []struct{ ID string } }
	if err := call("/models", nil, &models); err != nil {
		return err
	}
	model, prompt := "", "Say hello in five words."
	if len(args) > 0 {
		model = args[0]
	} else if len(models.Data) > 0 {
		model = models.Data[0].ID
	}
	if model == "" {
		return errors.New("No model is served yet. Add one on the Panel's Models page.")
	}
	if len(args) > 1 {
		prompt = args[1]
	}
	var reply struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if err := call("/chat/completions", map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": prompt}}}, &reply); err != nil {
		return err
	}
	if len(reply.Choices) == 0 {
		return errors.New("the reply carries no choice")
	}
	fmt.Println(reply.Choices[0].Message.Content)
	return nil
}
