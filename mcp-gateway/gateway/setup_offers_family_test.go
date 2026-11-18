package gateway

import (
	"testing"

	torch "github.com/openabstractions/abstraction-provider-pytorch/go/torch"
)

// A picture model's preset time is a measurement declared with the graphics
// family that measured it: a computer of that family sees it, and any other
// sees none.
func TestZImagePresetTimeFollowsTheMeasuredFamily(t *testing.T) {
	timings := torch.ZImageTurboTorch.Timings
	if len(timings) != 1 || timings[0].Family != torch.TargetFamily() {
		t.Fatalf("Z-Image-Turbo timings %+v", timings)
	}
	if got := torchPresetTimes(timings, []string{torch.TargetFamily()}); len(got) != 1 || got[0] != (PresetTime{Size: "1024x1024", Seconds: 131}) {
		t.Fatalf("on the measured family: %+v", got)
	}
	if got := torchPresetTimes(timings, []string{"gfx1100"}); len(got) != 0 {
		t.Fatalf("on another family: %+v", got)
	}
	if got := torchPresetTimes(timings, nil); len(got) != 0 {
		t.Fatalf("on an unreadable card: %+v", got)
	}
}
