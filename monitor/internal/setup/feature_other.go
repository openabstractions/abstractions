//go:build !windows

package setup

import (
	"errors"
	"fmt"
)

func querySelectionProviderFeature() (FeatureStatus, string, error) {
	return FeatureStatus{Reason: fmt.Sprintf("The OpenAbstractions %s Image feature requires Windows x64", portableProviderTitle)}, "", nil
}

func queryEngineFeature(engine AppID) (FeatureStatus, string, error) {
	if !featureEngine(engine) {
		return FeatureStatus{}, "", errors.New("unknown installed engine feature")
	}
	return FeatureStatus{Reason: "The selected local image engine requires Windows x64"}, "", nil
}
