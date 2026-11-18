# OpenAbstractions for stable-diffusion.cpp

This engine package makes pictures and videos for every app on the
computer. Its provider, `sdcpp-provider`, serves pictures through
`sd-oa-engine` and videos through `sd-server`, both built from
stable-diffusion.cpp master-843-462d675 with the patches in
[`upstream/`](upstream/README.md). It shows in Apps as
"OpenAbstractions for stable-diffusion.cpp".

## Parts

- `cmd/sdcpp-provider/main.go` starts the model server. `words.go` names the
  picture engine and the video sets, `sets.go` the reviewed model sets,
  `encoder.go` the LTX-2.5 text encoder copy, and `manifest.go` the
  manifest built into the provider.
- `manifest/` holds `oa-engine.json`, `declaration.json` and `models.json`.
- `engine/` holds the source of `sd-oa-engine`: image@1, video@1 and
  content-reader@1 over OA IPC on an inherited endpoint, with model parts
  taken as loans or paths.
- `upstream/` holds `SOURCE.json` and the patch series:
  `0001-httplib-adopted-socket.patch`, `0002-memory-region-file.patch`,
  `0003-hires-upscaler-file.patch` and `0004-inherited-endpoint.patch`.
- `package/pack.py` builds the package root; `package/package-alone.json`
  says what the package ships.
- [`CONTRACT.md`](CONTRACT.md) lists the rules the package adds to the
  provider kit.

## Limits

- One Windows x64 Vulkan build is reviewed. Linux x64 Vulkan and macOS
  arm64 Metal build from the same recipe.
- The build leaves out the web frontend, libwebp and libwebm: videos are
  MJPEG AVI.
- A video start naming an `image_digest` and an image start in `edit` mode
  are refused.

## Build

`native-inputs.json` pins OA's headers, the CMake options, the outputs and
the bundle. Run the steps in this folder. `SOURCES` holds a bare repository per pinned source, named as
`SOURCE.json` names it (`sd.git`, `ggml.git`).

```
py -3.12 -I build_native.py materialize --sources SOURCES --work WORK --git GIT
py -3.12 -I build_native.py build --work WORK --vcvars VCVARS64 --cmake CMAKE --vulkan-sdk SDK
py -3.12 -I build_native.py bundle --work WORK
py -3.12 -I package/pack.py --bundle WORK/sd-master-462d675-oa.2-win-vulkan-x64.zip PACKAGE
```

`materialize` proves each source tree, applies the series and refuses any
patched tree other than `patched_tree`. `build` runs CMake with Ninja and
`cl.exe`. `bundle` writes a stored ZIP with fixed times and its receipt.
`pack.py` checks the ZIP against the manifest's pins and builds the provider
into the root.

## Test

```
go test ./...
py -3.12 -I test_build_native.py
```

`openabstractions engine check <root>` checks a packed root.
