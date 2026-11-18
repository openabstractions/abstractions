# The llama.cpp patches

`SOURCE.json` names llama.cpp release b13171: repository, tag, commit,
tree, the source archive by size and SHA-256, and the MIT license. The
patches apply in order with `git apply` (or `git am`) to that commit. The
result is the tree `SOURCE.json` names as `patched_tree`, and
`build_native.py materialize` refuses any other.

Each patch is in `git format-patch` form with a message in llama.cpp's
style. Nothing has been offered upstream. Offering a patch needs the
owner's yes.

| Patch | What it does | What an upstream pull request needs | Offer |
|---|---|---|---|
| `0001-table-read-ahead` | `--lazy-read-rate B` reads a lazily read table whole once reading its rows a batch at a time has cost as long as one whole read. | A measurement on a model upstream tests (gemma4 or qwen4exp), and the option in the server README. | Yes, as it is. |
| `0002-httplib-idle-accept` | The Windows accept loop blocks in `accept()` when no idle interval is set, as on other systems. | Goes to cpp-httplib first, then into llama.cpp's vendor copy with the next sync. | Yes, to cpp-httplib. |
| `0003-prefill-share` | `--prefill-share N` caps a prompt's tokens per step while other slots generate. | A benchmark of reply latency beside a long prompt, a server test, and a README entry. | Yes, after measuring. |
| `0004-memory-region-file` | A read-only memory region the caller holds stands in for a model file. | A public entry point that uses it, such as `llama_model_load_from_buffer`, in the same pull request, and a test that loads a small GGUF from memory. | Yes, together with that entry point. |
| `0005-model-loan` | The `oa-loan:<N>` and `oa-view:<id>` model paths and the loan receiver. It names OpenAbstractions and is 371 added lines. | It stays ours. The neutral half is 0004 with a buffer-loading API; the receiver moves into this folder's own code over that API. | No. |
| `0006-device-memory-import` | Vulkan imports device memory from a Win32 handle, and the loader places lent weights in it. | The import as a general backend proc (`ggml_backend_dev_buffer_from_handle`) with a Linux file-descriptor twin, and a backend test. The placement depends on 0005. | The Vulkan half, reworked. |
| `0007-pipeline-walk` | `ggml_backend_sched_walk_graph` compiles a graph's pipelines without running it, and the context walks its graphs while promised weights fill. | The walk alone is useful for start-up time: measure first-token latency with and without it. The promise wait depends on 0005. | The walk, after measuring. |

The patches after 0003 are cut along the purposes above from one tested
change. Each later patch builds on the ones before it, and only the full
series is built and tested.
