# OpenAbstractions for llama.cpp: contract

These rules add to the provider kit contract
(`abstraction-provider-kit/CONTRACT.md`). Everything else follows the kit.

- **LC1 Provider.** The program is `llamacpp-provider`. It declares the
  provider `modelhost` with chat, preload and embed, and serves the package
  root it sits in. A root whose `oa-engine.json` differs from the manifest
  built into the provider is refused, and the refusal names the file.
- **LC2 Engine folder.** The engine release stages in the account's
  `llama.cpp-<release>` folder, the folder Setup and earlier versions used
  for the same release.
- **LC3 Weights.** The engine takes its model as `oa-loan:<N>`, an inherited
  handle carrying one encoded storage loan, or as `oa-view:<id>`, a region
  the caller holds. The `weights` part is lent as `device:vk_nt`, then
  `mapping`, then `promise`, then `path`, in that order of preference. A
  model is one GGUF file; a split model is refused.
- **LC4 Device parts.** A tensor that lies wholly inside a lent device part,
  at an offset the device's buffer alignment admits, is used where it lies
  and never uploaded. Every other tensor loads from the mapping.
- **LC5 Promised parts.** While a promised part fills, the engine prepares
  its graphs and submits nothing. The first computation waits for the part's
  ready byte. End of file without that byte ends the engine with exit code 1.
- **LC6 Projector.** A vision projector is read from its file path.
- **LC7 Sharing between chats.** The profile option `prefill_share` passes
  `--prefill-share N`: while another chat is busy, a prompt reads at most N
  tokens per step.
- **LC8 Version.** `llama-server --version` names the llama.cpp release and
  the package version, such as `build 13171, commit b13171-oa.3`.
