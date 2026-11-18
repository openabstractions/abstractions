package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"os"
)

// ownRuntimeImageWatch watches this process's image. os.Executable keeps the
// path the loader started it from; QueryFullProcessImageName names the image
// file where it is now, which is the name a client reads for this server.
func ownRuntimeImageWatch() (runtimeImageWatch, bool) {
	launched, err := os.Executable()
	if err != nil || launched == "" {
		return runtimeImageWatch{}, false
	}
	return runtimeImageWatch{launched: launched, current: oasetup.CurrentImageName}, true
}

func readRuntimeSigner() (string, bool) {
	held, _, err := oasetup.HoldRunningImageSigner(context.Background(), oasetup.CurrentImageName, false)
	if err != nil {
		return "", false
	}
	if err := held.Close(); err != nil || held.Code.Subject == "" {
		return "", false
	}
	return held.Code.Subject, true
}
