package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
)

// The Panel reads model speeds from the runtime's speeds@1 service when the
// Models page or the -inference-speeds command asks; nothing is kept or
// polled between reads.

const (
	speedsContract = "abstraction.inference/speeds@1"
	// speedPage is speeds@1's largest page.
	speedPage = 64
	// speedPages bounds one read: the runtime keeps at most 512 speeds.
	speedPages = 8
	// speedLinesPerModel is how many setups a model row shows.
	speedLinesPerModel = 3
)

// librarySpeedLine is one setup's speed on a model row. Text is the
// measure in words; Tokens is the same speed in tokens, for the row's
// details. Engine, Machine and Battery name the setup, and the page writes
// them only when the model has more than one setup.
type librarySpeedLine struct {
	Text    string `json:"text"`
	Tokens  string `json:"tokens,omitempty"`
	Engine  string `json:"engine,omitempty"`
	Machine string `json:"device,omitempty"`
	Battery bool   `json:"battery,omitempty"`
}

// readSpeeds reads every speed the runtime measured, newest first. Tests
// replace it.
var readSpeeds = func(ctx context.Context) ([]speeds.Speed, error) {
	binding, err := panelMachine().ResolveService(ctx, speedsContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	transport := binding.Transport()
	if deadline, ok := ctx.Deadline(); ok {
		transport.Timeout = time.Until(deadline)
	}
	return listSpeeds(speeds.NewSpeedsClient(transport))
}

// listSpeeds reads every page of one list.
func listSpeeds(client *speeds.SpeedsClient) ([]speeds.Speed, error) {
	var out []speeds.Speed
	cursor := ""
	for range speedPages {
		page, err := client.List(cursor, speedPage)
		if err != nil {
			return nil, err
		}
		switch page.Outcome {
		case speeds.SpeedListOutcomeListed:
		case speeds.SpeedListOutcomeGap:
			out, cursor = nil, ""
			continue
		default:
			return nil, errors.New("model speeds: " + page.Outcome.String())
		}
		out = append(out, page.Speeds...)
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
	return out, nil
}

// rateOf sums a speed's amounts and milliseconds for unit, preferring the
// runtime's clock.
func rateOf(s speeds.Speed, unit speeds.RateUnit) (amount, ms int64) {
	for _, clock := range []speeds.Clock{speeds.ClockRuntime, speeds.ClockEngine} {
		for _, r := range s.Rates {
			if r.Unit == unit && r.Clock == clock && r.Ms > 0 {
				return r.Amount, r.Ms
			}
		}
	}
	return 0, 0
}

// speedNumber writes a measure: whole units below 100 and two significant
// figures from 100, with en-US grouping.
func speedNumber(v float64) string {
	if v < 100 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	digits := math.Floor(math.Log10(v)) - 1
	scale := math.Pow(10, digits)
	n := int64(math.Round(v/scale) * scale)
	text := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, c := range text {
		if i > 0 && (len(text)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// speedSeconds writes a duration in seconds with one decimal below 10.
func speedSeconds(ms float64) string {
	s := ms / 1000
	if s < 10 {
		return strconv.FormatFloat(math.Round(s*10)/10, 'f', 1, 64) + " s"
	}
	return speedNumber(s) + " s"
}

// realTime writes how many times faster than real time audio went.
func realTime(verb string, audioMS, ms int64) string {
	factor := float64(audioMS) / float64(ms)
	if factor < 1 {
		return verb + " at " + strconv.FormatFloat(math.Round(factor*10)/10, 'f', 1, 64) + "× real time"
	}
	return verb + " " + speedNumber(factor) + "× faster than real time"
}

// wordsPerToken turns a token rate into the words a person reads: about
// three words for every four tokens of English text. Every line that uses it
// says "about".
const wordsPerToken = 0.75

// tokenRate is a speed's tokens a second for unit, and whether it has one.
func tokenRate(s speeds.Speed, unit speeds.RateUnit) (float64, bool) {
	n, ms := rateOf(s, unit)
	if ms <= 0 || n <= 0 {
		return 0, false
	}
	return float64(n) * 1000 / float64(ms), true
}

// speedTokens is a chat or search speed in tokens, for the row's details.
func speedTokens(s speeds.Speed) string {
	var parts []string
	if read, ok := tokenRate(s, speeds.RateUnitInputTokens); ok {
		parts = append(parts, "Reads "+speedNumber(read)+" tokens a second")
	}
	if write, ok := tokenRate(s, speeds.RateUnitOutputTokens); ok && s.Modality == "chat" {
		parts = append(parts, "Writes "+speedNumber(write)+" tokens a second")
	}
	return strings.Join(parts, " · ")
}

// speedText is the Models page's words for one speed, per modality. It is
// empty when the speed has no measure the page shows.
func speedText(s speeds.Speed) string {
	var parts []string
	switch s.Modality {
	case "chat":
		read, readOK := tokenRate(s, speeds.RateUnitInputTokens)
		write, writeOK := tokenRate(s, speeds.RateUnitOutputTokens)
		switch {
		case readOK && writeOK:
			parts = append(parts, "Reads about "+speedNumber(read*wordsPerToken)+" words a second, writes about "+speedNumber(write*wordsPerToken))
		case readOK:
			parts = append(parts, "Reads about "+speedNumber(read*wordsPerToken)+" words a second")
		case writeOK:
			parts = append(parts, "Writes about "+speedNumber(write*wordsPerToken)+" words a second")
		}
	case "embed":
		if read, ok := tokenRate(s, speeds.RateUnitInputTokens); ok {
			parts = append(parts, "Reads about "+speedNumber(read*wordsPerToken)+" words a second")
		}
	case "image":
		if n, ms := rateOf(s, speeds.RateUnitImages); n > 0 && s.Shape != nil && s.Shape.Width > 0 {
			parts = append(parts, fmt.Sprintf("Makes a %d×%d picture in %s", s.Shape.Width, s.Shape.Height, speedSeconds(float64(ms)/float64(n))))
		} else if n > 0 {
			parts = append(parts, "Makes a picture in "+speedSeconds(float64(ms)/float64(n)))
		}
	case "video":
		if n, ms := rateOf(s, speeds.RateUnitVideoMs); n > 0 && s.Shape != nil && s.Shape.Width > 0 {
			parts = append(parts, fmt.Sprintf("Makes 1 s of %d×%d video in %s", s.Shape.Width, s.Shape.Height, speedSeconds(float64(ms)*1000/float64(n))))
		}
	case "speech":
		if n, ms := rateOf(s, speeds.RateUnitAudioMs); n > 0 {
			parts = append(parts, realTime("Speaks", n, ms))
		}
	case "transcription":
		if n, ms := rateOf(s, speeds.RateUnitAudioMs); n > 0 {
			parts = append(parts, realTime("Transcribes", n, ms))
		}
	}
	return strings.Join(parts, " · ")
}

// speedLines are each model name's speed lines, newest setup first, at
// most three per name. The newest setup's line ends with its last load.
func speedLines(list []speeds.Speed) map[string][]librarySpeedLine {
	out := map[string][]librarySpeedLine{}
	for _, s := range list {
		text := speedText(s)
		lines := out[s.Model]
		if len(lines) == 0 && s.LoadMs != nil && *s.LoadMs > 0 {
			if text != "" {
				text += " · "
			}
			text += "Last load took " + speedSeconds(float64(*s.LoadMs))
		}
		if text == "" || len(lines) >= speedLinesPerModel {
			continue
		}
		out[s.Model] = append(lines, librarySpeedLine{Text: text, Tokens: speedTokens(s), Engine: s.ServedBy.Engine, Machine: s.ServedBy.Machine,
			Battery: s.Power != nil && *s.Power == speeds.PowerBattery})
	}
	return out
}

// attachLibrarySpeeds gives each model row the speed lines recorded under
// its key or any of its names.
func attachLibrarySpeeds(models []libraryModel, lines map[string][]librarySpeedLine) {
	for i := range models {
		names := append([]string{models[i].Key, models[i].Name}, models[i].Names...)
		for _, name := range names {
			if found, ok := lines[name]; ok {
				models[i].Speeds = found
				break
			}
		}
	}
}

func speedPerSecond(amount, ms int64) string {
	if amount <= 0 || ms <= 0 {
		return "-"
	}
	return strconv.FormatFloat(float64(amount)*1000/float64(ms), 'f', 1, 64)
}

func speedOptional(v *int64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatInt(*v, 10)
}

// printInferenceSpeeds writes every measured speed with its setup in full,
// for -inference-speeds. n bounds the lines.
func printInferenceSpeeds(ctx context.Context, out io.Writer, n int) error {
	list, err := readSpeeds(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(out, "No requests timed.")
		return nil
	}
	for i, s := range list {
		if i >= n {
			break
		}
		setup := []string{"server " + s.ServedBy.Server}
		if s.ServedBy.Engine != "" {
			setup = append(setup, "engine "+s.ServedBy.Engine+" "+s.ServedBy.EngineVersion)
		}
		if s.ServedBy.Machine != "" {
			setup = append(setup, "device "+s.ServedBy.Machine)
		}
		if len(s.ServedBy.Resources) > 0 {
			setup = append(setup, "on "+strings.Join(s.ServedBy.Resources, ","))
		}
		if s.Shape != nil {
			setup = append(setup, fmt.Sprintf("shape %dx%d steps %d fps %d", s.Shape.Width, s.Shape.Height, s.Shape.Steps, s.Shape.Fps))
		}
		if s.ServedBy.Place != iwire.ServedPlaceLocal {
			setup = append(setup, string(s.ServedBy.Place))
		}
		fmt.Fprintf(out, "%s %s %s (%s): %d requests, load_ms %s, first_output_ms %s over %d\n", s.Updated, s.Modality, s.Model, strings.Join(setup, ", "),
			s.Requests, speedOptional(s.LoadMs), speedOptional(s.FirstOutputMs), s.FirstOutputRequests)
		for _, r := range s.Rates {
			fmt.Fprintf(out, "  %s %d over %d ms (%s clock): %s/s\n", r.Unit, r.Amount, r.Ms, r.Clock, speedPerSecond(r.Amount, r.Ms))
		}
	}
	return nil
}
