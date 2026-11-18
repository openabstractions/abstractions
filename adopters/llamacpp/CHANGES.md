# Changes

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
