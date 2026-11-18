package main

import (
	"errors"
	"strings"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Plain sentences for a step that stopped because OpenAbstractions itself
// could not be reached. The resolution chain behind them, with contract and
// capability names, belongs in Technical details.
const (
	sentenceRuntimeTwice       = "OpenAbstractions is installed twice on this PC. Remove one copy in Windows Settings, then retry."
	sentenceRuntimeUnavailable = "OpenAbstractions isn't running right now. Try again in a moment."
	sentenceDownloads          = "Downloads are unavailable. Check the internet connection."
	sentenceNotPublished       = "This download isn't published yet. Try again later."
)

// The cause words a failed step and a failed Panel call carry for these
// failures. The page words each one as the sentence above.
const (
	causeRuntimeTwice         = "runtime_twice"
	causeRuntimeUnavailable   = "runtime_unavailable"
	causeDownloadsUnavailable = "downloads_unavailable"
	causeNotPublished         = "not_published"
)

// serviceFailureCause is the cause word of a failure that needed an
// OpenAbstractions service, read from the error chain's types; "" for any
// other failure.
func serviceFailureCause(err error) string {
	var resolved *resolution.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, bootstrap.ErrAmbiguousInstallation):
		return causeRuntimeTwice
	case errors.As(err, &resolved) && resolved.Status == resolution.RuntimeUnavailable:
		return causeRuntimeUnavailable
	case errors.Is(err, setup.ErrDownloadsUnavailable):
		return causeDownloadsUnavailable
	case errors.Is(err, setup.ErrNotPublished):
		return causeNotPublished
	}
	return ""
}

// serviceFailureSentence says in one plain sentence why a step that needed an
// OpenAbstractions service stopped. It answers "" for any other failure.
func serviceFailureSentence(err error) string {
	switch serviceFailureCause(err) {
	case causeRuntimeTwice:
		return sentenceRuntimeTwice
	case causeRuntimeUnavailable:
		return sentenceRuntimeUnavailable
	case causeDownloadsUnavailable:
		return sentenceDownloads
	case causeNotPublished:
		return sentenceNotPublished
	}
	return ""
}

// stepFailureReason is the row text for a failed Catalog step: the plain
// service sentence when OpenAbstractions could not be reached, otherwise the
// failure's first line.
func stepFailureReason(failure error) string {
	if sentence := serviceFailureSentence(failure); sentence != "" {
		return sentence
	}
	return removalReason(failure)
}

// removalReason is failure's first line without its closing period, at
// most 200 bytes.
func removalReason(failure error) string {
	reason := strings.TrimSuffix(strings.TrimSpace(strings.SplitN(failure.Error(), "\n", 2)[0]), ".")
	if len(reason) > 200 {
		reason = strings.ToValidUTF8(reason[:200], "")
	}
	return reason
}
