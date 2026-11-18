//go:build windows

package main

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"time"
)

func runOwnedPanel() error {
	return runOwnedPanelWith(os.Stdin, os.Stdout, resolvePanelOwnedPresence, runResourceWindow)
}

func runOwnedPanelWith(in io.ReadCloser, out io.Writer, resolve func(context.Context) (panelOwnedPresenceCalls, error), open func(*panelRun, bool) error) error {
	// Use the original announcement budget again for a new verified binding.
	// The dedicated Hold still takes the unmodified frame owner context.
	announcementContext := func(owner context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(owner, 5*time.Second)
	}
	ctx, cancel := announcementContext(context.Background())
	calls, err := resolve(ctx)
	if err != nil {
		cancel()
		return err
	}
	presence, err := announcePanelOwned(ctx, calls)
	cancel()
	if err != nil {
		return err
	}
	defer presence.withdraw()
	manifest, err := panelOwnedResources.ReadFile("panel-application.json")
	if err != nil {
		return err
	}
	sdk, err := fs.Sub(panelOwnedResources, "static/native-sdk")
	if err != nil {
		return err
	}
	run, err := newPanelRun(context.Background(), "credentials")
	if err != nil {
		return err
	}
	frames := newPanelOwnedFrames(in, out, nil)
	defer frames.close()
	model, err := panelCreateNativeModel(presence.instance, manifest)
	if err != nil {
		return err
	}
	if err := frames.attachModel(model); err != nil {
		_ = model.Close()
		return err
	}
	run.owned = &panelOwnedWindow{frames: frames, instance: presence.instance, manifest: string(manifest),
		sdk: http.StripPrefix("/native-host/sdk/", http.FileServerFS(sdk))}
	go frames.read()
	presenceDone := make(chan struct{})
	go func() {
		defer close(presenceDone)
		// Join the dedicated Hold before withdrawing the original instance.
		defer presence.withdraw()
		presence.heartbeat(frames.ctx, func(owner context.Context) bool {
			call, cancel := announcementContext(owner)
			defer cancel()
			return presence.readmit(call, resolve)
		}, frames.retire)
	}()
	err = open(run, true)
	_ = frames.close()
	<-frames.done
	<-presenceDone
	return err
}
