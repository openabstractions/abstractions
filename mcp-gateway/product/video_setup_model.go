package product

import (
	"fmt"
	goruntime "runtime"
	"strings"

	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// videoSetupModel is the video set Setup offers: LTX-2.5, where this
// platform has a reviewed video engine. The title drops the set's
// parenthesised note.
func videoSetupModel() (name, title string, ok bool) {
	if _, engine := modelhost.PinnedVideoEngine(goruntime.GOOS, goruntime.GOARCH); !engine {
		return "", "", false
	}
	title, _, _ = strings.Cut(modelhost.LTX25.DisplayTitle(), " (")
	return modelhost.LTX25.Name, title, true
}

// videoSetupNeeds is that set's download, the sum of its files, its peak
// memory and its measured preset times.
func videoSetupNeeds() (download, need int64, presets []gateway.PresetTime) {
	ltx := modelhost.LTX25
	for _, run := range ltx.Timings {
		presets = append(presets, gateway.PresetTime{Size: fmt.Sprintf("%dx%d", run.Width, run.Height), Frames: run.Frames, Seconds: run.Seconds})
	}
	return ltx.Size(), ltx.PeakBytes, presets
}
