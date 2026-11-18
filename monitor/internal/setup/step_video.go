package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// UseVideo is an app's request for video with sound: the reviewed video
// model set the model host serves (architect ruling 2026-11-11, Setup use
// video).
const UseVideo = "video"

// stageVideo is the stage a stopped video setup stopped at.
const stageVideo = "video"

// errStepVideo marks a failure of the video part, so its notice names video.
var errStepVideo = errors.New("the video part did not finish")

// StepVideo is the video part an app's request for use video sets up.
type StepVideo struct {
	// Offer is the installed engine package's video offer; the question's
	// facts come from it.
	Offer registration.ModelOffer
	// Served reports whether the router serves the offer's video on this
	// computer now. Nil reads as not served.
	Served func(ctx context.Context) (bool, error)
	// AccountSelected and SelectAccount use the account video chooser.
	AccountSelected func(ctx context.Context) (bool, error)
	SelectAccount   func(ctx context.Context) error
	// Get downloads every offer file through the runtime's download jobs
	// (openabstractions models host --video-model SET --get); the package
	// serves the model.
	Get func(ctx context.Context) error
}

// VideoSetupFact is what the question states about offer: the download
// (every offer file), the free space it needs (the download and the
// headroom the picture plans keep), the memory the offer needs, its licence, its Hugging
// Face sources and its measured runs. The run with the fewest pixels times
// frames is the quick preset; the one with the most is the quality preset,
// which refines in a second stage.
func VideoSetupFact(offer registration.ModelOffer) asks.SetupVideoFact {
	title, _ := product.VideoOfferWords(offer)
	license, licenseURL := product.OfferLicence(offer)
	f := asks.SetupVideoFact{Model: offer.Model, Title: title, License: license, LicenseURL: licenseURL, MemoryBytes: product.OfferNeed(offer),
		Sources: []asks.SetupVideoSource{}, Presets: []asks.SetupVideoPreset{}}
	f.DownloadBytes = product.OfferSize(offer)
	f.PeakBytes = f.DownloadBytes + bf16DiskHeadroom
	for _, file := range offer.Files {
		for _, from := range file.Sources {
			repository, revision := huggingFaceRevision(from.Locator)
			if repository == "" {
				continue
			}
			source := asks.SetupVideoSource{Repository: repository, Revision: revision}
			if !slices.Contains(f.Sources, source) {
				f.Sources = append(f.Sources, source)
			}
			break
		}
	}
	type run struct {
		width, height int
		frames        int64
		seconds       int64
	}
	var quick, quality *run
	for _, measured := range offer.Timings {
		width, height, ok := timingSize(measured.Size)
		if !ok {
			slog.Info("the {model} run size {size} is not WIDTHxHEIGHT", "component", "setup video", "model", offer.Model, "size", measured.Size)
			continue
		}
		r := &run{width: width, height: height, frames: int64(measured.Frames), seconds: measured.Seconds}
		work := int64(width) * int64(height) * r.frames
		if quick == nil || work < int64(quick.width)*int64(quick.height)*quick.frames {
			quick = r
		}
		if quality == nil || work > int64(quality.width)*int64(quality.height)*quality.frames {
			quality = r
		}
	}
	if quick != nil {
		f.Presets = append(f.Presets, asks.SetupVideoPreset{Name: "quick", Width: quick.width, Height: quick.height, Stages: 1, Seconds: quick.seconds})
	}
	if quality != nil && quality != quick {
		f.Presets = append(f.Presets, asks.SetupVideoPreset{Name: "quality", Width: quality.width, Height: quality.height, Stages: 2, Seconds: quality.seconds})
	}
	return f
}

// timingSize reads a measured run's size, WIDTHxHEIGHT.
func timingSize(size string) (width, height int, ok bool) {
	w, h, found := strings.Cut(size, "x")
	width, errW := strconv.Atoi(w)
	height, errH := strconv.Atoi(h)
	return width, height, found && errW == nil && errH == nil && width > 0 && height > 0
}

// huggingFaceRevision is the owner/name and the revision of a huggingface.co
// file URL, https://huggingface.co/OWNER/NAME/resolve/REVISION/...; empty
// for any other URL.
func huggingFaceRevision(source string) (repository, revision string) {
	repository = huggingFaceRepository(source)
	if repository == "" {
		return "", ""
	}
	u, _ := url.Parse(source)
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "resolve" || parts[3] == "" {
		return "", ""
	}
	return repository, parts[3]
}

// huggingFaceRepository is the owner/name of a huggingface.co file URL.
func huggingFaceRepository(source string) string {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.Host != "huggingface.co" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// videoQuestion is the question for app's request for video.
func videoQuestion(app string, v StepVideo, served bool) (StepQuestion, error) {
	fact := VideoSetupFact(v.Offer)
	if served {
		fact.DownloadBytes, fact.PeakBytes = 0, 0
	}
	return stepQuestionFromFacts(asks.SetupQuestionFacts{Requester: app, RequestUse: UseVideo, Video: &fact})
}

// runVideo asks when the pinned set needs preparation or the account
// chooser needs selection. An existing route needs no download.
func (s SetupStep) runVideo(ctx context.Context) (stepOutcome, error) {
	r := s.Requester
	v := s.Owners.Video
	if v == nil || v.Get == nil {
		return stepCannotRun, s.notify(ctx, StepNotice{Title: r.App + " cannot get video here yet", Body: r.App + " asked for video with sound, which this PC cannot set up yet.", Tag: "setup"})
	}
	title, makes := product.VideoOfferWords(v.Offer)
	peak := product.OfferNeed(v.Offer)
	served := false
	if v.Served != nil {
		var err error
		if served, err = v.Served(ctx); err != nil {
			slog.Warn("the router's video read: {cause}", "component", "setup video", "cause", err)
			served = false
		}
	}
	if served {
		selected := true
		if s.AccountDefaults {
			var err error
			if selected, err = v.AccountSelected(ctx); err != nil {
				return "", atStage(stageSelect, fmt.Errorf("%w: %w", errStepVideo, err))
			}
		}
		if selected {
			return stepAlreadySetUp, s.notify(ctx, StepNotice{Title: "Already set up", Body: title + " makes " + makes + " on this PC.", Tag: "setup"})
		}
	}
	if !served && s.Owners.Fit != nil {
		// Decision data: the fit decides whether the set downloads, and a
		// pool that cannot be read stops the step with its cause.
		if fit, err := s.Owners.Fit(ctx, UseCode); err != nil {
			return "", atStage(stageFit, fmt.Errorf("reading the memory pool for video: %w", err))
		} else if fit.PoolBytes < peak {
			return stepCannotRun, s.notify(ctx, StepNotice{Title: r.App + " cannot make video here", Body: asks.SetupCannotRunSentence(fit.PoolBytes, title, peak), Tag: "setup"})
		}
	}
	q, err := videoQuestion(r.App, *v, served)
	if err != nil {
		return "", atStage(stageQuestion, err)
	}
	yes, err := s.Owners.Ask(ctx, q)
	if err != nil {
		return "", atStage(stageQuestion, err)
	}
	if !yes {
		return stepAnsweredNotNow, nil
	}
	if !served {
		if err := s.notify(ctx, StepNotice{Title: "Setting up video with sound", Body: title + " is downloading. OpenAbstractions tells you when it is ready.", Tag: "setup"}); err != nil {
			slog.Warn("the progress notice: {cause}", "component", "setup video", "cause", err)
		}
		if err := v.Get(ctx); err != nil {
			return "", atStage(stageVideo, fmt.Errorf("%w: %w", errStepVideo, err))
		}
	}
	if s.AccountDefaults {
		if err := v.SelectAccount(ctx); err != nil {
			return "", atStage(stageSelect, fmt.Errorf("%w: %w", errStepVideo, err))
		}
		return stepSetUp, s.notify(ctx, StepNotice{Title: "Video default is ready", Body: title + " is the default video model on this account.", Tag: "setup"})
	}
	return stepSetUp, s.notify(ctx, StepNotice{Title: "Video with sound is ready", Body: title + " makes video with sound for " + r.App + " on this PC.", Tag: "setup"})
}
