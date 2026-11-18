"""Write a qwen4exp model with a large per-layer table, for measuring how an
engine reads the table, from a tiny random qwen4exp model.

The tiny model comes from llama.cpp's own test tool:

    test-llama-archs -a "^qwen4exp$" -o <dir>      (writes qwen4exp-moe.gguf, 18 MB)

This copies it, gives every n-gram head `rows` table rows instead of the
vocabulary's and n-gram multipliers as large as a real model's, so the rows a
prompt reads spread over the whole table, and writes the table as repeated
random bytes. The weights stay random: the model's output means nothing, but
it is deterministic, which is what a with-and-without comparison needs.

    py -3.12 -I table_fixture.py <gguf-py folder> <tiny.gguf> <out.gguf> <rows per head>
"""

import sys
from pathlib import Path

import numpy as np

TABLE = "per_layer_token_embd.weight"
# Odd 47-bit multipliers, the size of the real model's.
MULTIPLIERS = [76632096046245, 4839876093313, 35959672319349]


class _Stream:
    """A tensor written in chunks of one repeated random block."""

    def __init__(self, nbytes):
        self.nbytes = nbytes
        self.dtype = np.dtype(np.float32)

    def tofile(self, fout):
        block = np.random.default_rng(1).standard_normal((16 << 20) // 4, dtype=np.float32) * 0.1
        raw = block.tobytes()
        left = self.nbytes
        while left > 0:
            n = min(left, len(raw))
            fout.write(raw[:n])
            left -= n


def main(argv):
    if len(argv) != 5:
        print(__doc__)
        return 2
    sys.path.insert(0, argv[1])
    import gguf  # noqa: E402  (llama.cpp's gguf-py, from the pinned source)

    src, out, rows = Path(argv[2]), Path(argv[3]), int(argv[4])
    reader = gguf.GGUFReader(src)
    arch = reader.fields["general.architecture"].contents()
    if arch != "qwen4exp":
        raise SystemExit("%s is %s, not qwen4exp" % (src, arch))
    heads = len(reader.fields["qwen4exp.ple.head_vocab_sizes"].contents())
    override = {
        "qwen4exp.ple.head_vocab_sizes": [rows] * heads,
        "qwen4exp.ple.head_offsets": [h * rows for h in range(heads)],
        "qwen4exp.ple.layer_multipliers": MULTIPLIERS[: len(reader.fields["qwen4exp.ple.layer_multipliers"].contents())],
    }
    writer = gguf.GGUFWriter(out, arch=arch, endianess=reader.endianess)
    for key, field in reader.fields.items():
        if key.startswith("GGUF.") or key == "general.architecture":
            continue
        value = override.get(key, field.contents())
        vtype = field.types[0]
        sub = field.types[-1] if vtype == gguf.GGUFValueType.ARRAY else None
        writer.add_key_value(key, value, vtype, sub_type=sub)
    data = []
    for t in reader.tensors:
        if t.name == TABLE:
            width = int(t.shape[0])
            if t.tensor_type != gguf.GGMLQuantizationType.F32:
                raise SystemExit("the table is %s, not F32" % t.tensor_type.name)
            nbytes = width * rows * heads * 4
            writer.add_tensor_info(t.name, (rows * heads, width), np.dtype(np.float32), nbytes, raw_dtype=t.tensor_type)
            data.append(_Stream(nbytes))
        else:
            writer.add_tensor_info(t.name, tuple(reversed([int(n) for n in t.shape])), t.data.dtype, int(t.n_bytes), raw_dtype=t.tensor_type)
            data.append(t.data)
    writer.write_header_to_file()
    writer.write_kv_data_to_file()
    writer.write_ti_data_to_file()
    for d in data:
        writer.write_tensor_data(d)
    writer.close()
    print("%s: %d rows in %d heads, %.2f GiB" % (out, rows * heads, heads, out.stat().st_size / (1 << 30)))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
