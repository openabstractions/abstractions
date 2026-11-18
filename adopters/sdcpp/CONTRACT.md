# OpenAbstractions for stable-diffusion.cpp: contract

These rules add to the provider kit contract
(`abstraction-provider-kit/CONTRACT.md`). Everything else follows the kit.

- **SD1 Provider.** The program is `sdcpp-provider`. It declares the
  provider `modelhost-media` with image@1 and content-reader@1, and
  `modelhost-video` with video@1. It serves the package root it sits in. A
  root whose `oa-engine.json` differs from the manifest built into the
  provider is refused.
- **SD2 Picture engine.** `sd-oa-engine` serves image@1, video@1 and
  content-reader@1 over OA IPC on an inherited endpoint and opens no port.
  The model set loads once at start from the parts `diffusion_model`,
  `text_encoder` and `vae`, and the optional `audio_vae` and `upscaler`.
  A set that fails to load ends the engine with exit code 3.
- **SD3 Preset.** The launch's options set the preset. No request field
  overrides it.
- **SD4 Results.** Results stay in memory, held by `sha256:<hex>`, and
  content-reader@1 reads exactly those digests.
- **SD5 Video.** `sd-server --listen-ip oa-endpoint:<N>` serves the
  reviewed video sets on the listener its launcher handed over, and admits
  only the launcher's process. `--hires-upscaler-file <name>=<path>` names
  the one upscaler file; no upscaler folder is listed.
