# The stable-diffusion.cpp patches

`SOURCE.json` names stable-diffusion.cpp master-843-462d675: repository,
tag, commit, tree, the ggml submodule by commit and tree, the three
submodules the build leaves out, and the MIT license. The patches apply in
order with `git apply` (or `git am`) to that commit. The result is the tree
`SOURCE.json` names as `patched_tree`, and `build_native.py materialize`
refuses any other.

Each patch is in `git format-patch` form with a message in
stable-diffusion.cpp's style. Nothing has been offered upstream. Offering a
patch needs the owner's yes.

| Patch | What it does | What an upstream pull request needs | Offer |
|---|---|---|---|
| `0001-httplib-adopted-socket` | `Server::listen_on_socket(sock, admit)` serves on a listening socket the caller holds and keeps the connections `admit` accepts; a Windows accept that fails because the peer left no longer stops the server. | Goes to cpp-httplib first, then into the vendored `thirdparty/httplib.h` with the next sync. The comments lose the `OA:` prefix. | Yes, to cpp-httplib. |
| `0002-memory-region-file` | `sd_set_memory_file(name, data, size)` lets a read-only memory region stand in for a model file: the GGUF and safetensors readers and the loader read it in place. | Neutral names (`sd_oa_*` becomes `sd_memory_file_*`), a test that loads a small model from memory, and the entry point in the public header's docs. | Yes, renamed. |
| `0003-hires-upscaler-file` | `--hires-upscaler-file <name>=<path>` names the one upscaler file; no upscaler folder is listed. | A use case beyond a launcher that hands over single files, and an entry in the server's README. | Only if asked. |
| `0004-inherited-endpoint` | `--listen-ip oa-endpoint:<N>` serves on a listening socket the launcher hands down and admits only the launcher's process. | It names OpenAbstractions and includes OpenAbstractions' receiver headers. It stays ours; the neutral half is 0001. | No. |

0003 and 0004 both change `examples/server/main.cpp`; 0004 builds on 0003.
Only the full series is built and tested.
