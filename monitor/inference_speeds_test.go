package main

import (
	"context"
	"strings"
	"testing"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
)

// The Models page shows a chat model's two setups and a picture model's
// time at its size, from the runtime's speed book read as speeds@1.
func TestModelsLibraryShowsSpeedLines(t *testing.T) {
	catalog, inventory := libraryFixture()
	useLibrary(t, catalog, nil, inventory)
	book := inference.NewSpeedBook()
	load := int64(3200)
	at := time.Now()
	book.Add(inference.SpeedSample{Modality: "chat", Model: "qwen3", Server: "llama", Engine: "llama.cpp-cpu", End: at,
		Rates: []speeds.Rate{{Unit: speeds.RateUnitOutputTokens, Amount: 41, Ms: 1000, Clock: speeds.ClockRuntime}}})
	book.Add(inference.SpeedSample{Modality: "chat", Model: "qwen3", Server: "llama", Engine: "llama.cpp-vulkan", LoadMS: &load, End: at.Add(time.Second),
		Rates: []speeds.Rate{{Unit: speeds.RateUnitOutputTokens, Amount: 72, Ms: 1000, Clock: speeds.ClockRuntime},
			{Unit: speeds.RateUnitInputTokens, Amount: 1900, Ms: 1000, Clock: speeds.ClockRuntime}}})
	book.Add(inference.SpeedSample{Modality: "image", Model: "flux2-klein", Server: "comfyui", Width: 1024, Height: 1024, End: at,
		Rates: []speeds.Rate{{Unit: speeds.RateUnitImages, Amount: 2, Ms: 12400, Clock: speeds.ClockRuntime}}})
	readSpeeds = func(ctx context.Context) ([]speeds.Speed, error) {
		page, err := book.Speeds(ctx, true).List("", speedPage)
		return page.Speeds, err
	}
	view := readLibrary(t)
	found := map[string][]librarySpeedLine{}
	for _, m := range view.Models {
		found[m.Key] = m.Speeds
	}
	chat := found["qwen3"]
	if len(chat) != 2 || chat[0].Text != "Reads about 1,400 words a second, writes about 54 · Last load took 3.2 s" ||
		chat[0].Tokens != "Reads 1,900 tokens a second · Writes 72 tokens a second" || chat[0].Engine != "llama.cpp-vulkan" ||
		chat[1].Text != "Writes about 31 words a second" {
		t.Fatalf("chat lines %+v", chat)
	}
	if picture := found["flux2-klein"]; len(picture) != 1 || picture[0].Text != "Makes a 1024×1024 picture in 6.2 s" {
		t.Fatalf("picture lines %+v", picture)
	}
	if !strings.Contains(libraryScript, "librarySpeedLines(row,m.speeds||[])") {
		t.Fatal("the Models page does not draw the speed lines")
	}
}

// A chat model's speed line says how long a chat without a saved copy
// takes to read again: 100,000 words at 75 tokens a second is about 30
// minutes.
func TestTheUnloadConfirmationSaysHowLongAChatIsReadAgain(t *testing.T) {
	chat := speeds.Speed{Model: "qwen", Modality: "chat",
		Rates: []speeds.Rate{{Unit: speeds.RateUnitInputTokens, Amount: 75, Ms: 1000, Clock: speeds.ClockRuntime}}}
	lines := speedLines([]speeds.Speed{chat})["qwen"]
	if len(lines) != 1 {
		t.Fatalf("lines = %+v", lines)
	}
	want := "A chat without a saved copy is read again from the start: 100,000 words take about 30 minutes."
	if lines[0].Reread != want {
		t.Fatalf("reread = %q, want %q", lines[0].Reread, want)
	}
	if got := speedReread(speeds.Speed{Modality: "chat"}); got != "A chat without a saved copy is read again from the start." {
		t.Fatalf("without a speed: %q", got)
	}
}

// The Models page follows speeds@1 Observe: a new speed answers changed with
// a new version, and the page script reads the rows again on it.
func TestModelsPageFollowsNewSpeeds(t *testing.T) {
	book := inference.NewSpeedBook()
	prior := observeSpeeds
	t.Cleanup(func() { observeSpeeds = prior })
	observeSpeeds = func(ctx context.Context, version string, waitMS int64) (speeds.SpeedObservation, error) {
		return book.Speeds(ctx, true).Observe(version, waitMS)
	}
	h := newTestPanel(t).handler("test-key")
	first := decodePanel[speedsObservation](t, 200, panelRequest(t, h, "/inference/speeds/observe?version=", nil).Body.Bytes())
	if first.Outcome != "changed" || first.Version == "" {
		t.Fatalf("first observation %+v", first)
	}
	go book.Add(inference.SpeedSample{Modality: "chat", Model: "qwen3", Server: "llama", End: time.Now(),
		Rates: []speeds.Rate{{Unit: speeds.RateUnitOutputTokens, Amount: 41, Ms: 1000, Clock: speeds.ClockRuntime}}})
	next := decodePanel[speedsObservation](t, 200, panelRequest(t, h, "/inference/speeds/observe?version="+first.Version, nil).Body.Bytes())
	if next.Outcome != "changed" || next.Version == first.Version {
		t.Fatalf("after a new speed %+v", next)
	}
	if !strings.Contains(libraryScript, "if(!first)await libraryRead()") {
		t.Fatal("the Models page does not read its rows again on a new speed")
	}
}
