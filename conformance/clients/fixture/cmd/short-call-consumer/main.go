// Command short-call-consumer makes every case of
// abstraction-inference/testdata/short-calls.json through the generated Go
// short calls (Answer, Picture, Speak, Transcribe, AwaitPermission) and embed@1 client at the stand-in's endpoint, over
// listen.FrameClient, and prints one CASE line per case (the cases file's
// "about" says how).
//
//	short-call-consumer <cases.json> <endpoint>
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	askrecipes "github.com/openabstractions/abstraction-asks/go/abstraction/asks/recipes"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/recipes"
	"github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

type testCase struct {
	Name          string   `json:"name"`
	Call          string   `json:"call"`
	Model         string   `json:"model"`
	Text          string   `json:"text"`
	TextBytes     int      `json:"text_bytes"`
	Inputs        []string `json:"inputs"`
	CancelAfterMs int64    `json:"cancel_after_ms"`
}

func (c testCase) text() string {
	if c.TextBytes > 0 {
		return strings.Repeat("a", c.TextBytes)
	}
	return c.Text
}

func run(endpoint string, c testCase) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if c.CancelAfterMs > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithCancel(ctx)
		time.AfterFunc(time.Duration(c.CancelAfterMs)*time.Millisecond, stop)
	}
	transport := listen.FrameClient{Endpoint: endpoint, Timeout: 20 * time.Second, Sessions: true}
	observed := map[string]any{}
	var err error
	switch c.Call {
	case "Answer":
		var out recipes.AnswerOutput
		out, err = recipes.Answer(ctx, transport, recipes.AnswerInput{Request: inference.RequestV4{
			Identity: acceptance.RequestIdentity{Key: "case-" + strings.ReplaceAll(c.Model, "/", "-"), HistoryEpoch: "stand-in"},
			Target:   inference.ChatTarget{Model: c.Model},
			Content: inference.ChatContentV4{Guarantees: []inference.ChatGuarantee{},
				Messages: []inference.ChatMessage{{Role: inference.RoleUser, Parts: []inference.ChatInputPart{{Kind: inference.PartKindText, Text: c.text()}}}}},
		}})
		if err == nil {
			var text strings.Builder
			for _, p := range out.Parts {
				text.WriteString(p.Text)
			}
			observed["answer"], observed["parts"] = text.String(), len(out.Parts)
			if out.Result != nil {
				observed["outcome"] = out.Result.Outcome.String()
			}
		}
	case "Picture":
		var out recipes.PictureOutput
		out, err = recipes.Picture(ctx, transport, recipes.PictureInput{Request: inference.ImageRequestV2{
			Target:  inference.Target{Model: c.Model},
			Content: inference.ImageRequestContent{Mode: inference.ImageModeGenerate, Prompt: c.text(), Size: "auto", Count: 1, Guarantees: []inference.RequestGuarantee{}},
		}})
		if err == nil {
			observed["images"] = len(out.Images)
			if out.Reply != nil {
				observed["outcome"] = out.Reply.Outcome.String()
			}
		}
	case "Speak":
		var out recipes.SpeakOutput
		out, err = recipes.Speak(ctx, transport, recipes.SpeakInput{Request: inference.SpeechRequest{
			Model: c.Model, Voice: "stand-in", Text: c.text(), Format: inference.SpeechFormatWav, Guarantees: []inference.RequestGuarantee{},
		}})
		if err == nil {
			var audio []byte
			for _, chunk := range out.Chunks {
				audio = append(audio, chunk.Data...)
			}
			observed["audio"], observed["chunks"] = string(audio), len(out.Chunks)
			if out.Reply != nil {
				observed["outcome"] = out.Reply.Outcome.String()
			}
		}
	case "Transcribe":
		var out recipes.TranscribeOutput
		out, err = recipes.Transcribe(ctx, transport, recipes.TranscribeInput{Request: inference.TranscriptionRequest{
			Model: c.Model, AudioDigest: "sha256:" + strings.Repeat("0", 64), MediaType: "audio/wav",
			Timestamps: inference.TimestampModeSegment, Guarantees: []inference.RequestGuarantee{},
		}})
		if err == nil {
			var text strings.Builder
			for _, s := range out.Segments {
				text.WriteString(s.Text)
			}
			observed["transcript"], observed["segments"] = text.String(), len(out.Segments)
			if out.Reply != nil {
				observed["outcome"] = out.Reply.Outcome.String()
			}
		}
	case "Embed":
		var out inference.Embeddings
		out, err = inference.NewEmbedderClient(transport).WithContext(ctx).Embed(inference.EmbedRequest{Model: c.Model, Inputs: c.Inputs, Guarantees: []inference.RequestGuarantee{}})
		if err == nil {
			observed["vectors"], observed["dimensions"], observed["outcome"] = len(out.Vectors), out.Dimensions, out.Outcome.String()
		}
	case "AwaitPermission":
		// The model names the question; "-" names none.
		question := c.Model
		if question == "-" {
			question = ""
		}
		var out askrecipes.AwaitPermissionOutput
		out, err = askrecipes.AwaitPermission(ctx, transport, askrecipes.AwaitPermissionInput{Question: question})
		if err == nil {
			observed["state"] = out.State.String()
		}
	default:
		err = fmt.Errorf("the case names call %q", c.Call)
	}
	if err != nil {
		observed["failed"] = true
		observed["cause"] = err.Error()
		var step *recipes.StepError
		var askStep *askrecipes.StepError
		if errors.As(err, &step) && step.Cause != "" {
			observed["cause"] = step.Cause
		} else if errors.As(err, &askStep) && askStep.Cause != "" {
			observed["cause"] = askStep.Cause
		}
		if errors.Is(err, context.Canceled) {
			observed["cancelled"] = true
		}
		if errors.Is(err, listen.ErrFrameTooLarge) {
			observed["too_large"] = true
		}
	}
	return observed
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: short-call-consumer <cases.json> <endpoint>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var file struct {
		Cases []testCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, c := range file.Cases {
		line, err := json.Marshal(run(os.Args[2], c))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("CASE\t%s\t%s\n", c.Name, line)
	}
}
