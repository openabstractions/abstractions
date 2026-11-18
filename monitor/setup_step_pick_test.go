package main

import (
	"bytes"
	"log"
	"strings"
	"testing"

	model "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
)

// Review 25: the step reads Fit through the one pick rule. A paired
// runtime serving the entry ranked first is no pick and no need; the pick
// is the first entry this PC fits.
func TestSetupStepPickSkipsAPairedEntryRankedFirst(t *testing.T) {
	fit, err := stepFitOf(model.FitResult{Outcome: model.FitOutcomeFitted, PoolBytes: 30e9, Entries: []model.FitEntry{
		{Title: "Paired", Family: "big", Fit: model.FitNo, Availability: model.AvailabilityServed, Machine: "studio", NeedBytes: 1},
		{Title: "Qwen3.6 35B", Family: "qwen3.6-35b-a3b", Fit: model.FitFits, Availability: model.AvailabilityDownload, NeedBytes: 25e9, Digest: "sha256:aa"},
	}, Pick: fitIndex(1), Smallest: fitIndex(1)})
	if err != nil || fit.Pick == nil || fit.Pick.Family != "qwen3.6-35b-a3b" || fit.Pick.Machine != "" || fit.SmallestTitle != "Qwen3.6 35B" || fit.SmallestNeed != 25e9 {
		t.Fatalf("fit = %+v, %v", fit, err)
	}
}

func fitIndex(i int64) *int64 { return &i }

// A catalogue older than FitResult.pick fails open: local entries with no
// smallest read as nothing fitting, and the step writes one log line.
func TestSetupStepOlderCatalogueWithoutPickLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	prior := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prior)
	fit, err := stepFitOf(model.FitResult{Outcome: model.FitOutcomeFitted, PoolBytes: 30e9, Entries: []model.FitEntry{
		{Title: "Qwen3.6 35B", Family: "qwen3.6-35b-a3b", Fit: model.FitFits, Availability: model.AvailabilityDownload, NeedBytes: 25e9},
	}})
	if err != nil || fit.Pick != nil || fit.SmallestTitle != "" {
		t.Fatalf("fit = %+v, %v", fit, err)
	}
	if n := strings.Count(buf.String(), "marked no smallest local entry"); n != 1 {
		t.Fatalf("log lines = %d: %q", n, buf.String())
	}
}
