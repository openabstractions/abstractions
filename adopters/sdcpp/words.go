// Package sdcpp is OpenAbstractions for stable-diffusion.cpp: sd-oa-engine
// serves its picture sets and sd-server its video sets through the model
// server.
package sdcpp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/sdcpp"
	"github.com/openabstractions/abstraction-provider-modelhost/go/host"
	"github.com/openabstractions/abstraction-provider-modelhost/go/modelserver"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	sdvideo "github.com/openabstractions/abstraction-provider-modelhost/go/sdcpp"
	router "github.com/openabstractions/abstraction-router/go"
)

// Picture is the picture engine: serve --media-package serves the package
// root's engine. A state folder an earlier version installed it in is used
// as it is; otherwise the first start installs it from the ZIP beside it.
func Picture() *modelserver.Picture {
	return &modelserver.Picture{Package: picturePackage, EntryRole: reviewed.SetEntryRole,
		Archive: func(pkg *host.IPCPackage) string { return filepath.Join(root(), pkg.Pin.Archive) },
		Placed:  placedPictureSet}
}

// Video is sd-server's video sets: serve --video-model serves a reviewed
// set, and the sets a person downloads from this package's offers are served
// from the files the stores hold.
func Video() *modelserver.Video {
	return &modelserver.Video{Check: checkVideoArgs, Engine: videoEngine, Hosted: hostedVideo}
}

// root is the package root, the folder of this program.
func root() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(self)
}

func picturePackage() (*host.IPCPackage, error) {
	m, err := modelserver.OwnManifest()
	if err != nil {
		return nil, err
	}
	return host.MediaPackage(m, runtime.GOOS, runtime.GOARCH)
}

// pictureSets are the reviewed picture sets.
var pictureSets = func() []reviewed.ModelSet { return ModelSetsFor(router.ProfileImage) }

// placedPictureSet is the picture set model, or with "" the first picture
// set, that an earlier install placed in state, with each part's file by
// part role. The places record says where each file lies; the record of the
// placing proves them by metadata, so a file proved once is not read again.
func placedPictureSet(ctx context.Context, state, model string) (string, map[string]string, error) {
	var tried []error
	for _, set := range pictureSets() {
		if model != "" && set.Name != model {
			continue
		}
		where, owners, err := reviewed.ReadPlacesOwned(reviewed.VideoModelPlaces(state, set), set)
		if err != nil {
			tried = append(tried, fmt.Errorf("%s: %w", set.Name, err))
			continue
		}
		placed := make([]programfiles.Placed, 0, len(set.Files))
		parts := map[string]string{}
		for _, f := range set.Files {
			placed = append(placed, programfiles.Placed{Path: where[f.Name], Size: f.Size, SHA256: f.SHA256, Owners: owners[f.Name]})
			parts[reviewed.PackagePart(f.Role)] = where[f.Name]
		}
		files := programfiles.NewVerifier(programfiles.Options{})
		if err := files.CheckPlaced(ctx, set.Name, placed, reviewed.VideoModelRecord(state, set)); err != nil {
			tried = append(tried, fmt.Errorf("%s: %w", set.Name, err))
			continue
		}
		return set.Name, parts, nil
	}
	if len(tried) == 0 {
		return "", nil, fmt.Errorf("no picture set is named %q", model)
	}
	return "", nil, errors.Join(tried...)
}

func checkVideoArgs(args []string) error {
	_, err := sdcpp.ParseArgs(args)
	return err
}

// videoEngine is the reviewed sd-server and the video set model names, with
// its records in state; the encoder copy is made in the models folder under
// home.
func videoEngine(model, state, home string) (host.VideoEngine, bool) {
	set, ok := ModelSetFor(router.ProfileVideo, model)
	if !ok {
		return host.VideoEngine{}, false
	}
	pin, _ := videoPin(runtime.GOOS, runtime.GOARCH)
	var prepare func(context.Context, string) error
	if slices.ContainsFunc(set.Files, func(f reviewed.VideoModelFile) bool { return f.SHA256 == LTXGemmaQ8.SHA256 }) {
		prepare = encoderPrepare(state, home, set)
	}
	return host.VideoEngine{Pin: pin, Prepare: prepare, Reason: reviewed.PackageReason(reviewed.VideoPackage), Record: reviewed.VideoEngineRecord(state, pin),
		Words: sdvideo.Video(), Set: sdvideo.Set(set), Places: reviewed.VideoModelPlaces(state, set), ModelRecord: reviewed.VideoModelRecord(state, set),
		OA: reviewed.OAVideoBuild(state, runtime.GOOS, runtime.GOARCH)}, true
}

// hostedVideo is the engine of the video set model served from the files a
// recipe names, by path under their SHA-256. The LTX-2.5 text encoder copy
// is made from the downloaded BF16 file under the launch's lease.
func hostedVideo(model string, files map[string]string, state, home string) (host.VideoEngine, bool) {
	set, ok := ModelSetFor(router.ProfileVideo, model)
	if !ok {
		return host.VideoEngine{}, false
	}
	engine, ok := videoEngine(model, state, home)
	if !ok {
		return host.VideoEngine{}, false
	}
	where := map[string]string{}
	for _, f := range set.Files {
		if path := files[f.SHA256]; path != "" {
			where[f.Name] = path
		}
	}
	record := reviewed.VideoModelRecord(state, set)
	engine.Places, engine.Where = "", where
	engine.ModelRecord = filepath.Join(filepath.Dir(record), "hosted-"+filepath.Base(record))
	if engine.Prepare != nil {
		engine.Prepare = hostedEncoderPrepare(state, home, set.Name, files, where)
	}
	return engine, true
}

// videoPin is the reviewed stable-diffusion.cpp release the video sets of
// an earlier version's model host line run on, read from the bundled
// stable-diffusion.cpp-vulkan package's manifest. Only the Windows x64
// Vulkan build has a review.
func videoPin(goos, goarch string) (host.EnginePin, bool) {
	pin, ok, err := reviewed.KitPin(reviewed.BundledPackage()[reviewed.VideoPackage], engine.KitSdcpp, reviewed.VideoContract, goos, goarch)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sdcpp-provider: the bundled video engine package: %v\n", err)
		return host.EnginePin{}, false
	}
	return pin, ok
}
