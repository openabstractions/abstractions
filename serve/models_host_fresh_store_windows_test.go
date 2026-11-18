package main

import (
	"encoding/binary"
	"maps"
	"slices"

)

// ggufHeader is a GGUF v3 header with no tensors and the string keys given.
func ggufHeader(keys map[string]string) []byte {
	out := []byte("GGUF")
	out = binary.LittleEndian.AppendUint32(out, 3)
	out = binary.LittleEndian.AppendUint64(out, 0)
	out = binary.LittleEndian.AppendUint64(out, uint64(len(keys)))
	str := func(v string) {
		out = binary.LittleEndian.AppendUint64(out, uint64(len(v)))
		out = append(out, v...)
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		str(k)
		out = binary.LittleEndian.AppendUint32(out, 8)
		str(keys[k])
	}
	return out
}
