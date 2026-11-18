# Changes

## 0.9.1

### llama.cpp: OA build

- OA builds llama-server b13171 with the same loan, device-import and
  idle-accept patch. b13122 is the first release that runs Qwen4.
- `--prefill-share N` lets a second chat reply while another chat's long
  prompt is read: that prompt reads at most N tokens per step, and the
  replies get as much engine time as the prompt step took.
- A saved slot keeps the draft head's state inside the slot file, as
  upstream now does.
- `--version` names the llama.cpp release and OA's build, `b13171-oa.3`.
- The installer bundle is `llama-b13171-oa.3-win-vulkan-x64.zip`, built
  from the patch that reads the model as a lend@2 loan.
- A lent model loads with `--lazy-mode on`: its table rows are read from
  the lent region. b13171-oa.1 ended right after loading such a model.
- A lent model's weights that stay in main memory are used where they lie,
  whatever `--load-mode` says, with no copy into the engine's own memory.
- `--lazy-read-rate B` reads a lazily read table whole once reading its rows
  one batch at a time has cost as long as one whole read at B bytes per
  second. Each batch's row read is logged at debug level.
- A lent model whose weights the lender is still copying to the graphics
  card loads at once: the engine compiles its shaders meanwhile, and its
  first reply waits only for the rest of the copy.
- llama-oa-engine reads chat-template tokens only in the template's own
  text. A user message or tool result that contains `<|im_start|>` stays
  plain text.

## 0.9.0

### llama.cpp: OA build

- llama-server takes its model as `oa-loan:<N>`, a model lent by OA's model
  residency, and holds no model path or model file handle.
- A model OA's model residency holds in GPU memory is read in place: the
  engine imports the lent memory and copies no weight it covers.
- OA builds llama-server b10825 from its source archive with one patch.
- A saved slot keeps the draft head's (MTP) state beside the model's, so a
  restored prompt continues with speculative decoding intact.
- ModelHost's chat engine is this build, which takes model loans.
- An idle llama-server on Windows waits in `accept()` and no longer wakes
  about 64 times a second.
- `llama-oa-engine`, OA's llama.cpp engine, serves chat, embeddings and
  preload over OA IPC on the endpoint OA hands it, and opens no port. It
  packs as the `llama.cpp-oa` engine package for Vulkan, and for HIP on
  gfx1151 with the ROCm runtime beside it.
